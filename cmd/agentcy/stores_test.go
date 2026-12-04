package main

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStoresPrintsAnAlignedTableInTheCoreOrder(t *testing.T) {
	recent := time.Date(2026, 12, 3, 9, 30, 0, 0, time.Local).Unix()
	older := time.Date(2026, 11, 20, 18, 5, 0, 0, time.Local).Unix()
	fake := &fakeOperator{results: map[string]string{"operator_stores": `{"stores":[
		{"key":"` + strings.Repeat("a", 64) + `","directory":"/home/me/dev/agentcy","conversations":12,"last_activity":` + strconv.FormatInt(recent, 10) + `},
		{"key":"` + strings.Repeat("b", 64) + `","directory":"/srv/other","conversations":3,"last_activity":` + strconv.FormatInt(older, 10) + `},
		{"key":"` + strings.Repeat("c", 64) + `","directory":null,"conversations":1,"last_activity":` + strconv.FormatInt(older, 10) + `},
		{"key":"` + strings.Repeat("d", 64) + `","directory":"/home/me","conversations":0,"last_activity":null}]}`}}
	var output bytes.Buffer
	if err := printStores(context.Background(), fake, "/home/me", &output); err != nil {
		t.Fatal(err)
	}
	want := "KEY" + strings.Repeat(" ", 63) + "FOLDER         CHATS  LAST ACTIVITY\n" +
		strings.Repeat("a", 64) + "  ~/dev/agentcy  12     2026-12-03 09:30\n" +
		strings.Repeat("b", 64) + "  /srv/other     3      2026-11-20 18:05\n" +
		strings.Repeat("c", 64) + "  no folder      1      2026-11-20 18:05\n" +
		strings.Repeat("d", 64) + "  ~              0      never\n"
	if output.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", output.String(), want)
	}
	if len(fake.calls) != 1 || fake.calls[0] != "operator_stores" || fake.bodies[0] != "{}" {
		t.Errorf("calls %v with bodies %v, want one operator_stores without fields", fake.calls, fake.bodies)
	}
}

func TestStoresWithoutStoresPrintsOneLine(t *testing.T) {
	fake := &fakeOperator{results: map[string]string{"operator_stores": `{"stores":[]}`}}
	var output bytes.Buffer
	if err := printStores(context.Background(), fake, "/home/me", &output); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "No stores yet.") {
		t.Errorf("output %q, want one line about no stores", got)
	}
}

func TestStoresReportsACoreError(t *testing.T) {
	fake := &fakeOperator{failing: map[string]error{"operator_stores": errors.New("Operator key rejected")}}
	var output bytes.Buffer
	if err := printStores(context.Background(), fake, "", &output); err == nil || output.Len() != 0 {
		t.Errorf("error %v with output %q, want the error and no output", err, output.String())
	}
}

func TestStoresFolderKeepsAPathThatOnlySharesThePrefix(t *testing.T) {
	directory := "/home/meadow/project"
	if got := storeFolder(&directory, "/home/me"); got != directory {
		t.Errorf("storeFolder = %q, want %q", got, directory)
	}
}

func TestStoresRejectsArguments(t *testing.T) {
	if status := run([]string{"stores", "--all"}); status != exitUsage {
		t.Errorf("status %d, want %d", status, exitUsage)
	}
}
