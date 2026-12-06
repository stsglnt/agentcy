package station

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeSampler returns a fixed reading that a test can change.
type fakeSampler struct {
	sample Sample
}

// Sample returns the fixed reading.
func (sampler *fakeSampler) Sample(time.Time) Sample {
	return sampler.sample
}

// plentyOfMemory is a reading with 50 percent of 32 GiB available and a calm CPU.
func plentyOfMemory() Sample {
	return Sample{Load1: 2, Load5: 1.5, CPUUsedPercent: -1, TotalMB: 32768, AvailableMB: 16384}
}

// startTime is the fixed clock of the tests.
var startTime = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

// newTestManager returns a 16-core manager (budget 12, default 6) with settings and a
// fake sampler.
func newTestManager(settings *Settings) (*Manager, *fakeSampler) {
	sampler := &fakeSampler{sample: plentyOfMemory()}
	return NewManager(func() *Settings { return settings }, sampler, 16), sampler
}

// mustRequest requests spec and fails the test on an error.
func mustRequest(t *testing.T, manager *Manager, spec RunSpec, now time.Time) *Ticket {
	t.Helper()
	ticket, err := manager.Request(spec, now)
	if err != nil {
		t.Fatalf("Request(%+v) = %v", spec, err)
	}
	return ticket
}

// grantOf returns the ticket's grant, or false when it is not granted.
func grantOf(ticket *Ticket) (Grant, bool) {
	select {
	case grant := <-ticket.Granted():
		return grant, true
	default:
		return Grant{}, false
	}
}

// requireGranted fails unless the ticket is granted with cores.
func requireGranted(t *testing.T, ticket *Ticket, cores int) {
	t.Helper()
	grant, ok := grantOf(ticket)
	if !ok {
		t.Fatalf("ticket %q not granted; position %+v", ticket.label, ticket.Position())
	}
	if grant.Cores != cores {
		t.Fatalf("ticket %q granted %d cores; want %d", ticket.label, grant.Cores, cores)
	}
}

// requireWaiting fails unless the ticket waits at position with reason.
func requireWaiting(t *testing.T, ticket *Ticket, position int, reason string) {
	t.Helper()
	if _, ok := grantOf(ticket); ok {
		t.Fatalf("ticket %q granted; want waiting", ticket.label)
	}
	got := ticket.Position()
	if got.Position != position || got.Reason != reason {
		t.Fatalf("ticket %q position %+v; want %d %q", ticket.label, got, position, reason)
	}
}

func TestDefaultRequestGivesHalfTheBudgetAndTheThirdWaits(t *testing.T) {
	manager, _ := newTestManager(nil)
	first := mustRequest(t, manager, RunSpec{Label: "go"}, startTime)
	second := mustRequest(t, manager, RunSpec{Label: "pytest"}, startTime)
	third := mustRequest(t, manager, RunSpec{Label: "cargo"}, startTime)

	requireGranted(t, first, 6)
	requireGranted(t, second, 6)
	requireWaiting(t, third, 1, ReasonCores)
	if position := third.Position(); position.Cores != 6 || position.Budget != 12 || position.Granted != 12 {
		t.Errorf("position %+v; want cores 6, budget 12, granted 12", position)
	}
}

func TestPositionCarriesTheConfiguredDefaultAndTheClampedRequest(t *testing.T) {
	settings := DefaultSettings()
	settings.DefaultCores = 5
	manager, _ := newTestManager(settings)
	holder := mustRequest(t, manager, RunSpec{Label: "go", Cores: 12}, startTime)
	byDefault := mustRequest(t, manager, RunSpec{Label: "pytest"}, startTime)
	clamped := mustRequest(t, manager, RunSpec{Label: "cargo", Cores: 20}, startTime)

	requireGranted(t, holder, 12)
	requireWaiting(t, byDefault, 1, ReasonCores)
	requireWaiting(t, clamped, 2, ReasonCores)
	if cores := byDefault.Position().Cores; cores != 5 {
		t.Errorf("default request waits for %d cores; want the configured 5", cores)
	}
	if cores := clamped.Position().Cores; cores != 12 {
		t.Errorf("request of 20 waits for %d cores; want the budget 12", cores)
	}
}

func TestGrantCarriesTheNiceLevel(t *testing.T) {
	settings := DefaultSettings()
	settings.Nice = 7
	manager, _ := newTestManager(settings)
	grant, _ := grantOf(mustRequest(t, manager, RunSpec{Cores: 1}, startTime))
	if grant.Nice != 7 {
		t.Errorf("nice %d; want 7", grant.Nice)
	}
}

