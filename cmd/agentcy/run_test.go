package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// stationScript plays the core on one connection after the request line was read.
type stationScript func(connection net.Conn)

// fakeStation is a core that answers each new connection with the next script and
// records the request lines. A connection past the scripts fails to open.
type fakeStation struct {
	mutex       sync.Mutex
	scripts     []stationScript
	requests    []wire.Value
	connections int
}

// connect opens a pipe to the next script.
func (fake *fakeStation) connect(context.Context) (io.ReadWriteCloser, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	index := fake.connections
	fake.connections++
	if index >= len(fake.scripts) {
		return nil, errors.New("no core")
	}
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		line, err := wire.ReadLine(bufio.NewReader(server), wire.MaxRequestBytes)
		if err != nil {
			return
		}
		request, _ := wire.Parse(line)
		fake.mutex.Lock()
		fake.requests = append(fake.requests, request)
		fake.mutex.Unlock()
		fake.scripts[index](server)
	}()
	return client, nil
}

// requestCount returns how many request lines arrived.
func (fake *fakeStation) requestCount() int {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return len(fake.requests)
}

// connectionCount returns how many connections were attempted.
func (fake *fakeStation) connectionCount() int {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return fake.connections
}

// request returns the request line of connection index.
func (fake *fakeStation) request(t *testing.T, index int) wire.Value {
	t.Helper()
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if index >= len(fake.requests) {
		t.Fatalf("only %d requests arrived, want request %d", len(fake.requests), index+1)
	}
	return fake.requests[index]
}

// sendLines writes reply lines in order.
func sendLines(connection net.Conn, lines ...string) {
	for _, line := range lines {
		if err := wire.WriteLine(connection, []byte(line)); err != nil {
			return
		}
	}
}

// holdUntilClosed reads until the client closes the connection.
func holdUntilClosed(connection net.Conn) {
	_, _ = io.Copy(io.Discard, connection)
}

// grantedLine is the granted reply line of a grant of cores at nice 10.
func grantedLine(cores string) string {
	return `{"result":{"state":"granted","cores":` + cores + `,"nice":10}}`
}

// queuedLine is a queued reply line.
func queuedLine(position, reason string) string {
	return `{"result":{"state":"queued","position":` + position + `,"reason":"` + reason + `","cores":6,"budget":12,"granted":12}}`
}

// grantAndHold grants cores and keeps the connection open, like the core.
func grantAndHold(cores string) stationScript {
	return func(connection net.Conn) {
		sendLines(connection, grantedLine(cores))
		holdUntilClosed(connection)
	}
}

// replyAndClose sends lines and closes the connection.
func replyAndClose(lines ...string) stationScript {
	return func(connection net.Conn) { sendLines(connection, lines...) }
}

// childRecorder is a runChild that records the spec and returns a fixed code.
type childRecorder struct {
	specs []childSpec
	code  int
}

func (recorder *childRecorder) run(spec childSpec) int {
	recorder.specs = append(recorder.specs, spec)
	return recorder.code
}

