package shim

import (
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/paths"
)

// stationStatus returns an open status for the caller Me with role and the given
// station JSON, or no station when station is "".
func stationStatus(role, station string) string {
	status := `{"open": true, "participant": "Me", "members": {"Me": {"role": "` + role + `", "state": "replied"},
		"W": {"role": "worker", "state": "replied"}}`
	if station != "" {
		status += `, "station": ` + station
	}
	return status + `}`
}

// stationValue returns a full station object with the given pressure, reasons, load and
// free memory percents, and run and queue entries.
func stationValue(pressure, reasons string, loadPercent, freePercent string, runs, queue string, queued string) string {
	return `{"cores": 16, "budget": 12, "granted": 6, "queued": ` + queued + `, "pressure": "` + pressure + `",
		"pressure_reasons": ` + reasons + `,
		"cpu": {"load1": 9.8, "load5": 7.1, "load_percent": ` + loadPercent + `},
		"memory": {"total_mb": 32768, "available_mb": 3170, "available_percent": ` + freePercent + `, "swap_used_mb": 0, "swap_total_mb": 0},
		"runs": ` + runs + `, "queue": ` + queue + `}`
}

const (
	oneRun   = `[{"label": "go", "folder": "/abs/one", "cores": 6, "age_seconds": 41}]`
	oneQueue = `[{"label": "pytest", "folder": "/abs/two", "cores": 6, "waiting_seconds": 12, "reason": "cores"}]`
)

func TestLeadReadCarriesACompactStationUnderEachTrigger(t *testing.T) {
	cases := map[string]string{
		"runs":     stationValue("ok", `[]`, "20", "60", oneRun, `[]`, "0"),
		"queue":    stationValue("ok", `[]`, "20", "60", `[]`, oneQueue, "1"),
		"pressure": stationValue("high", `["memory"]`, "20", "12", `[]`, `[]`, "0"),
	}
	for trigger, station := range cases {
		page := finish(t, newListenState(true), `{"messages": []}`, stationStatus("lead", station), 0, 0)
		compact, found := page.Get("station")
		if !found {
			t.Errorf("%s: lead page has no station: %s", trigger, page.Compact())
			continue
		}
		if strings.Contains(compact.Compact(), "folder") || strings.Contains(compact.Compact(), "load1") {
			t.Errorf("%s: station is not compact: %s", trigger, compact.Compact())
		}
	}
	page := finish(t, newListenState(true), `{"messages": []}`, stationStatus("co-lead", cases["queue"]), 0, 0)
	station, _ := page.Get("station")
	want := `{"budget":12,"granted":6,"queued":1,"pressure":"ok","pressure_reasons":[],"cpu":{"load_percent":20},` +
		`"memory":{"available_percent":60},"runs":[],"queue":[{"label":"pytest","cores":6,"waiting_seconds":12}]}`
	if station.Compact() != want {
		t.Errorf("compact station = %s, want %s", station.Compact(), want)
	}
}

func TestStationIsLeftOutWhenIdleAndForAWorker(t *testing.T) {
	idle := stationValue("ok", `[]`, "20", "60", `[]`, `[]`, "0")
	if page := finish(t, newListenState(true), `{"messages": []}`, stationStatus("lead", idle), 0, 0); page.Has("station") {
		t.Errorf("idle station shown: %s", page.Compact())
	}
	if page := finish(t, newListenState(true), `{"messages": []}`, stationStatus("lead", ""), 0, 0); page.Has("station") {
		t.Errorf("status without station shows one: %s", page.Compact())
	}
	busy := stationValue("critical", `["cpu", "memory"]`, "210", "8", oneRun, oneQueue, "1")
	page := finish(t, newListenState(true), `{"messages": []}`, stationStatus("worker", busy), 0, 0)
	if page.Has("station") || strings.Contains(nextOf(page), "computer") {
		t.Errorf("worker sees the station: %s", page.Compact())
	}
}