func TestReleaseGrantsTheNextInFIFOOrder(t *testing.T) {
	manager, _ := newTestManager(nil)
	first := mustRequest(t, manager, RunSpec{Cores: 12, Label: "first"}, startTime)
	second := mustRequest(t, manager, RunSpec{Cores: 6, Label: "second"}, startTime)
	third := mustRequest(t, manager, RunSpec{Cores: 6, Label: "third"}, startTime)
	requireGranted(t, first, 12)
	requireWaiting(t, second, 1, ReasonCores)
	requireWaiting(t, third, 2, ReasonCores)

	manager.Release(first, startTime.Add(time.Minute))

	requireGranted(t, second, 6)
	requireGranted(t, third, 6)
}

func TestHeadOfLineBlockingStopsSmallerRequestsBehindALargeOne(t *testing.T) {
	manager, _ := newTestManager(nil)
	running := mustRequest(t, manager, RunSpec{Cores: 8, Label: "running"}, startTime)
	large := mustRequest(t, manager, RunSpec{Cores: 8, Label: "large"}, startTime)
	small := mustRequest(t, manager, RunSpec{Cores: 1, Label: "small"}, startTime)
	requireGranted(t, running, 8)
	requireWaiting(t, large, 1, ReasonCores)
	// Four cores are free, but the small request must not pass the large one.
	requireWaiting(t, small, 2, ReasonCores)

	manager.Release(large, startTime)

	requireGranted(t, small, 1)
}

func TestPositionChangeSignalsChanged(t *testing.T) {
	manager, _ := newTestManager(nil)
	mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	head := mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	second := mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	<-second.Changed()

	manager.Release(head, startTime)

	select {
	case <-second.Changed():
	default:
		t.Fatal("no Changed signal after moving to the head")
	}
	requireWaiting(t, second, 1, ReasonCores)
}

func TestRequestsAreClampedToTheMaximumAndAtLeastOne(t *testing.T) {
	settings := DefaultSettings()
	settings.MaxCoresPerRun = 4
	manager, _ := newTestManager(settings)
	requireGranted(t, mustRequest(t, manager, RunSpec{Cores: 100}, startTime), 4)

	unclamped, _ := newTestManager(nil)
	requireGranted(t, mustRequest(t, unclamped, RunSpec{Cores: 100}, startTime), 12)
}

func TestNegativeRequestUsesTheDefault(t *testing.T) {
	manager, _ := newTestManager(nil)
	requireGranted(t, mustRequest(t, manager, RunSpec{Cores: -3}, startTime), 6)
}

func TestResolveLimitsAppliesTheAutomaticDefaults(t *testing.T) {
	cases := []struct {
		name                                 string
		settings                             *Settings
		detected                             int
		cores, budget, defaultCores, maximum int
	}{
		{"16 cores", nil, 16, 16, 12, 6, 12},
		{"8 cores", nil, 8, 8, 6, 3, 6},
		{"one core keeps a budget of one", nil, 1, 1, 1, 1, 1},
		{"configured total", &Settings{TotalCores: 32, ReserveCores: -1}, 16, 32, 24, 12, 24},
		{"zero reserve", &Settings{ReserveCores: 0}, 16, 16, 16, 8, 16},
		{"default above maximum", &Settings{ReserveCores: -1, DefaultCores: 10, MaxCoresPerRun: 4}, 16, 16, 12, 4, 4},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := resolveLimits(testCase.settings, testCase.detected)
			if got.cores != testCase.cores || got.budget != testCase.budget ||
				got.defaultCores != testCase.defaultCores || got.maxPerRun != testCase.maximum {
				t.Errorf("limits %+v", got)
			}
		})
	}
}

func TestReleaseIsIdempotentAndAcceptsNil(t *testing.T) {
	manager, _ := newTestManager(nil)
	first := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)
	second := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)
	third := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)

	manager.Release(first, startTime)
	manager.Release(first, startTime)
	manager.Release(nil, startTime)

	requireGranted(t, third, 6)
	fourth := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)
	requireWaiting(t, fourth, 1, ReasonCores)
	manager.Release(second, startTime)
	manager.Release(third, startTime)
	manager.Release(fourth, startTime)
	if manager.Busy() {
		t.Error("Busy after releasing everything")
	}
}

func TestReleasingAWaiterRemovesItFromTheQueue(t *testing.T) {
	manager, _ := newTestManager(nil)
	mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	waiter := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)
	behind := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)

	manager.Release(waiter, startTime)

	requireWaiting(t, behind, 1, ReasonCores)
	if queued, _ := manager.Snapshot(startTime).Get("queued"); queued.Literal != "1" {
		t.Errorf("queued %s; want 1", queued.Literal)
	}
}

