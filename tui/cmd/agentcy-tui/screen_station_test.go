package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// stationSnapshot is a station object in the core's key order, as operator_show carries it.
const stationSnapshot = `"cores":16,"budget":12,"granted":9,"queued":1,"pressure":"high","pressure_reasons":["memory"],` +
	`"cpu":{"load1":9.8,"load5":7.1,"load_percent":61,"used_percent":88},` +
	`"memory":{"total_mb":32768,"available_mb":3174,"available_percent":9,"swap_used_mb":5734,"swap_total_mb":7168},` +
	`"runs":[{"label":"go","folder":"/work/api","cores":6,"age_seconds":41},{"label":"cargo","folder":"/work/cli","cores":3,"age_seconds":192}],` +
	`"queue":[{"label":"pytest","folder":"/work/api","cores":6,"waiting_seconds":12,"reason":"memory"}]`

// stationResult is an operator_station result: the snapshot and the processes.
const stationResult = `{` + stationSnapshot + `,` +
	`"processes":[{"pid":4242,"cpu_percent":312.5,"memory_mb":2048,"command":"go"},{"pid":7,"cpu_percent":0.5,"memory_mb":12,"command":"zsh"}]}`

// testStation returns a station view with runs, a queue and processes under memory pressure.
func testStation() StationView {
	used := int64(88)
	return StationView{
		Snapshot: Station{
			Cores: 16, Budget: 12, Granted: 9, Queued: 1, Pressure: "high", PressureReasons: []string{"memory"},
			CPU:    StationCPU{Load1: 9.8, Load5: 7.1, LoadPercent: 61, UsedPercent: &used},
			Memory: StationMemory{TotalMB: 32768, AvailableMB: 3174, AvailablePercent: 9, SwapUsedMB: 5734, SwapTotalMB: 7168},
			Runs: []StationRun{
				{Label: "go", Folder: "/work/api", Cores: 6, AgeSeconds: 41},
				{Label: "cargo", Folder: "/work/cli", Cores: 3, AgeSeconds: 192},
			},
			Queue: []StationQueued{{Label: "pytest", Folder: "/work/api", Cores: 6, WaitingSeconds: 12, Reason: "memory"}},
		},
		Processes: []StationProcess{
			{PID: 4242, CPUPercent: 312.5, MemoryMB: 2048, Command: "go"},
			{PID: 7, CPUPercent: 0.5, MemoryMB: 12, Command: "zsh"},
		},
	}
}

// stationModel returns the UI on the Station screen after the first answer arrived.
func stationModel(t *testing.T, fake *fakeOperator, width int, height int) model {
	t.Helper()
	m := sized(newModel(fake, "/work"), width, height)
	m = drive(t, m, m.loadList())
	return pressDriven(t, m, "s")
}

// plainLines returns the drawn lines without styles.
func plainLines(lines []string) []string {
	return strings.Split(ansi.Strip(strings.Join(lines, "\n")), "\n")
}

func TestStationSendsOnlyTheEnvelopeAndDecodesTheResult(t *testing.T) {
	core := startFakeCore(t, func(map[string]any) string { return `{"result": ` + stationResult + `}` })

	view, err := NewClient(core.home).Station()

	if err != nil || !reflect.DeepEqual(view, testStation()) {
		t.Fatalf("Station() = %+v, %v, want %+v", view, err, testStation())
	}
	want := map[string]any{"version": 1.0, "key": "first-key", "action": "operator_station"}
	if got := core.recorded(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("requests = %v, want [%v]", got, want)
	}
}

func TestStationDecodesAnEmptyProcessListAndMissingReadings(t *testing.T) {
	var view StationView
	raw := `{"result": {"cores":8,"budget":6,"granted":0,"queued":0,"pressure":"ok","pressure_reasons":[],` +
		`"cpu":{"load1":0.2,"load5":0.1,"load_percent":3},` +
		`"memory":{"total_mb":0,"available_mb":0,"available_percent":0,"swap_used_mb":0,"swap_total_mb":0},` +
		`"runs":[],"queue":[],"processes":[]}}`

	if err := decodeResponse([]byte(raw), &view); err != nil {
		t.Fatal(err)
	}

	if view.CPU.UsedPercent != nil || view.Memory.TotalMB != 0 || view.Processes == nil || len(view.Processes) != 0 {
		t.Fatalf("view = %+v, want no CPU use, no memory reading and an empty process list", view)
	}
}

