package core

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/station"
	"github.com/witseko/agentcy/internal/wire"
)

// fixedSampler always returns the same reading.
type fixedSampler struct {
	sample station.Sample
}

func (sampler fixedSampler) Sample(time.Time) station.Sample { return sampler.sample }

// plentySample is a reading with plenty of free RAM and a quiet CPU.
var plentySample = station.Sample{Load1: 1, Load5: 1, CPUUsedPercent: -1, TotalMB: 1000, AvailableMB: 900}

// testStation returns a manager with a budget of cores, no reserve, and sample as the
// system reading.
func testStation(cores int, sample station.Sample) *station.Manager {
	settings := station.DefaultSettings()
	settings.TotalCores = cores
	settings.ReserveCores = 0
	return station.NewManager(func() *station.Settings { return settings }, fixedSampler{sample}, cores)
}

// stationRunLine is a valid station_run request for cores.
func stationRunLine(cores int) string {
	return line("action", "station_run", "cores", cores, "label", "go test", "directory", "/work/project")
}

// stationClient is one open station_run connection.
type stationClient struct {
	t          *testing.T
	connection net.Conn
	reader     *bufio.Reader
}

// openStationRun dials the daemon and sends payload on a connection that stays open.
func openStationRun(t *testing.T, daemon *testDaemon, payload string) *stationClient {
	t.Helper()
	connection, err := net.Dial("unix", daemon.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	if _, err := connection.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	return &stationClient{t: t, connection: connection, reader: bufio.NewReader(connection)}
}

// next reads the next reply line within 5 seconds and returns its result object.
func (client *stationClient) next() wire.Value {
	client.t.Helper()
	text := client.nextLine(5 * time.Second)
	return resultOf(client.t, text)
}

// nextLine reads one raw reply line within timeout.
func (client *stationClient) nextLine(timeout time.Duration) string {
	client.t.Helper()
	_ = client.connection.SetReadDeadline(time.Now().Add(timeout))
	text, err := client.reader.ReadString('\n')
	if err != nil {
		client.t.Fatalf("read station line: %v (got %q)", err, text)
	}
	return text
}

// expectSilence fails when a line arrives within wait.
func (client *stationClient) expectSilence(wait time.Duration) {
	client.t.Helper()
	_ = client.connection.SetReadDeadline(time.Now().Add(wait))
	if text, err := client.reader.ReadString('\n'); err == nil {
		client.t.Fatalf("unexpected line %q", text)
	}
}

// close ends the client's side of the run.
func (client *stationClient) close() {
	_ = client.connection.Close()
}

// expectGranted checks a granted line with cores and the default nice level.
func expectGranted(t *testing.T, result wire.Value, cores int64) {
	t.Helper()
	if result.Compact() != `{"state":"granted","cores":`+itoa(cores)+`,"nice":10}` {
		t.Fatalf("granted line %s, want %d cores", result.Compact(), cores)
	}
}

// expectQueued checks a queued line.
func expectQueued(t *testing.T, result wire.Value, want string) {
	t.Helper()
	if result.Compact() != want {
		t.Fatalf("queued line %s, want %s", result.Compact(), want)
	}
}

// itoa formats an int64 for expected JSON.
func itoa(number int64) string {
	return wire.IntValue(number).Compact()
}

// snapshotInt reads one integer field of the manager's snapshot.
func snapshotInt(manager *station.Manager, field string) int64 {
	value, _ := manager.Snapshot(time.Now()).Get(field)
	number, _ := value.IntOf()
	return number
}

func TestStationRunIsGrantedAtOnceAndReleasedOnClose(t *testing.T) {
	manager := testStation(8, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	client := openStationRun(t, daemon, stationRunLine(3))
	expectGranted(t, client.next(), 3)
	client.expectSilence(100 * time.Millisecond)
	if granted := snapshotInt(manager, "granted"); granted != 3 {
		t.Errorf("granted %d cores, want 3", granted)
	}
	client.close()
	if !eventually(t, 2*time.Second, func() bool { return !manager.Busy() }) {
		t.Error("the grant was not released when the client closed")
	}
}

func TestStationRunWithoutCoresGetsTheDefaultRequest(t *testing.T) {
	manager := testStation(8, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	client := openStationRun(t, daemon, line("action", "station_run", "label", "build", "directory", "/work", "cores", nil))
	expectGranted(t, client.next(), 4)
}

func TestStationRunQueuesThenIsGrantedWhenTheFirstCloses(t *testing.T) {
	manager := testStation(4, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	first := openStationRun(t, daemon, stationRunLine(4))
	expectGranted(t, first.next(), 4)
	second := openStationRun(t, daemon, stationRunLine(2))
	expectQueued(t, second.next(), `{"state":"queued","position":1,"reason":"cores","cores":2,"budget":4,"granted":4}`)
	second.expectSilence(100 * time.Millisecond)
	first.close()
	expectGranted(t, second.next(), 2)
}

func TestStationRunRepeatsTheQueuedLineWhenThePositionChanges(t *testing.T) {
	manager := testStation(4, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	holder := openStationRun(t, daemon, stationRunLine(4))
	expectGranted(t, holder.next(), 4)
	ahead := openStationRun(t, daemon, stationRunLine(4))
	expectQueued(t, ahead.next(), `{"state":"queued","position":1,"reason":"cores","cores":4,"budget":4,"granted":4}`)
	behind := openStationRun(t, daemon, stationRunLine(1))
	expectQueued(t, behind.next(), `{"state":"queued","position":2,"reason":"cores","cores":1,"budget":4,"granted":4}`)
	ahead.close()
	expectQueued(t, behind.next(), `{"state":"queued","position":1,"reason":"cores","cores":1,"budget":4,"granted":4}`)
	holder.close()
	expectGranted(t, behind.next(), 1)
}

func TestStationRunWaiterIsReleasedWhenTheClientDisconnects(t *testing.T) {
	manager := testStation(4, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	holder := openStationRun(t, daemon, stationRunLine(4))
	expectGranted(t, holder.next(), 4)
	waiter := openStationRun(t, daemon, stationRunLine(2))
	waiter.next()
	waiter.close()
	if !eventually(t, 2*time.Second, func() bool { return snapshotInt(manager, "queued") == 0 }) {
		t.Fatal("the waiter stayed in the queue after its client left")
	}
	if granted := snapshotInt(manager, "granted"); granted != 4 {
		t.Errorf("granted %d cores, want the holder's 4", granted)
	}
}

func TestStationRunWaitsOnTheMemoryGate(t *testing.T) {
	low := plentySample
	low.AvailableMB = 50
	manager := testStation(4, low)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	client := openStationRun(t, daemon, stationRunLine(1))
	expectQueued(t, client.next(), `{"state":"queued","position":1,"reason":"memory","cores":1,"budget":4,"granted":0}`)
}

func TestDrainEndsAStationRunConnection(t *testing.T) {
	manager := testStation(4, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager, ShutdownGrace: 10 * time.Second})
	client := openStationRun(t, daemon, stationRunLine(2))
	expectGranted(t, client.next(), 2)
	started := time.Now()
	if err := daemon.stop(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("stop took %v, want the run connection to end at once", elapsed)
	}
	_ = client.connection.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := client.reader.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Errorf("read after drain: %v, want EOF", err)
	}
	if manager.Busy() {
		t.Error("the grant was not released at drain")
	}
}

func TestIdleCheckWaitsForAStationGrant(t *testing.T) {
	manager := testStation(4, plentySample)
	handler := &fakeHandler{hasActiveWork: func() (bool, error) { return false, nil }}
	daemon := startDaemon(t, handler, Options{Station: manager, IdleInterval: 50 * time.Millisecond})
	client := openStationRun(t, daemon, stationRunLine(2))
	expectGranted(t, client.next(), 2)
	select {
	case err := <-daemon.done:
		daemon.done <- err
		t.Fatal("the core stopped while a run held a grant")
	case <-time.After(300 * time.Millisecond):
	}
	client.close()
	if err := daemon.wait(5 * time.Second); err != nil {
		t.Fatalf("idle exit returned %v", err)
	}
}

func TestIdleCheckWaitsForAStationWaiter(t *testing.T) {
	low := plentySample
	low.AvailableMB = 50
	manager := testStation(4, low)
	handler := &fakeHandler{hasActiveWork: func() (bool, error) { return false, nil }}
	daemon := startDaemon(t, handler, Options{Station: manager, IdleInterval: 50 * time.Millisecond})
	client := openStationRun(t, daemon, stationRunLine(1))
	client.next()
	select {
	case err := <-daemon.done:
		daemon.done <- err
		t.Fatal("the core stopped while a run waited")
	case <-time.After(300 * time.Millisecond):
	}
	client.close()
	if err := daemon.wait(5 * time.Second); err != nil {
		t.Fatalf("idle exit returned %v", err)
	}
}

func TestStationRunOverTheBoundsGetsTheError(t *testing.T) {
	manager := testStation(1024, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	for range 128 {
		if _, err := manager.Request(station.RunSpec{Cores: 1, Label: "fill", Directory: "/work"}, time.Now()); err != nil {
			t.Fatalf("filling the manager: %v", err)
		}
	}
	reply := daemon.send(stationRunLine(1), false)
	if got := errorOf(t, reply); got != "Too many station runs" {
		t.Errorf("error %q, want Too many station runs (%s)", got, reply)
	}
}

func TestInvalidStationRunFieldsAreRejected(t *testing.T) {
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: testStation(4, plentySample)})
	base := []any{"action", "station_run", "label", "go", "directory", "/work"}
	with := func(fields ...any) string { return line(append(append([]any{}, base...), fields...)...) }
	cases := map[string]string{
		"zero cores":           with("cores", 0),
		"too many cores":       with("cores", 1025),
		"text cores":           with("cores", "4"),
		"empty label":          line("action", "station_run", "label", " ", "directory", "/work"),
		"long label":           line("action", "station_run", "label", strings.Repeat("l", 65), "directory", "/work"),
		"control in label":     line("action", "station_run", "label", "go\u0007", "directory", "/work"),
		"no label":             line("action", "station_run", "directory", "/work"),
		"relative directory":   line("action", "station_run", "label", "go", "directory", "work"),
		"newline in directory": line("action", "station_run", "label", "go", "directory", "/work\nx"),
		"long directory":       line("action", "station_run", "label", "go", "directory", "/"+strings.Repeat("d", 4096)),
		"no directory":         line("action", "station_run", "label", "go"),
		"bad reattach":         with("reattach", "maybe"),
		"workspace field":      with("workspace", testWorkspace),
		"token field":          with("token", testToken),
	}
	for name, payload := range cases {
		if got := errorOf(t, daemon.send(payload, false)); got != wire.InvalidArguments {
			t.Errorf("%s: error %q, want %q", name, got, wire.InvalidArguments)
		}
	}
}

func TestOperatorStationNeedsTheKeyAndReturnsTheSnapshotWithProcesses(t *testing.T) {
	manager := testStation(4, plentySample)
	daemon := startDaemon(t, &fakeHandler{}, Options{Station: manager})
	if got := errorOf(t, daemon.send(line("version", 1, "action", "operator_station"), false)); got != wire.OperatorKeyRejected {
		t.Errorf("without a key: %q, want %q", got, wire.OperatorKeyRejected)
	}
	if got := errorOf(t, daemon.send(line("version", 1, "key", "wrong", "action", "operator_station"), false)); got != wire.OperatorKeyRejected {
		t.Errorf("with a wrong key: %q, want %q", got, wire.OperatorKeyRejected)
	}
	key := daemon.operatorKeyText()
	if got := errorOf(t, daemon.send(line("version", 1, "key", key, "action", "operator_station", "directory", "/work"), false)); got != wire.InvalidArguments {
		t.Errorf("with an extra field: %q, want %q", got, wire.InvalidArguments)
	}
	client := openStationRun(t, daemon, stationRunLine(3))
	expectGranted(t, client.next(), 3)
	result := resultOf(t, daemon.send(line("version", 1, "key", key, "action", "operator_station"), false))
	wantKeys := "cores budget granted queued pressure pressure_reasons cpu memory runs queue processes"
	if got := strings.Join(result.Keys(), " "); got != wantKeys {
		t.Errorf("result keys %q, want %q", got, wantKeys)
	}
	processes, _ := result.Get("processes")
	if processes.Kind != wire.Array {
		t.Errorf("processes is %s, want an array", processes.Compact())
	}
	runs, _ := result.Get("runs")
	if runs.Compact() != `[{"label":"go test","folder":"/work/project","cores":3,"age_seconds":0}]` {
		t.Errorf("runs %s, want the open run", runs.Compact())
	}
	if logs := daemon.logs.String(); strings.Contains(logs, "go test") || strings.Contains(logs, "/work/project") {
		t.Error("the run's label or folder appears in the log")
	}
}

func TestRequestContextCarriesTheStation(t *testing.T) {
	manager := testStation(4, plentySample)
	var seen *station.Manager
	handler := &fakeHandler{member: func(ctx context.Context, request wire.Request) (Outcome, error) {
		seen = StationFromContext(ctx)
		return resultNaming(request.Action()), nil
	}}
	daemon := startDaemon(t, handler, Options{Station: manager})
	daemon.send(statusLine(), false)
	if seen != manager {
		t.Error("the member request context does not carry the daemon's station")
	}
	if StationFromContext(context.Background()) != nil {
		t.Error("a plain context carries a station")
	}
}