func TestStationNoteComesOncePerEnteredLevel(t *testing.T) {
	memoryHigh := stationValue("high", `["memory"]`, "40", "12", oneRun, oneQueue, "1")
	memoryCritical := stationValue("critical", `["memory"]`, "40", "9", oneRun, oneQueue, "2")
	calm := stationValue("ok", `[]`, "40", "50", oneRun, `[]`, "0")
	steps := []struct {
		station string
		want    string
	}{
		{memoryHigh, " The computer is short of memory (12 percent free). 1 run waits. Do not start more heavy work; put heavy tasks in sequence."},
		{memoryHigh, ""},
		{memoryCritical, " The computer is short of memory (9 percent free). 2 runs wait. Do not start more heavy work; put heavy tasks in sequence."},
		{memoryHigh, ""},
		{calm, ""},
		{memoryHigh, " The computer is short of memory (12 percent free). 1 run waits. Do not start more heavy work; put heavy tasks in sequence."},
	}
	state := newListenState(true)
	for index, step := range steps {
		page := finish(t, state, `{"messages": []}`, stationStatus("lead", step.station), 0, 0)
		next := nextOf(page)
		note := ""
		if at := strings.Index(next, " The computer"); at >= 0 {
			note = next[at:]
		}
		if note != step.want {
			t.Errorf("step %d: note = %q, want %q", index, note, step.want)
		}
	}
}

func TestStationNoteNamesTheResourcesWithTheirNumbers(t *testing.T) {
	cases := []struct {
		station string
		want    string
	}{
		{stationValue("high", `["cpu"]`, "131", "40", oneRun, `[]`, "0"),
			" The computer is short of CPU (load at 131 percent of its cores). Do not start more heavy work; put heavy tasks in sequence."},
		{stationValue("critical", `["cpu", "memory"]`, "210", "8", oneRun, oneQueue, "3"),
			" The computer is short of CPU and memory (load at 210 percent of its cores, 8 percent of memory free). 3 runs wait. Do not start more heavy work; put heavy tasks in sequence."},
	}
	for _, test := range cases {
		page := finish(t, newListenState(true), `{"messages": []}`, stationStatus("lead", test.station), 0, 0)
		if !strings.HasSuffix(nextOf(page), test.want) {
			t.Errorf("next = %q, want suffix %q", nextOf(page), test.want)
		}
	}
}

func TestQueueNoteComesOnceWhenTheQueueFillsWithoutPressure(t *testing.T) {
	queued := stationValue("ok", `[]`, "40", "50", oneRun, oneQueue, "2")
	empty := stationValue("ok", `[]`, "40", "50", oneRun, `[]`, "0")
	const note = " 2 heavy runs wait for cores. Put heavy tasks in sequence so members do not sit waiting."
	state := newListenState(true)
	for index, step := range []struct {
		station string
		noted   bool
	}{{queued, true}, {queued, false}, {empty, false}, {queued, true}} {
		page := finish(t, state, `{"messages": []}`, stationStatus("lead", step.station), 0, 0)
		if got := strings.HasSuffix(nextOf(page), note); got != step.noted {
			t.Errorf("step %d: noted = %v, next = %q", index, got, nextOf(page))
		}
	}
}

func TestRunCommandQuotesAPathForTheShell(t *testing.T) {
	cases := map[string]string{
		"/usr/local/bin/agentcy":        "/usr/local/bin/agentcy run --",
		"/Users/a b/bin/agentcy":        "'/Users/a b/bin/agentcy' run --",
		"":                              "",
		"bin/agentcy":                   "",
		"/tmp/it's/agentcy":             "",
		"/tmp/line\nbreak/agentcy":      "",
		"/Applications/Agent (1)/run":   "'/Applications/Agent (1)/run' run --",
		"/opt/agentcy$HOME/bin/agentcy": "'/opt/agentcy$HOME/bin/agentcy' run --",
	}
	for executable, want := range cases {
		if got := paths.RunCommand(executable); got != want {
			t.Errorf("paths.RunCommand(%q) = %q, want %q", executable, got, want)
		}
	}
}

func TestJoinResultCarriesRunCommandOnlyOverStdioWithAKnownPath(t *testing.T) {
	join := `{"name":"join_conversation","arguments":{"code":"code"}}`
	cases := []struct {
		name       string
		config     Config
		wantResult string
	}{
		{"stdio", Config{Executable: "/Users/a b/agentcy"}, `"run_command":"'/Users/a b/agentcy' run --"`},
		{"http", Config{Executable: "/usr/bin/agentcy", OverHTTP: true}, ""},
		{"unknown path", Config{}, ""},
	}
	for _, test := range cases {
		core := &fakeCore{answers: map[string]string{"join": `{"token":"tok","role":"worker","brief":"Work","cursor":0,"more":false}`}}
		config := test.config
		config.Workspace, config.Version, config.Core = testWorkspace, "9.9.9", core
		server, err := NewServer(config)
		if err != nil {
			t.Fatal(err)
		}
		result, _ := connectRaw(t, server, true, `{}`).call("tools/call", join)
		text, isError := toolText(t, result)
		if isError {
			t.Fatalf("%s: join failed: %s", test.name, text)
		}
		joined := parse(t, text)
		command, found := joined.Get("run_command")
		if test.wantResult == "" {
			if found {
				t.Errorf("%s: run_command = %s, want none", test.name, command.Compact())
			}
			continue
		}
		if !strings.HasSuffix(joined.Compact(), test.wantResult+"}") {
			t.Errorf("%s: join result = %s, want run_command last", test.name, joined.Compact())
		}
	}
}