func TestShowDecodesTheStationObjectOrItsAbsence(t *testing.T) {
	var withStation, without ConversationView
	if err := decodeResponse([]byte(`{"result": {"conversation": "a", "status": {"open": true, "members": {}, "station": {`+stationSnapshot+`}}}}`), &withStation); err != nil {
		t.Fatal(err)
	}
	if err := decodeResponse([]byte(`{"result": {"conversation": "a", "status": {"open": false, "members": {}}}}`), &without); err != nil {
		t.Fatal(err)
	}

	if got := withStation.Status.Station; got == nil || !reflect.DeepEqual(*got, testStation().Snapshot) {
		t.Fatalf("station = %+v, want %+v", got, testStation().Snapshot)
	}
	if without.Status.Station != nil {
		t.Fatalf("station = %+v, want none for a closed chat", without.Status.Station)
	}
}

func TestStationLineShowsCoresQueueLoadAndFreeRAM(t *testing.T) {
	station := testStation().Snapshot
	station.Pressure, station.PressureReasons = "ok", []string{}

	lines := stationLines(&station, 80)

	want := " STATION 9/12 cores, 1 queued, load 9.8/16, RAM 3.1 of 32 GB free"
	if got := plainLines(lines); len(got) != 2 || got[0] != want || got[1] != "" {
		t.Fatalf("lines = %q, want %q and a blank line", got, want)
	}
	if lines[0] == " "+warnStyle.Render(want[1:]) {
		t.Fatal("an ok station uses the warning style")
	}
}

func TestStationLineLeavesOutAnEmptyQueueAndAMissingRAMReading(t *testing.T) {
	station := Station{Cores: 8, Budget: 6, Granted: 2, Pressure: "ok", CPU: StationCPU{Load1: 1}}

	got := plainLines(stationLines(&station, 80))[0]

	if want := " STATION 2/6 cores, load 1.0/8, RAM n/a"; got != want {
		t.Fatalf("line = %q, want %q", got, want)
	}
}

func TestStationLineWarnsUnderPressureWithItsReasons(t *testing.T) {
	station := testStation().Snapshot
	station.PressureReasons = []string{"cpu", "memory"}

	lines := stationLines(&station, 100)

	want := "STATION 9/12 cores, 1 queued, load 9.8/16, RAM 3.1 of 32 GB free (cpu, memory)"
	if lines[0] != " "+warnStyle.Render(want) {
		t.Fatalf("line = %q, want %q in the warning style", ansi.Strip(lines[0]), want)
	}
}

func TestStationLineIsAbsentWithoutAStationAndFitsANarrowPanel(t *testing.T) {
	if lines := stationLines(nil, 40); lines != nil {
		t.Fatalf("lines = %q, want none without a station", lines)
	}
	station := testStation().Snapshot
	lines := stationLines(&station, minSideWidth)
	assertLinesFit(t, lines, minSideWidth)
	if len(lines) != 2 {
		t.Fatalf("lines = %q, want one cut line and a blank line", plainLines(lines))
	}
}

func TestTeamFooterShowsTheStationLine(t *testing.T) {
	m := archivedTeamModel(t)
	station := testStation().Snapshot
	m.chat.view.Status.Station = &station

	footer, _ := m.teamFooter(m.teamCols)

	if text := ansi.Strip(strings.Join(footer, "\n")); !strings.HasPrefix(text, " STATION 9/12 cores") {
		t.Fatalf("footer does not start with the station line:\n%s", text)
	}
}