// toolDirectory returns a folder that holds an executable "tool" for PATH lookups. The
// file is never run.
func toolDirectory(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "tool"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

// testRun returns dependencies with the fake core, a recording child, and fast timers.
func testRun(t *testing.T, fake *fakeStation, child *childRecorder, stderr *bytes.Buffer) runDependencies {
	return runDependencies{
		connect:          fake.connect,
		runChild:         child.run,
		stderr:           stderr,
		environment:      []string{"PATH=" + toolDirectory(t), "HOME=/home/me"},
		directory:        "/work/project",
		cpuCount:         16,
		reminderInterval: time.Hour,
		reattachPause:    time.Millisecond,
	}
}

func toolOptions(arguments ...string) runOptions {
	return runOptions{command: append([]string{"tool"}, arguments...)}
}

// environmentValue returns the value of name in a child's environment.
func environmentValue(spec childSpec, name string) string {
	value, _ := lookupEntry(spec.environment, name)
	return value
}

func TestParseRunArgumentsReadsTheFlagsAndTheCommand(t *testing.T) {
	options, err := parseRunArguments([]string{"--cores", "4", "--label", "suite", "--wait-timeout", "90s", "--no-nice", "--", "go", "test", "--", "./..."})
	if err != nil {
		t.Fatal(err)
	}
	want := runOptions{cores: 4, label: "suite", waitTimeout: 90 * time.Second, noNice: true, command: []string{"go", "test", "--", "./..."}}
	if options.cores != want.cores || options.label != want.label || options.waitTimeout != want.waitTimeout ||
		options.noNice != want.noNice || !slices.Equal(options.command, want.command) {
		t.Errorf("options %+v, want %+v", options, want)
	}
}

func TestParseRunArgumentsDefaults(t *testing.T) {
	options, err := parseRunArguments([]string{"--", "make"})
	if err != nil {
		t.Fatal(err)
	}
	if options.cores != 0 || options.label != "" || options.waitTimeout != 0 || options.noNice || !slices.Equal(options.command, []string{"make"}) {
		t.Errorf("options %+v, want defaults and the command make", options)
	}
}

func TestParseRunArgumentsRejectsUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no separator":         {"go", "test"},
		"no command":           {"--cores", "2", "--"},
		"empty command":        {"--", ""},
		"zero cores":           {"--cores", "0", "--", "go"},
		"too many cores":       {"--cores", "1025", "--", "go"},
		"text cores":           {"--cores", "four", "--", "go"},
		"bad duration":         {"--wait-timeout", "soon", "--", "go"},
		"negative duration":    {"--wait-timeout", "-1s", "--", "go"},
		"unknown flag":         {"--jobs", "2", "--", "go"},
		"argument before --":   {"go", "--", "test"},
		"nothing at all":       {},
		"flag without a value": {"--label", "--", "go"},
	}
	for name, arguments := range cases {
		if _, err := parseRunArguments(arguments); err == nil || errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: error %v, want a usage error", name, err)
		}
	}
}

func TestParseRunArgumentsAnswersHelp(t *testing.T) {
	for _, argument := range []string{"-h", "--help"} {
		if _, err := parseRunArguments([]string{argument}); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: error %v, want flag.ErrHelp", argument, err)
		}
	}
}

func TestRunWithAUsageErrorExits125(t *testing.T) {
	if status := runRun([]string{"--cores", "0", "--", "go"}); status != exitRunInternal {
		t.Errorf("status %d, want %d", status, exitRunInternal)
	}
}

func TestRunLabelDefaultsToTheCommandBaseName(t *testing.T) {
	if got := runLabel(runOptions{command: []string{"/usr/local/bin/go", "test"}}); got != "go" {
		t.Errorf("label %q, want go", got)
	}
	if got := runLabel(runOptions{label: "unit tests", command: []string{"go"}}); got != "unit tests" {
		t.Errorf("label %q, want the --label value", got)
	}
}

func TestCleanLabelFitsTheWireRule(t *testing.T) {
	cases := map[string]string{
		"go\u0007\x1b[31m":       "go[31m",
		"  py​test  ":            "pytest",
		strings.Repeat("x", 100): strings.Repeat("x", 64),
		"\x01\x02":               fallbackLabel,
		"   ":                    fallbackLabel,
		"ｊｅｓｔ":                   "jest",
	}
	for input, want := range cases {
		got := wire.SanitizeLabel(input, fallbackLabel)
		if got != want {
			t.Errorf("wire.SanitizeLabel(%q) = %q, want %q", input, got, want)
		}
		if _, problem := wire.NormalizeLabel(got); problem != nil {
			t.Errorf("wire.SanitizeLabel(%q) = %q breaks the wire rule: %v", input, got, problem)
		}
	}
}