func TestBusyReportsGrantsAndWaiters(t *testing.T) {
	manager, _ := newTestManager(nil)
	if manager.Busy() {
		t.Fatal("Busy with nothing requested")
	}
	ticket := mustRequest(t, manager, RunSpec{}, startTime)
	if !manager.Busy() {
		t.Fatal("not Busy with a grant")
	}
	manager.Release(ticket, startTime)
	if manager.Busy() {
		t.Fatal("Busy after release")
	}
}

func TestTheSixtyFifthWaiterIsRefused(t *testing.T) {
	manager, _ := newTestManager(nil)
	mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	for index := 0; index < maxWaiting; index++ {
		mustRequest(t, manager, RunSpec{Cores: 1}, startTime)
	}
	if _, err := manager.Request(RunSpec{Cores: 1}, startTime); !errors.Is(err, ErrTooManyRuns) {
		t.Fatalf("65th waiter error %v; want ErrTooManyRuns", err)
	}
}

func TestTheSixtyFifthRunIsRefused(t *testing.T) {
	settings := DefaultSettings()
	settings.TotalCores = 1024
	manager, _ := newTestManager(settings)
	for index := 0; index < maxRunning; index++ {
		requireGranted(t, mustRequest(t, manager, RunSpec{Cores: 1}, startTime), 1)
	}
	waiter := mustRequest(t, manager, RunSpec{Cores: 1}, startTime)
	requireWaiting(t, waiter, 1, ReasonCores)
	if _, err := manager.Request(RunSpec{Cores: 1, Reattach: true}, startTime); !errors.Is(err, ErrTooManyRuns) {
		t.Fatalf("65th reattach error %v; want ErrTooManyRuns", err)
	}
}

func TestReattachIsCountedAtOnceOverBudget(t *testing.T) {
	manager, _ := newTestManager(nil)
	mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	waiter := mustRequest(t, manager, RunSpec{Cores: 6}, startTime)

	reattached := mustRequest(t, manager, RunSpec{Cores: 6, Reattach: true}, startTime)

	requireGranted(t, reattached, 6)
	requireWaiting(t, waiter, 1, ReasonCores)
	if granted, _ := manager.Snapshot(startTime).Get("granted"); granted.Literal != "18" {
		t.Errorf("granted %s; want 18", granted.Literal)
	}
}

// lowMemory is a reading with 5 percent of 32 GiB available.
func lowMemory() Sample {
	sample := plentyOfMemory()
	sample.AvailableMB = 1638
	return sample
}

func TestMemoryGateWaitsWithoutLimitWhileARunHoldsAGrant(t *testing.T) {
	manager, sampler := newTestManager(nil)
	running := mustRequest(t, manager, RunSpec{Cores: 2}, startTime)
	requireGranted(t, running, 2)
	sampler.sample = lowMemory()

	waiter := mustRequest(t, manager, RunSpec{Cores: 2}, startTime)
	manager.Poll(startTime.Add(24 * time.Hour))

	requireWaiting(t, waiter, 1, ReasonMemory)

	sampler.sample = plentyOfMemory()
	manager.Poll(startTime.Add(25 * time.Hour))
	requireGranted(t, waiter, 2)
}

func TestMemoryGateAdmitsOneRunAfterTheMaximumWaitWhenNoneHoldsAGrant(t *testing.T) {
	manager, sampler := newTestManager(nil)
	sampler.sample = lowMemory()
	first := mustRequest(t, manager, RunSpec{Cores: 2, Label: "first"}, startTime)
	second := mustRequest(t, manager, RunSpec{Cores: 2, Label: "second"}, startTime)

	manager.Poll(startTime.Add(299 * time.Second))
	requireWaiting(t, first, 1, ReasonMemory)

	manager.Poll(startTime.Add(300 * time.Second))
	requireGranted(t, first, 2)
	requireWaiting(t, second, 1, ReasonMemory)

	manager.Poll(startTime.Add(time.Hour))
	requireWaiting(t, second, 1, ReasonMemory)
}

func TestMemoryGateClosesOnTheOperatingSystemCriticalSignal(t *testing.T) {
	manager, sampler := newTestManager(nil)
	sampler.sample.MemoryCritical = true
	requireWaiting(t, mustRequest(t, manager, RunSpec{}, startTime), 1, ReasonMemory)
}

func TestMemoryGateIsDisabledAtZeroPercent(t *testing.T) {
	settings := DefaultSettings()
	settings.MemoryMinAvailablePercent = 0
	manager, sampler := newTestManager(settings)
	sampler.sample = lowMemory()
	sampler.sample.MemoryCritical = true
	requireGranted(t, mustRequest(t, manager, RunSpec{}, startTime), 6)
}

func TestCoresAreReportedBeforeMemory(t *testing.T) {
	manager, sampler := newTestManager(nil)
	mustRequest(t, manager, RunSpec{Cores: 12}, startTime)
	sampler.sample = lowMemory()
	requireWaiting(t, mustRequest(t, manager, RunSpec{}, startTime), 1, ReasonCores)
}