func TestCreateResultCarriesRunCommandOnlyOverStdioWithAKnownPath(t *testing.T) {
	create := `{"name":"create_conversation","arguments":{"brief":"Work","your_name":"Lead","invitees":["W"]}}`
	cases := []struct {
		name       string
		config     Config
		wantResult string
	}{
		{"stdio", Config{Executable: "/Users/a b/agentcy"}, `"run_command":"'/Users/a b/agentcy' run --"`},
		{"http", Config{Executable: "/usr/bin/agentcy", OverHTTP: true}, ""},
		{"unknown path", Config{}, ""},
	}
	for _, test := range cases {
		core := &fakeCore{answers: map[string]string{"create": `{"conversation":"0123456789abcdef01234567","token":"tok"}`}}
		config := test.config
		config.Workspace, config.Version, config.Core = testWorkspace, "9.9.9", core
		server, err := NewServer(config)
		if err != nil {
			t.Fatal(err)
		}
		result, _ := connectRaw(t, server, true, `{}`).call("tools/call", create)
		text, isError := toolText(t, result)
		if isError {
			t.Fatalf("%s: create failed: %s", test.name, text)
		}
		created := parse(t, text)
		command, found := created.Get("run_command")
		if test.wantResult == "" {
			if found {
				t.Errorf("%s: run_command = %s, want none", test.name, command.Compact())
			}
			continue
		}
		if !strings.HasSuffix(created.Compact(), test.wantResult+"}") {
			t.Errorf("%s: create result = %s, want run_command last", test.name, created.Compact())
		}
	}
}

func TestFreshWorkerJoinCarriesRunCommandWithAKnownPath(t *testing.T) {
	for _, test := range []struct {
		executable string
		want       string
	}{
		{"/opt/agentcy/bin/agentcy", "/opt/agentcy/bin/agentcy run --"},
		{"", ""},
	} {
		core := &fakeCore{answers: map[string]string{"join": `{"conversation":"c","token":"secret-token","brief":"B"}`}}
		server, err := NewFreshWorkerServer(testWorkspace, "join-code", core, nil, test.executable, "")
		if err != nil {
			t.Fatal(err)
		}
		client := connectRaw(t, server, false, `{}`)
		for attempt := 1; attempt <= 2; attempt++ {
			result, _ := client.call("tools/call", `{"name":"join_conversation","arguments":{}}`)
			text, isError := toolText(t, result)
			if isError {
				t.Fatalf("join failed: %s", text)
			}
			joined := parse(t, text)
			command, found := joined.Get("run_command")
			if test.want == "" {
				if found {
					t.Errorf("attempt %d: run_command = %s, want none", attempt, command.Compact())
				}
				continue
			}
			if command.StringOf() != test.want || !strings.HasSuffix(joined.Compact(), `"run_command":"`+test.want+`"}`) {
				t.Errorf("attempt %d: join result = %s, want run_command %q last", attempt, joined.Compact(), test.want)
			}
		}
	}
}

func TestServerInstructionsTeachTheRunCommandAndTheStation(t *testing.T) {
	text := instructions()
	for _, want := range []string{"`<run_command> <command>`", "'run_command' from your join or create result", "`agentcy run --`",
		"in the background", "no explicit parallelism flags", "watch 'station'", "put heavy tasks in sequence", "no process limits"} {
		if !strings.Contains(text, want) {
			t.Errorf("server instructions lack %q", want)
		}
	}
	if strings.Contains(text, "limit of parallel processes") || strings.Contains(text, "/bin/") {
		t.Error("server instructions still assign process limits or hold a path")
	}
}

func TestSkillsTeachTheRunCommand(t *testing.T) {
	skills, err := loadPackagedSkills()
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for _, skill := range skills {
		for _, file := range skill.files {
			texts[skill.name] += file.text
		}
	}
	for _, name := range []string{"lead-conversation", "join-conversation"} {
		if !strings.Contains(texts[name], "`<run_command> <command>`") || strings.Contains(texts[name], "parallel processes the member may use") {
			t.Errorf("%s skill lacks the run command rule", name)
		}
	}
	if !strings.Contains(texts["lead-conversation"], "Watch `station`") {
		t.Error("lead skill lacks the station rule")
	}
}