func TestRunDirectoryFallsBackToTheRootForAFolderTheWireRejects(t *testing.T) {
	cases := map[string]string{
		"/work/project":                 "/work/project",
		"":                              "/",
		"work":                          "/",
		"/work\nproject":                "/",
		"/work\x7f":                     "/",
		"/" + strings.Repeat("d", 4096): "/",
		"/" + strings.Repeat("d", 4095): "/" + strings.Repeat("d", 4095),
		"/caf\xe9":                      "/",
		"/home/me/Проекти":              "/home/me/Проекти",
	}
	for input, want := range cases {
		if got := runDirectory(input); got != want {
			t.Errorf("runDirectory(%.40q) = %.40q, want %.40q", input, got, want)
		}
	}
}

func TestWaitingLineText(t *testing.T) {
	cases := []struct {
		cores int64
		want  string
	}{
		{6, "agentcy run: waiting for 6 cores, position 2, 12 of 12 in use (reason: cores)"},
		{1, "agentcy run: waiting for 1 core, position 2, 12 of 12 in use (reason: cores)"},
		{0, "agentcy run: waiting for cores, position 2, 12 of 12 in use (reason: cores)"},
	}
	for _, test := range cases {
		reply := stationReply{state: "queued", position: 2, reason: "cores", cores: test.cores, budget: 12, granted: 12}
		if got := waitingLine(reply); got != test.want {
			t.Errorf("waitingLine = %q, want %q", got, test.want)
		}
	}
	reply := stationReply{state: "queued", position: 2, reason: "memory\x1b[2J", cores: 6, budget: 12, granted: 12}
	if got := waitingLine(reply); !strings.HasSuffix(got, "(reason: memory[2J)") {
		t.Errorf("waitingLine = %q, want the reason without the escape character", got)
	}
}

func TestQueuedLineWithCoresNamesTheDefaultRequest(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{func(connection net.Conn) {
		sendLines(connection, `{"result":{"state":"queued","position":2,"reason":"cores","cores":6,"budget":12,"granted":12}}`, grantedLine("6"))
		holdUntilClosed(connection)
	}}}
	child := &childRecorder{}
	var stderr bytes.Buffer
	if status := runWithStation(toolOptions(), testRun(t, fake, child, &stderr)); status != 0 {
		t.Errorf("status %d, want 0", status)
	}
	if want := "agentcy run: waiting for 6 cores, position 2, 12 of 12 in use (reason: cores)\n"; stderr.String() != want {
		t.Errorf("stderr:\n%s\nwant:\n%s", stderr.String(), want)
	}
}

func TestGrantedAtOnceRunsTheCommandWithTheGrant(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{grantAndHold("6")}}
	child := &childRecorder{code: 3}
	var stderr bytes.Buffer
	options := toolOptions("--maxWorkers={cores}")
	options.cores = 8
	status := runWithStation(options, testRun(t, fake, child, &stderr))
	if status != 3 {
		t.Errorf("status %d, want the command's 3", status)
	}
	if want := `{"action":"station_run","cores":8,"label":"tool","directory":"/work/project","reattach":false}`; fake.request(t, 0).Compact() != want {
		t.Errorf("request %s, want %s", fake.request(t, 0).Compact(), want)
	}
	if len(child.specs) != 1 {
		t.Fatalf("command started %d times, want once", len(child.specs))
	}
	spec := child.specs[0]
	if !slices.Equal(spec.arguments, []string{"tool", "--maxWorkers=6"}) || !strings.HasSuffix(spec.program, "/tool") {
		t.Errorf("program %q arguments %q, want the resolved tool with {cores} replaced", spec.program, spec.arguments)
	}
	if environmentValue(spec, "AGENTCY_CORES") != "6" || environmentValue(spec, "GOMAXPROCS") != "6" || spec.nice != 10 {
		t.Errorf("AGENTCY_CORES %q GOMAXPROCS %q nice %d, want 6, 6, 10", environmentValue(spec, "AGENTCY_CORES"),
			environmentValue(spec, "GOMAXPROCS"), spec.nice)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr %q, want nothing for an immediate grant", stderr.String())
	}
}

