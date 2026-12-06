package shim

import (
	"fmt"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// The station values of the core's status that the shim reads.
const (
	stationPressureOK       = "ok"
	stationPressureHigh     = "high"
	stationPressureCritical = "critical"
	stationReasonCPU        = "cpu"
	stationReasonMemory     = "memory"
)

// The bands of the station notes. A higher band notes again; band 0 forgets the key.
const (
	stationBandHigh     = 1
	stationBandCritical = 2
	stationBandQueued   = 1
)

// The keys of the station notes in the listen state, after the caller's digest.
const (
	stationPressureKey = "#station-pressure"
	stationQueueKey    = "#station-queue"
)

// The station notes of a lead's 'next'. They are not from the Python shim.
const (
	stationMemoryNote = " The computer is short of memory (%d percent free).%s Do not start more heavy work; put heavy tasks in sequence."
	stationCPUNote    = " The computer is short of CPU (load at %d percent of its cores).%s Do not start more heavy work; put heavy tasks in sequence."
	stationBothNote   = " The computer is short of CPU and memory (load at %d percent of its cores, %d percent of memory free).%s Do not start more heavy work; put heavy tasks in sequence."
	stationQueueNote  = " %s for cores. Put heavy tasks in sequence so members do not sit waiting."
)

// runCommandFor returns the wrapper command of the join and create results: executable,
// quoted for a shell by paths.ShellQuotedExecutable, followed by " run --". It returns ""
// when that function refuses executable. hookRunCommand in cmd/agentcy uses the same
// quoting, so the hooks and the results give the same string.
func runCommandFor(executable string) string {
	quoted, ok := paths.ShellQuotedExecutable(executable)
	if !ok {
		return ""
	}
	return quoted + " run --"
}

// compactStation returns the lead's copy of the status's station: budget, granted,
// queued, pressure, pressure_reasons, cpu.load_percent, memory.available_percent, and
// runs and queue without folders. It reports false when the status has no station or the
// station is idle: no run, no queue, and pressure ok.
func compactStation(statusValue wire.Value) (wire.Value, bool) {
	station, found := statusValue.Get("station")
	if !found || station.Kind != wire.Object || !stationActive(station) {
		return wire.Value{}, false
	}
	compact := wire.NewObject()
	for _, field := range []string{"budget", "granted", "queued", "pressure", "pressure_reasons"} {
		if value, present := station.Get(field); present {
			compact.Set(field, value)
		}
	}
	cpu, _ := station.Get("cpu")
	memory, _ := station.Get("memory")
	compact.Set("cpu", pickFields(cpu, "load_percent"))
	compact.Set("memory", pickFields(memory, "available_percent"))
	compact.Set("runs", compactEntries(station, "runs", "age_seconds"))
	compact.Set("queue", compactEntries(station, "queue", "waiting_seconds"))
	return compact, true
}

// stationActive reports a station with a run, a queue, or pressure.
func stationActive(station wire.Value) bool {
	runs, _ := station.Get("runs")
	queue, _ := station.Get("queue")
	return runs.Len() > 0 || queue.Len() > 0 || stationPressure(station) != stationPressureOK
}

// stationPressure returns the station's pressure level, ok when absent.
func stationPressure(station wire.Value) string {
	pressure, found := station.Get("pressure")
	if !found || pressure.StringOf() == "" {
		return stationPressureOK
	}
	return pressure.StringOf()
}

// pickFields returns an object with the named fields of source, in the given order.
func pickFields(source wire.Value, fields ...string) wire.Value {
	picked := wire.NewObject()
	for _, field := range fields {
		if value, present := source.Get(field); present {
			picked.Set(field, value)
		}
	}
	return picked
}

// compactEntries returns the station list key with label, cores and the seconds field of
// each entry.
func compactEntries(station wire.Value, key, secondsField string) wire.Value {
	list, _ := station.Get(key)
	entries := make([]wire.Value, 0, len(list.Items))
	for _, item := range list.Items {
		entries = append(entries, pickFields(item, "label", "cores", secondsField))
	}
	return wire.ListValue(entries)
}

// stationNote returns the station note for a lead's waiting read: once each time the
// pressure enters a higher level, and once each time the queue fills without pressure.
// The pressure note comes again after the pressure returns to ok, the queue note after
// the queue empties.
func stationNote(statusValue wire.Value, caller listener) string {
	station, found := statusValue.Get("station")
	if !found || station.Kind != wire.Object {
		return ""
	}
	pressure := stationPressure(station)
	queued, _ := intField(station, "queued")
	enteredPressure := caller.state.enteredBand(caller.digest+stationPressureKey, pressureBand(pressure))
	queueBand := int64(0)
	if queued > 0 {
		queueBand = stationBandQueued
	}
	enteredQueue := caller.state.enteredBand(caller.digest+stationQueueKey, queueBand)
	if enteredPressure {
		return pressureNote(station, queued)
	}
	if enteredQueue && pressure == stationPressureOK {
		return fmt.Sprintf(stationQueueNote, waitingRuns(queued, "heavy run waits", "heavy runs wait"))
	}
	return ""
}

// pressureBand returns the band of a pressure level: 0 for ok or an unknown level.
func pressureBand(pressure string) int64 {
	switch pressure {
	case stationPressureHigh:
		return stationBandHigh
	case stationPressureCritical:
		return stationBandCritical
	}
	return 0
}

// pressureNote names the resources under pressure with their numbers and the waiting
// runs.
func pressureNote(station wire.Value, queued int64) string {
	reasons, _ := station.Get("pressure_reasons")
	cpu, memory := false, false
	for _, reason := range reasons.Items {
		cpu = cpu || reason.StringOf() == stationReasonCPU
		memory = memory || reason.StringOf() == stationReasonMemory
	}
	cpuValue, _ := station.Get("cpu")
	memoryValue, _ := station.Get("memory")
	loadPercent, _ := intField(cpuValue, "load_percent")
	freePercent, _ := intField(memoryValue, "available_percent")
	waiting := ""
	if queued > 0 {
		waiting = " " + waitingRuns(queued, "run waits.", "runs wait.")
	}
	switch {
	case cpu && memory:
		return fmt.Sprintf(stationBothNote, loadPercent, freePercent, waiting)
	case cpu:
		return fmt.Sprintf(stationCPUNote, loadPercent, waiting)
	default:
		return fmt.Sprintf(stationMemoryNote, freePercent, waiting)
	}
}

// waitingRuns returns the count with the singular or the plural phrase.
func waitingRuns(count int64, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", count, plural)
}

// intField reads an integer member of an object.
func intField(object wire.Value, key string) (int64, bool) {
	value, _ := object.Get(key)
	return value.IntOf()
}
