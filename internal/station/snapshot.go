package station

import (
	"math"
	"strconv"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// maxSnapshotEntries caps the runs and queue lists of a snapshot.
const maxSnapshotEntries = 16

// criticalLoadPercent is the 1 minute load, in percent of the cores, of critical CPU
// pressure.
const criticalLoadPercent = 200

// The pressure levels of a snapshot.
const (
	PressureOK       = "ok"
	PressureHigh     = "high"
	PressureCritical = "critical"
)

// CPU is the cpu object of a station snapshot. UsedPercent is set on Linux only, once the
// core has a previous reading.
type CPU struct {
	Load1       float64 `json:"load1"`
	Load5       float64 `json:"load5"`
	LoadPercent int64   `json:"load_percent"`
	UsedPercent *int64  `json:"used_percent,omitempty"`
}

// Memory is the memory object of a station snapshot, in MB. A TotalMB of 0 means not
// available.
type Memory struct {
	TotalMB          int64 `json:"total_mb"`
	AvailableMB      int64 `json:"available_mb"`
	AvailablePercent int64 `json:"available_percent"`
	SwapUsedMB       int64 `json:"swap_used_mb"`
	SwapTotalMB      int64 `json:"swap_total_mb"`
}

// RunEntry is one heavy command that holds a grant of cores.
type RunEntry struct {
	Label      string `json:"label"`
	Folder     string `json:"folder"`
	Cores      int    `json:"cores"`
	AgeSeconds int64  `json:"age_seconds"`
}

// QueueEntry is one heavy command that waits for cores or memory, in queue order.
type QueueEntry struct {
	Label          string `json:"label"`
	Folder         string `json:"folder"`
	Cores          int    `json:"cores"`
	WaitingSeconds int64  `json:"waiting_seconds"`
	Reason         string `json:"reason"`
}

// Snapshot is the wire shape of the `station` object in conversation status and
// operator_station.
type Snapshot struct {
	Cores           int          `json:"cores"`
	Budget          int          `json:"budget"`
	Granted         int          `json:"granted"`
	Queued          int          `json:"queued"`
	Pressure        string       `json:"pressure"`
	PressureReasons []string     `json:"pressure_reasons"`
	CPU             CPU          `json:"cpu"`
	Memory          Memory       `json:"memory"`
	Runs            []RunEntry   `json:"runs"`
	Queue           []QueueEntry `json:"queue"`
}

// View is the wire shape of the operator_station result: Snapshot with the busiest
// processes appended.
type View struct {
	Snapshot
	Processes []Process `json:"processes"`
}

// Snapshot returns the ordered `station` object: cores, budget, granted, queued,
// pressure, pressure_reasons, cpu, memory, runs and queue. On Linux cpu also carries
// used_percent once a previous reading exists.
func (manager *Manager) Snapshot(now time.Time) wire.Value {
	limits := manager.limits()
	sample := manager.sampler.Sample(now)
	level, reasons := pressure(sample, limits)

	manager.mutex.Lock()
	granted := manager.grantedLocked()
	queued := len(manager.waiting)
	runs := manager.runsValueLocked(now)
	queue := manager.queueValueLocked(now)
	manager.mutex.Unlock()

	value := wire.NewObject()
	value.Set("cores", wire.IntValue(int64(limits.cores)))
	value.Set("budget", wire.IntValue(int64(limits.budget)))
	value.Set("granted", wire.IntValue(int64(granted)))
	value.Set("queued", wire.IntValue(int64(queued)))
	value.Set("pressure", wire.TextValue(level))
	value.Set("pressure_reasons", wire.TextList(reasons))
	value.Set("cpu", cpuValue(sample, limits))
	value.Set("memory", memoryValue(sample))
	value.Set("runs", runs)
	value.Set("queue", queue)
	return value
}

// pressure returns the pressure level and the resources behind it, "cpu" before
// "memory". A resource whose value is not available never raises the level.
func pressure(sample Sample, limits limits) (string, []string) {
	cpuLevel := cpuPressure(sample, limits)
	memoryLevel := memoryPressure(sample, limits)
	reasons := []string{}
	if cpuLevel != PressureOK {
		reasons = append(reasons, ReasonCPU)
	}
	if memoryLevel != PressureOK {
		reasons = append(reasons, ReasonMemory)
	}
	if cpuLevel == PressureCritical || memoryLevel == PressureCritical {
		return PressureCritical, reasons
	}
	if len(reasons) > 0 {
		return PressureHigh, reasons
	}
	return PressureOK, reasons
}

// cpuPressure rates the 1 minute load against the cores. load_alert_percent 0 disables
// CPU alerts.
func cpuPressure(sample Sample, limits limits) string {
	if limits.loadAlertPercent <= 0 {
		return PressureOK
	}
	percent := loadPercent(sample, limits)
	switch {
	case percent >= criticalLoadPercent:
		return PressureCritical
	case percent >= float64(limits.loadAlertPercent):
		return PressureHigh
	default:
		return PressureOK
	}
}

// memoryPressure rates available RAM: critical under the RAM gate or on the operating
// system's critical signal, high under memory_alert_percent.
func memoryPressure(sample Sample, limits limits) string {
	if sample.MemoryCritical || belowMemoryGate(sample, limits) {
		return PressureCritical
	}
	if limits.memoryAlertPercent > 0 && sample.TotalMB > 0 &&
		sample.AvailableMB*100 < int64(limits.memoryAlertPercent)*sample.TotalMB {
		return PressureHigh
	}
	return PressureOK
}

// loadPercent returns the 1 minute load in percent of the station's cores.
func loadPercent(sample Sample, limits limits) float64 {
	return sample.Load1 * 100 / float64(limits.cores)
}

// cpuValue encodes the cpu object.
func cpuValue(sample Sample, limits limits) wire.Value {
	value := wire.NewObject()
	value.Set("load1", decimalValue(sample.Load1))
	value.Set("load5", decimalValue(sample.Load5))
	value.Set("load_percent", wire.IntValue(int64(math.Round(loadPercent(sample, limits)))))
	if sample.CPUUsedPercent >= 0 {
		value.Set("used_percent", wire.IntValue(int64(sample.CPUUsedPercent)))
	}
	return value
}

// memoryValue encodes the memory object. A total of 0 means not available; the percent
// is then 0 too.
func memoryValue(sample Sample) wire.Value {
	percent := int64(0)
	if sample.TotalMB > 0 {
		percent = sample.AvailableMB * 100 / sample.TotalMB
	}
	value := wire.NewObject()
	value.Set("total_mb", wire.IntValue(sample.TotalMB))
	value.Set("available_mb", wire.IntValue(sample.AvailableMB))
	value.Set("available_percent", wire.IntValue(percent))
	value.Set("swap_used_mb", wire.IntValue(sample.SwapUsedMB))
	value.Set("swap_total_mb", wire.IntValue(sample.SwapTotalMB))
	return value
}

// runsValueLocked encodes up to maxSnapshotEntries running tickets, oldest first.
func (manager *Manager) runsValueLocked(now time.Time) wire.Value {
	items := []wire.Value{}
	for _, ticket := range manager.running[:min(len(manager.running), maxSnapshotEntries)] {
		item := wire.NewObject()
		item.Set("label", wire.TextValue(ticket.label))
		item.Set("folder", wire.TextValue(ticket.directory))
		item.Set("cores", wire.IntValue(int64(ticket.cores)))
		item.Set("age_seconds", wire.IntValue(secondsSince(ticket.startedAt, now)))
		items = append(items, item)
	}
	return wire.ListValue(items)
}

// queueValueLocked encodes up to maxSnapshotEntries waiting tickets in queue order.
func (manager *Manager) queueValueLocked(now time.Time) wire.Value {
	items := []wire.Value{}
	for _, ticket := range manager.waiting[:min(len(manager.waiting), maxSnapshotEntries)] {
		item := wire.NewObject()
		item.Set("label", wire.TextValue(ticket.label))
		item.Set("folder", wire.TextValue(ticket.directory))
		item.Set("cores", wire.IntValue(int64(ticket.cores)))
		item.Set("waiting_seconds", wire.IntValue(secondsSince(ticket.queuedAt, now)))
		item.Set("reason", wire.TextValue(ticket.position.Reason))
		items = append(items, item)
	}
	return wire.ListValue(items)
}

// secondsSince returns the whole seconds from start to now, never negative.
func secondsSince(start, now time.Time) int64 {
	return max(int64(now.Sub(start)/time.Second), 0)
}

// decimalValue encodes a number rounded to two decimals, such as 9.8 or 12. A number
// that is not finite encodes as 0.
func decimalValue(number float64) wire.Value {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		number = 0
	}
	rounded := math.Round(number*100) / 100
	return wire.Value{Kind: wire.Number, Literal: strconv.FormatFloat(rounded, 'f', -1, 64)}
}