func TestRunWithoutCoresSendsNullAndNoNiceKeepsThePriority(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{grantAndHold("6")}}
	child := &childRecorder{}
	var stderr bytes.Buffer
	options := toolOptions()
	options.noNice = true
	options.label = "suite"
	runWithStation(options, testRun(t, fake, child, &stderr))
	if want := `{"action":"station_run","cores":null,"label":"suite","directory":"/work/project","reattach":false}`; fake.request(t, 0).Compact() != want {
		t.Errorf("request %s, want %s", fake.request(t, 0).Compact(), want)
	}
	if child.specs[0].nice != 0 {
		t.Errorf("nice %d, want 0 with --no-nice", child.specs[0].nice)
	}
}

func TestQueuedThenGrantedPrintsTheWaitingLine(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{func(connection net.Conn) {
		sendLines(connection, queuedLine("2", "cores"), queuedLine("1", "memory"), grantedLine("6"))
		holdUntilClosed(connection)
	}}}
	child := &childRecorder{}
	var stderr bytes.Buffer
	options := toolOptions()
	options.cores = 6
	if status := runWithStation(options, testRun(t, fake, child, &stderr)); status != 0 {
		t.Errorf("status %d, want 0", status)
	}
	want := "agentcy run: waiting for 6 cores, position 2, 12 of 12 in use (reason: cores)\n" +
		"agentcy run: waiting for 6 cores, position 1, 12 of 12 in use (reason: memory)\n"
	if stderr.String() != want {
		t.Errorf("stderr:\n%s\nwant:\n%s", stderr.String(), want)
	}
	if len(child.specs) != 1 || environmentValue(child.specs[0], "AGENTCY_CORES") != "6" {
		t.Errorf("child specs %+v, want one run with 6 cores", child.specs)
	}
}

func TestWaitingLineRepeatsWhileTheRunWaits(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{func(connection net.Conn) {
		sendLines(connection, queuedLine("1", "cores"))
		time.Sleep(200 * time.Millisecond)
		sendLines(connection, grantedLine("2"))
		holdUntilClosed(connection)
	}}}
	var stderr bytes.Buffer
	dependencies := testRun(t, fake, &childRecorder{}, &stderr)
	dependencies.reminderInterval = 20 * time.Millisecond
	runWithStation(toolOptions(), dependencies)
	if lines := strings.Count(stderr.String(), "agentcy run: waiting for 6 cores, position 1"); lines < 3 {
		t.Errorf("waiting line printed %d times, want the first line and reminders:\n%s", lines, stderr.String())
	}
}

func TestWaitTimeoutExits75WithoutRunningTheCommand(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{func(connection net.Conn) {
		sendLines(connection, queuedLine("1", "cores"))
		holdUntilClosed(connection)
	}}}
	child := &childRecorder{}
	var stderr bytes.Buffer
	options := toolOptions()
	options.waitTimeout = 50 * time.Millisecond
	if status := runWithStation(options, testRun(t, fake, child, &stderr)); status != exitWaitTimeout {
		t.Errorf("status %d, want %d", status, exitWaitTimeout)
	}
	if len(child.specs) != 0 {
		t.Error("the command ran after the wait timeout")
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "station is busy") || !strings.Contains(last, "retry in the background or tell the lead") {
		t.Errorf("last stderr line %q, want the busy message", last)
	}
}