func TestStationScreenDrawsEverySection(t *testing.T) {
	fake := &fakeOperator{station: testStation()}
	m := stationModel(t, fake, 140, 40)

	if m.screen != screenStation || fake.stationRuns != 1 {
		t.Fatalf("screen %v after %d requests, want the Station screen after one", m.screen, fake.stationRuns)
	}
	content := m.View().Content
	view := ansi.Strip(content)
	for _, want := range []string{
		"CORES  [", "] 9/12 in use, 16 total, 1 queued",
		"LOAD   1 min 9.8, 5 min 7.1 (61% of 16 cores), CPU 88%",
		"] 28.9 of 32.0 GB used, 3.1 GB free (9%)",
		"SWAP   [", "] 5.6 of 7.0 GB",
		"PRESSURE high: memory",
		"RUNS (2)", "go     6     41s     /work/api", "cargo  3     3m12s   /work/cli",
		"QUEUE (1)", "1   pytest  6     12s      memory",
		"PROCESSES", "4242    312.5  2.0 GB    go", "7       0.5    12 MB     zsh",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
	if lines := strings.Split(content, "\n"); len(lines) != 40 {
		t.Fatalf("view has %d lines, want 40", len(lines))
	}
	assertLinesFit(t, strings.Split(content, "\n"), 140)
}

func TestStationScreenOnASmallTerminalDropsProcessesFirst(t *testing.T) {
	fake := &fakeOperator{station: testStation()}
	m := stationModel(t, fake, 60, 18)

	content := m.View().Content
	view := ansi.Strip(content)
	assertLinesFit(t, strings.Split(content, "\n"), 60)
	for _, want := range []string{"CORES", "LOAD", "RAM", "RUNS (2)", "QUEUE (1)"} {
		if !strings.Contains(view, want) {
			t.Errorf("small view lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "PROCESSES") {
		t.Fatalf("small view keeps the processes while rows run short:\n%s", view)
	}

	m = sized(m, 60, 14)
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "RUNS (2)") || strings.Contains(view, "QUEUE") {
		t.Fatalf("smaller view keeps the queue before the runs:\n%s", view)
	}
}

func TestStationScreenWithoutPressureSwapOrProcesses(t *testing.T) {
	view := testStation()
	view.Pressure, view.PressureReasons = "ok", []string{}
	view.Memory = StationMemory{}
	view.CPU.UsedPercent = nil
	view.Runs, view.Queue, view.Processes = []StationRun{}, []StationQueued{}, []StationProcess{}
	m := stationModel(t, &fakeOperator{station: view}, 120, 30)

	text := ansi.Strip(m.View().Content)

	for _, want := range []string{"RAM    n/a", "RUNS  none", "QUEUE  none", "PROCESSES  not available", "(61% of 16 cores) "} {
		if !strings.Contains(text, want) {
			t.Errorf("view lacks %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"SWAP", "PRESSURE", "CPU 88%"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("view shows %q:\n%s", unwanted, text)
		}
	}
}

func TestStationKeyOpensAndClosesTheScreen(t *testing.T) {
	m := stationModel(t, &fakeOperator{station: testStation()}, 120, 30)

	m = pressDriven(t, m, "s")
	if m.screen != screenHome {
		t.Fatalf("screen %v after s, want the chat list", m.screen)
	}
	m = pressDriven(t, m, "s")
	m = pressDriven(t, m, "esc")
	if m.screen != screenHome {
		t.Fatalf("screen %v after esc, want the chat list", m.screen)
	}
}

func TestStationFromAnOpenChatReturnsToIt(t *testing.T) {
	fake := &fakeOperator{station: testStation()}
	m := sized(chatModel(t, fake), 140, 30)
	next, _ := m.setChatFocus(focusList)

	m = pressDriven(t, next.(model), "s")
	if m.screen != screenStation {
		t.Fatalf("screen %v, want the Station screen", m.screen)
	}
	m = pressDriven(t, m, "esc")

	if m.screen != screenChat || m.chat.id != testConversation {
		t.Fatalf("screen %v chat %q, want the open chat", m.screen, m.chat.id)
	}
}

func TestStationFromTheWorkplacesReturnsToThem(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	m := started(t, fake, "/start", 120)

	m = pressDriven(t, m, "s")
	m = pressDriven(t, m, "esc")

	if m.screen != screenWorkplaces {
		t.Fatalf("screen %v, want the workplaces", m.screen)
	}
}

func TestStationPollsOnlyWhileOpenAndNeverTwiceAtOnce(t *testing.T) {
	fake := &fakeOperator{station: testStation()}
	m := stationModel(t, fake, 120, 30)
	tickOnce := func(m model) model {
		return drive(t, m, func() tea.Msg { return tickMsg(time.Now()) })
	}

	m = tickOnce(m)
	if fake.stationRuns != 2 {
		t.Fatalf("%d requests after a tick on the open screen, want 2", fake.stationRuns)
	}
	m.station.loading = true
	if _, command := m.pollStation(); command != nil {
		t.Fatal("a poll while a request is in flight sent another one")
	}
	m.station.loading = false

	m = pressDriven(t, m, "esc")
	tickOnce(tickOnce(m))
	if fake.stationRuns != 2 {
		t.Fatalf("%d requests after ticks on a closed screen, want still 2", fake.stationRuns)
	}
}

func TestALateStationAnswerAfterCloseIsDropped(t *testing.T) {
	m := stationModel(t, &fakeOperator{station: testStation()}, 120, 30)
	m = pressDriven(t, m, "esc")
	m.station.loading = true

	next, _ := m.Update(stationMsg{view: StationView{}})

	if got := next.(model); got.station.loading || got.screen != screenHome {
		t.Fatalf("loading %v screen %v, want the request finished and the chat list kept", got.station.loading, got.screen)
	}
}

func TestAnOlderCoreShowsOneLineAndTheScreenKeepsWorking(t *testing.T) {
	fake := &fakeOperator{stationErr: &CoreError{Message: invalidArgumentsError}}
	m := stationModel(t, fake, 120, 30)

	view := ansi.Strip(m.View().Content)

	if m.screen != screenStation || m.popup.kind != popupNone || !strings.Contains(view, stationUnsupported) {
		t.Fatalf("screen %v popup %v, want the Station screen with the unsupported line:\n%s", m.screen, m.popup.kind, view)
	}
	fake.stationErr = nil
	fake.station = testStation()
	m = drive(t, m, func() tea.Msg { return tickMsg(time.Now()) })
	if view := ansi.Strip(m.View().Content); strings.Contains(view, stationUnsupported) || !strings.Contains(view, "RUNS (2)") {
		t.Fatalf("an upgraded core still shows the unsupported line:\n%s", view)
	}
}

func TestOtherStationErrorsShowAsALineNotAPopup(t *testing.T) {
	m := stationModel(t, &fakeOperator{stationErr: &CoreError{Message: "Station is busy"}}, 120, 30)

	if view := ansi.Strip(m.View().Content); m.popup.kind != popupNone || !strings.Contains(view, "Station is busy") {
		t.Fatalf("popup %v, want the error as a line:\n%s", m.popup.kind, view)
	}
}

func TestStationTextFromTheCoreIsCleaned(t *testing.T) {
	view := testStation()
	view.Runs[0].Label = "go\x1b[31mred"
	view.Queue[0].Reason = "mem\nory"
	view.Processes[0].Command = "evil\x07cmd"
	view.PressureReasons = []string{"memory\x1b]0;title\x07"}
	m := stationModel(t, &fakeOperator{station: view}, 160, 40)
	m.chat.view.Status.Station = &view.Snapshot

	content := m.View().Content + strings.Join(stationLines(&view.Snapshot, 200), "")

	for _, raw := range []string{"\x1b[31m", "\x07", "\x1b]0;"} {
		if strings.Contains(content, raw) {
			t.Fatalf("the view draws the raw control sequence %q", raw)
		}
	}
	text := ansi.Strip(content)
	for _, want := range []string{"go\uFFFD[31mred", "evil\uFFFDcmd", "mem ory"} {
		if !strings.Contains(text, want) {
			t.Errorf("view lacks the cleaned text %q:\n%s", want, text)
		}
	}
}

func TestStationHintShowsInTheListAndTheKeysPanel(t *testing.T) {
	m := sized(newModel(&fakeOperator{}, "/work"), 60, 24)

	m, _ = press(t, m, "?")

	if !m.keysPanel.open || !strings.Contains(ansi.Strip(m.View().Content), "station") {
		t.Fatalf("keys panel lacks the station key:\n%s", ansi.Strip(m.View().Content))
	}
	if !slices.Contains(m.workplacesHelp(), hint{"s", "station"}) || !slices.Contains(m.stationHelp(), hint{"esc", "back"}) {
		t.Fatal("the workplaces or the Station screen lack their station hints")
	}
}

func TestStationScreenHintsAreClickable(t *testing.T) {
	m := stationModel(t, &fakeOperator{station: testStation()}, 120, 30)

	found := false
	for _, item := range m.zones() {
		if item.id == "key:esc" {
			found = true
			next, command := click(t, m, item.x0, item.y)
			m = drive(t, next, command)
		}
	}

	if !found || m.screen != screenHome {
		t.Fatalf("esc hint found %v, screen %v after its click, want the chat list", found, m.screen)
	}
}
