package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

const busyStation = `{"cores":16,"budget":12,"granted":12,"queued":1,"pressure":"critical","pressure_reasons":["cpu","memory"],
	"cpu":{"load1":9.8,"load5":7.12,"load_percent":61,"used_percent":55},
	"memory":{"total_mb":32768,"available_mb":3170,"available_percent":9,"swap_used_mb":5685,"swap_total_mb":7168},
	"runs":[{"label":"go","folder":"/home/me/dev/agentcy","cores":6,"age_seconds":41},
		{"label":"cargo","folder":"/srv/rust","cores":6,"age_seconds":3725}],
	"queue":[{"label":"pytest","folder":"/home/me/py","cores":6,"waiting_seconds":312,"reason":"cores"}],
	"processes":[{"pid":4242,"cpu_percent":250.5,"memory_mb":1536,"command":"go"},
		{"pid":17,"cpu_percent":3,"memory_mb":200,"command":"node"}]}`

func TestStationPrintsTheSnapshot(t *testing.T) {
	fake := &fakeOperator{results: map[string]string{"operator_station": busyStation}}
	var output bytes.Buffer
	if err := printStation(context.Background(), fake, "/home/me", &output); err != nil {
		t.Fatal(err)
	}
	want := "STATION  12 of 12 cores in use (16 cores in all), 1 queued, pressure critical (cpu, memory)\n" +
		"CPU      load 9.8 (1 min), 7.12 (5 min), 61% of 16 cores, 55% used\n" +
		"RAM      3.1 GB of 32.0 GB free (9%), swap 5.6 GB of 7.0 GB used\n" +
		"\nRUNS\n" +
		"LABEL  FOLDER         CORES  AGE\n" +
		"go     ~/dev/agentcy  6      41s\n" +
		"cargo  /srv/rust      6      1h 2m\n" +
		"\nQUEUE\n" +
		"LABEL   FOLDER  CORES  WAITING  REASON\n" +
		"pytest  ~/py    6      5m 12s   cores\n" +
		"\nPROCESSES\n" +
		"PID   CPU%   MEMORY  COMMAND\n" +
		"4242  250.5  1.5 GB  go\n" +
		"17    3      200 MB  node\n"
	if output.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", output.String(), want)
	}
	if len(fake.calls) != 1 || fake.calls[0] != "operator_station" || fake.bodies[0] != "{}" {
		t.Errorf("calls %v with bodies %v, want one operator_station without fields", fake.calls, fake.bodies)
	}
}

func TestStationPrintsAnIdleStationOnMacOS(t *testing.T) {
	idle := `{"cores":8,"budget":6,"granted":0,"queued":0,"pressure":"ok","pressure_reasons":[],
		"cpu":{"load1":0.5,"load5":1,"load_percent":6},
		"memory":{"total_mb":0,"available_mb":0,"available_percent":0,"swap_used_mb":0,"swap_total_mb":0},
		"runs":[],"queue":[],"processes":[]}`
	fake := &fakeOperator{results: map[string]string{"operator_station": idle}}
	var output bytes.Buffer
	if err := printStation(context.Background(), fake, "", &output); err != nil {
		t.Fatal(err)
	}
	want := "STATION  0 of 6 cores in use (8 cores in all), 0 queued, pressure ok\n" +
		"CPU      load 0.5 (1 min), 1 (5 min), 6% of 8 cores\n" +
		"RAM      not available\n" +
		"\nNo runs hold cores.\n" +
		"\nNo runs wait.\n" +
		"\nNo process list.\n"
	if output.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", output.String(), want)
	}
}

func TestStationCleansTerminalText(t *testing.T) {
	hostile := `{"cores":4,"budget":2,"granted":1,"queued":1,"pressure":"ok","pressure_reasons":[],
		"cpu":{"load1":0,"load5":0,"load_percent":0},
		"memory":{"total_mb":1024,"available_mb":512,"available_percent":50,"swap_used_mb":0,"swap_total_mb":0},
		"runs":[{"label":"go\u001b[2J","folder":"/w\tx","cores":1,"age_seconds":1}],
		"queue":[{"label":"a\nb","folder":"/q","cores":1,"waiting_seconds":1,"reason":"cores\u0007"}],
		"processes":[{"pid":1,"cpu_percent":0,"memory_mb":1,"command":"evil\u001b]0;x\u0007"}]}`
	fake := &fakeOperator{results: map[string]string{"operator_station": hostile}}
	var output bytes.Buffer
	if err := printStation(context.Background(), fake, "", &output); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if strings.ContainsAny(text, "\x1b\x07\t") {
		t.Errorf("output %q carries control characters", text)
	}
	for _, want := range []string{"go[2J", "/w x", "a b", "evil]0;x"} {
		if !strings.Contains(text, want) {
			t.Errorf("output %q lacks the cleaned %q", text, want)
		}
	}
}

func TestStationReportsACoreError(t *testing.T) {
	fake := &fakeOperator{failing: map[string]error{"operator_station": errors.New("Operator key rejected")}}
	var output bytes.Buffer
	if err := printStation(context.Background(), fake, "", &output); err == nil || output.Len() != 0 {
		t.Errorf("error %v with output %q, want the error and no output", err, output.String())
	}
}

func TestStationRejectsArguments(t *testing.T) {
	if status := runStation([]string{"--json"}); status != exitUsage {
		t.Errorf("status %d, want %d", status, exitUsage)
	}
}