func TestPressureLevels(t *testing.T) {
	cases := []struct {
		name    string
		sample  Sample
		level   string
		reasons string
	}{
		{"calm", plentyOfMemory(), PressureOK, ""},
		{"load at 125 percent", Sample{Load1: 20, TotalMB: 100, AvailableMB: 50}, PressureHigh, "cpu"},
		{"load just under 125 percent", Sample{Load1: 19.9, TotalMB: 100, AvailableMB: 50}, PressureOK, ""},
		{"load at 200 percent", Sample{Load1: 32, TotalMB: 100, AvailableMB: 50}, PressureCritical, "cpu"},
		{"memory under 15 percent", Sample{TotalMB: 100, AvailableMB: 14}, PressureHigh, "memory"},
		{"memory under the gate", Sample{TotalMB: 100, AvailableMB: 9}, PressureCritical, "memory"},
		{"operating system critical", Sample{TotalMB: 100, AvailableMB: 50, MemoryCritical: true}, PressureCritical, "memory"},
		{"both", Sample{Load1: 20, TotalMB: 100, AvailableMB: 9}, PressureCritical, "cpu,memory"},
		{"memory not available", Sample{Load1: 1}, PressureOK, ""},
	}
	limits := resolveLimits(nil, 16)
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			level, reasons := pressure(testCase.sample, limits)
			if level != testCase.level || strings.Join(reasons, ",") != testCase.reasons {
				t.Errorf("pressure = %s %v; want %s %q", level, reasons, testCase.level, testCase.reasons)
			}
		})
	}
}

func TestZeroAlertPercentsDisableHighPressure(t *testing.T) {
	settings := DefaultSettings()
	settings.LoadAlertPercent = 0
	settings.MemoryAlertPercent = 0
	level, _ := pressure(Sample{Load1: 40, TotalMB: 100, AvailableMB: 12}, resolveLimits(settings, 16))
	if level != PressureOK {
		t.Errorf("level %s; want ok", level)
	}
}

func TestSnapshotFieldOrder(t *testing.T) {
	manager, sampler := newTestManager(nil)
	mustRequest(t, manager, RunSpec{Cores: 6, Label: "go", Directory: "/work/a"}, startTime)
	mustRequest(t, manager, RunSpec{Cores: 12, Label: "pytest", Directory: "/work/b"}, startTime.Add(29*time.Second))
	sampler.sample = Sample{Load1: 9.8, Load5: 7.1, CPUUsedPercent: 55, TotalMB: 32768, AvailableMB: 3170, SwapUsedMB: 5685, SwapTotalMB: 7168}

	got := manager.Snapshot(startTime.Add(41 * time.Second)).Compact()

	want := `{"cores":16,"budget":12,"granted":6,"queued":1,"pressure":"critical","pressure_reasons":["memory"],` +
		`"cpu":{"load1":9.8,"load5":7.1,"load_percent":61,"used_percent":55},` +
		`"memory":{"total_mb":32768,"available_mb":3170,"available_percent":9,"swap_used_mb":5685,"swap_total_mb":7168},` +
		`"runs":[{"label":"go","folder":"/work/a","cores":6,"age_seconds":41}],` +
		`"queue":[{"label":"pytest","folder":"/work/b","cores":12,"waiting_seconds":12,"reason":"cores"}]}`
	if got != want {
		t.Errorf("snapshot\n got %s\nwant %s", got, want)
	}
}

func TestSnapshotOmitsUsedPercentWhenNotAvailable(t *testing.T) {
	manager, _ := newTestManager(nil)
	cpu, _ := manager.Snapshot(startTime).Get("cpu")
	if cpu.Has("used_percent") {
		t.Errorf("cpu %s has used_percent", cpu.Compact())
	}
}

func TestSnapshotListsAreCappedAtSixteen(t *testing.T) {
	settings := DefaultSettings()
	settings.TotalCores = 40
	settings.ReserveCores = 0
	manager, _ := newTestManager(settings)
	for index := 0; index < 20; index++ {
		mustRequest(t, manager, RunSpec{Cores: 2}, startTime)
	}
	for index := 0; index < 20; index++ {
		mustRequest(t, manager, RunSpec{Cores: 2}, startTime)
	}
	snapshot := manager.Snapshot(startTime)
	runs, _ := snapshot.Get("runs")
	queue, _ := snapshot.Get("queue")
	queued, _ := snapshot.Get("queued")
	if len(runs.Items) != 16 || len(queue.Items) != 16 || queued.Literal != "20" {
		t.Errorf("runs %d, queue %d, queued %s; want 16, 16, 20", len(runs.Items), len(queue.Items), queued.Literal)
	}
}