func TestFailOpenRunsWithTheFallbackCap(t *testing.T) {
	cases := map[string]struct {
		scripts []stationScript
		message string
		// connections is the number of connection attempts.
		connections int
	}{
		"no core": {nil, "agentcy run: station not reachable, running with 4 cores\n", 1},
		"too many runs": {[]stationScript{replyAndClose(`{"error":"Too many station runs"}`)},
			"agentcy run: station has too many runs, running with 4 cores\n", 1},
		"invalid arguments": {[]stationScript{replyAndClose(`{"error":"Invalid bridge arguments"}`)},
			"agentcy run: station refused the request, running with 4 cores\n", 1},
		"closed twice while queued": {[]stationScript{replyAndClose(queuedLine("1", "cores")), replyAndClose()},
			"agentcy run: waiting for 6 cores, position 1, 12 of 12 in use (reason: cores)\n" +
				"agentcy run: station connection closed, running with 4 cores\n", 2},
		"unknown error twice": {[]stationScript{replyAndClose(`{"error":"Core operation failed"}`), replyAndClose(`{"error":"Core operation failed"}`)},
			"agentcy run: station failed, running with 4 cores\n", 2},
		"malformed then no core": {[]stationScript{replyAndClose(`not json`)},
			"agentcy run: station not reachable, running with 4 cores\n", 2},
		"granted zero cores twice": {[]stationScript{replyAndClose(grantedLine("0")), replyAndClose(`{"result":{"state":"later"}}`)},
			"agentcy run: station sent an unreadable reply, running with 4 cores\n", 2},
	}
	for name, test := range cases {
		fake := &fakeStation{scripts: test.scripts}
		child := &childRecorder{code: 7}
		var stderr bytes.Buffer
		status := runWithStation(toolOptions(), testRun(t, fake, child, &stderr))
		if status != 7 || len(child.specs) != 1 {
			t.Errorf("%s: status %d with %d runs, want the command's 7 from one run", name, status, len(child.specs))
			continue
		}
		spec := child.specs[0]
		if environmentValue(spec, "AGENTCY_CORES") != "4" || spec.nice != defaultRunNice {
			t.Errorf("%s: AGENTCY_CORES %q nice %d, want 4 and %d", name, environmentValue(spec, "AGENTCY_CORES"), spec.nice, defaultRunNice)
		}
		if stderr.String() != test.message {
			t.Errorf("%s: stderr %q, want %q", name, stderr.String(), test.message)
		}
		if fake.connectionCount() != test.connections {
			t.Errorf("%s: %d connection attempts, want %d", name, fake.connectionCount(), test.connections)
		}
	}
}

func TestCoreCountNamesOneCoreInTheSingular(t *testing.T) {
	for cores, want := range map[int]string{1: "1 core", 2: "2 cores", 12: "12 cores"} {
		if got := coreCount(cores); got != want {
			t.Errorf("coreCount(%d) = %q, want %q", cores, got, want)
		}
	}
}

func TestFallbackCapIsAQuarterOfTheCPUsAndAtLeastOne(t *testing.T) {
	for cpus, want := range map[int]int{16: 4, 2: 1, 1: 1, 7: 1, 8: 2} {
		if got := fallbackCores(cpus); got != want {
			t.Errorf("fallbackCores(%d) = %d, want %d", cpus, got, want)
		}
	}
}

func TestAClosedConnectionWhileQueuedIsRetriedOnce(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{replyAndClose(queuedLine("1", "cores")), grantAndHold("5")}}
	child := &childRecorder{}
	var stderr bytes.Buffer
	runWithStation(toolOptions(), testRun(t, fake, child, &stderr))
	if fake.requestCount() != 2 || environmentValue(child.specs[0], "AGENTCY_CORES") != "5" {
		t.Errorf("%d requests and AGENTCY_CORES %q, want 2 requests and the second grant of 5",
			fake.requestCount(), environmentValue(child.specs[0], "AGENTCY_CORES"))
	}
	if second := fake.request(t, 1); second.Compact() != fake.request(t, 0).Compact() {
		t.Errorf("second request %s, want the same request again", second.Compact())
	}
}

func TestALostGrantIsReattachedWhileTheCommandRuns(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{replyAndClose(grantedLine("6")), grantAndHold("6")}}
	var stderr bytes.Buffer
	dependencies := testRun(t, fake, &childRecorder{}, &stderr)
	dependencies.runChild = func(childSpec) int {
		deadline := time.Now().Add(5 * time.Second)
		for fake.requestCount() < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		return 0
	}
	options := toolOptions()
	options.label = "suite"
	if status := runWithStation(options, dependencies); status != 0 {
		t.Errorf("status %d, want 0", status)
	}
	want := `{"action":"station_run","cores":6,"label":"suite","directory":"/work/project","reattach":true}`
	if got := fake.request(t, 1).Compact(); got != want {
		t.Errorf("reattach request %s, want %s", got, want)
	}
}

