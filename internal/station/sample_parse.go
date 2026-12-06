package station

import (
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
)

// errUnreadable is returned by a parser that cannot read its input.
var errUnreadable = errors.New("unreadable system value")

// linuxCriticalFullStallPercent is the "full" memory stall share over 10 s, from
// /proc/pressure/memory, at which Linux memory pressure counts as critical. "full" means
// every non-idle task waited for memory; 10 percent is heavy thrashing. It is an
// estimate, to tune on real machines.
const linuxCriticalFullStallPercent = 10

// parseLoadavg reads the 1 and 5 minute load from /proc/loadavg, for example
// "0.52 0.58 0.59 1/467 12345".
func parseLoadavg(text string) (load1, load5 float64, err error) {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return 0, 0, errUnreadable
	}
	load1, err1 := parseFinite(fields[0])
	load5, err5 := parseFinite(fields[1])
	if err1 != nil || err5 != nil {
		return 0, 0, errUnreadable
	}
	return load1, load5, nil
}

// parseFinite parses a non-negative finite decimal number.
func parseFinite(text string) (float64, error) {
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
		return 0, errUnreadable
	}
	return number, nil
}

// memInfo holds the /proc/meminfo values the sampler uses, in KiB.
type memInfo struct {
	TotalKB, AvailableKB, SwapTotalKB, SwapFreeKB uint64
}

// parseMeminfo reads /proc/meminfo lines such as "MemTotal:  16318284 kB". It fails
// when MemTotal or MemAvailable is missing (kernels before 3.14 lack MemAvailable).
func parseMeminfo(text string) (memInfo, error) {
	var info memInfo
	targets := map[string]*uint64{
		"MemTotal":     &info.TotalKB,
		"MemAvailable": &info.AvailableKB,
		"SwapTotal":    &info.SwapTotalKB,
		"SwapFree":     &info.SwapFreeKB,
	}
	found := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		target, wanted := targets[name]
		if !ok || !wanted {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		number, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		*target = number
		found[name] = true
	}
	if !found["MemTotal"] || !found["MemAvailable"] || info.TotalKB == 0 {
		return memInfo{}, errUnreadable
	}
	return info, nil
}

// parsePressureCritical reads /proc/pressure/memory and reports whether the "full"
// avg10 value reaches linuxCriticalFullStallPercent. Example line:
// "full avg10=12.50 avg60=3.00 avg300=1.00 total=123456".
func parsePressureCritical(text string) (bool, error) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "full" {
			continue
		}
		for _, field := range fields[1:] {
			value, ok := strings.CutPrefix(field, "avg10=")
			if !ok {
				continue
			}
			number, err := parseFinite(value)
			if err != nil {
				return false, errUnreadable
			}
			return number >= linuxCriticalFullStallPercent, nil
		}
	}
	return false, errUnreadable
}

// cpuTimes is the idle and total CPU time of one /proc/stat reading, in clock ticks.
type cpuTimes struct {
	idle, total uint64
}

// parseProcStat reads the aggregate "cpu" line of /proc/stat: user nice system idle
// iowait irq softirq steal guest guest_nice. Idle time is idle plus iowait. Guest time
// is already counted in user and nice, so it is left out of the total.
func parseProcStat(text string) (cpuTimes, error) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		var values [8]uint64
		for index := 0; index < len(values) && index+1 < len(fields); index++ {
			number, err := strconv.ParseUint(fields[index+1], 10, 64)
			if err != nil {
				return cpuTimes{}, errUnreadable
			}
			values[index] = number
		}
		var times cpuTimes
		for _, value := range values {
			times.total += value
		}
		times.idle = values[3] + values[4]
		return times, nil
	}
	return cpuTimes{}, errUnreadable
}

// cpuUsedPercent returns the CPU use between two /proc/stat readings, or -1 when no time
// passed between them.
func cpuUsedPercent(previous, current cpuTimes) int {
	if current.total <= previous.total || current.idle < previous.idle {
		return -1
	}
	elapsed := current.total - previous.total
	idle := current.idle - previous.idle
	if idle > elapsed {
		return 0
	}
	return int(math.Round(float64(elapsed-idle) * 100 / float64(elapsed)))
}

// darwinLoadavgSize is the size of macOS's struct loadavg on 64-bit systems: three
// uint32 fixed-point loads, 4 bytes of padding, and a 64-bit long fscale.
const darwinLoadavgSize = 24

// parseDarwinLoadavg reads the raw value of sysctl "vm.loadavg" (little-endian, as on
// arm64 and amd64).
func parseDarwinLoadavg(raw []byte) (load1, load5 float64, err error) {
	if len(raw) < darwinLoadavgSize {
		return 0, 0, errUnreadable
	}
	scale := binary.LittleEndian.Uint64(raw[16:24])
	if scale == 0 {
		return 0, 0, errUnreadable
	}
	load1 = float64(binary.LittleEndian.Uint32(raw[0:4])) / float64(scale)
	load5 = float64(binary.LittleEndian.Uint32(raw[4:8])) / float64(scale)
	return load1, load5, nil
}

// darwinSwapUsageMinimumSize covers the first three fields of macOS's struct xsw_usage:
// uint64 total, available and used bytes.
const darwinSwapUsageMinimumSize = 24

// parseDarwinSwapUsage reads the raw value of sysctl "vm.swapusage" and returns the
// total and used swap in bytes.
func parseDarwinSwapUsage(raw []byte) (totalBytes, usedBytes uint64, err error) {
	if len(raw) < darwinSwapUsageMinimumSize {
		return 0, 0, errUnreadable
	}
	totalBytes = binary.LittleEndian.Uint64(raw[0:8])
	usedBytes = binary.LittleEndian.Uint64(raw[16:24])
	return totalBytes, usedBytes, nil
}

// darwinPressureCritical is the kern.memorystatus_vm_pressure_level value of critical
// pressure. Level 2 ("warn") is normal under ordinary use and does not count.
const darwinPressureCritical = 4

// darwinAvailableMB converts kern.memorystatus_level, the percent of RAM available, to
// mebibytes of a total.
func darwinAvailableMB(totalMB int64, levelPercent uint32) int64 {
	if levelPercent > 100 {
		levelPercent = 100
	}
	return totalMB * int64(levelPercent) / 100
}