func TestARejectedReattachStopsReconnecting(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{
		replyAndClose(grantedLine("6")),
		replyAndClose(`{"error":"Too many station runs"}`),
	}}
	var stderr bytes.Buffer
	dependencies := testRun(t, fake, &childRecorder{}, &stderr)
	dependencies.runChild = func(childSpec) int {
		deadline := time.Now().Add(5 * time.Second)
		for fake.requestCount() < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		// Give the holder time to prove it does not reconnect again after refusal.
		time.Sleep(30 * time.Millisecond)
		return 0
	}
	if status := runWithStation(toolOptions(), dependencies); status != 0 {
		t.Errorf("status %d, want 0", status)
	}
	if got := fake.connectionCount(); got != 2 {
		t.Errorf("connections = %d, want 2 (initial grant + single refused reattach)", got)
	}
}

func TestACommandThatCannotBeFoundExits127WithoutAskingTheCore(t *testing.T) {
	fake := &fakeStation{scripts: []stationScript{grantAndHold("6")}}
	child := &childRecorder{}
	var stderr bytes.Buffer
	options := runOptions{command: []string{"no-such-tool"}}
	if status := runWithStation(options, testRun(t, fake, child, &stderr)); status != exitNotFound {
		t.Errorf("status %d, want %d", status, exitNotFound)
	}
	if fake.connectionCount() != 0 || len(child.specs) != 0 || !strings.Contains(stderr.String(), "cannot find no-such-tool") {
		t.Errorf("%d connections, %d runs, stderr %q; want none and the not found message", fake.connectionCount(), len(child.specs), stderr.String())
	}
}

func TestResolveProgram(t *testing.T) {
	directory := toolDirectory(t)
	if program, found := resolveProgram("tool", directory, true); !found || program != filepath.Join(directory, "tool") {
		t.Errorf("bare name: %q %v, want the tool on PATH", program, found)
	}
	if _, found := resolveProgram("tool", "relative", true); found {
		t.Error("a relative PATH entry was searched")
	}
	if program, found := resolveProgram(filepath.Join(directory, "tool"), "", false); !found || program != filepath.Join(directory, "tool") {
		t.Errorf("path: %q %v, want it as given", program, found)
	}
	if _, found := resolveProgram(filepath.Join(directory, "missing"), "", false); found {
		t.Error("a missing path was found")
	}
	// A path that exists but cannot run is passed on, so the start reports 126.
	if _, found := resolveProgram(directory, "", false); !found {
		t.Error("an existing folder path was reported as not found")
	}
}

func TestExitCodeMapping(t *testing.T) {
	if got := exitCodeOf(childExit{code: 3}); got != 3 {
		t.Errorf("exit 3 maps to %d", got)
	}
	if got := exitCodeOf(childExit{}); got != 0 {
		t.Errorf("exit 0 maps to %d", got)
	}
	if got := exitCodeOf(childExit{signal: syscall.SIGTERM}); got != 128+15 {
		t.Errorf("SIGTERM maps to %d, want 143", got)
	}
	if got := exitCodeOf(childExit{signal: syscall.SIGKILL}); got != 128+9 {
		t.Errorf("SIGKILL maps to %d, want 137", got)
	}
	if got := startErrorCode(&fs.PathError{Op: "fork/exec", Path: "/x", Err: syscall.ENOENT}); got != exitNotFound {
		t.Errorf("ENOENT maps to %d, want %d", got, exitNotFound)
	}
	for _, cause := range []error{syscall.EACCES, syscall.ENOEXEC, syscall.EISDIR} {
		if got := startErrorCode(&fs.PathError{Op: "fork/exec", Path: "/x", Err: cause}); got != exitCannotExecute {
			t.Errorf("%v maps to %d, want %d", cause, got, exitCannotExecute)
		}
	}
}
