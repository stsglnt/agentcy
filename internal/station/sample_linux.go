package station

import (
	"io"
	"os"
)

// maxProcFileBytes caps how much of one /proc file is read.
const maxProcFileBytes = 64 * 1024

// read takes one reading from /proc. A value that cannot be read stays zero. CPU use is
// the delta to the previous reading, so the first reading has none.
func (sampler *systemSampler) read() Sample {
	sample := Sample{CPUUsedPercent: -1}
	if text, err := readProcFile("/proc/loadavg"); err == nil {
		if load1, load5, err := parseLoadavg(text); err == nil {
			sample.Load1, sample.Load5 = load1, load5
		}
	}
	if text, err := readProcFile("/proc/stat"); err == nil {
		if times, err := parseProcStat(text); err == nil {
			if sampler.hasPreviousCPU {
				sample.CPUUsedPercent = cpuUsedPercent(sampler.previousCPU, times)
			}
			sampler.previousCPU, sampler.hasPreviousCPU = times, true
		}
	}
	if text, err := readProcFile("/proc/meminfo"); err == nil {
		if info, err := parseMeminfo(text); err == nil {
			sample.TotalMB = int64(info.TotalKB / 1024)
			sample.AvailableMB = int64(info.AvailableKB / 1024)
			sample.SwapTotalMB = int64(info.SwapTotalKB / 1024)
			if info.SwapTotalKB >= info.SwapFreeKB {
				sample.SwapUsedMB = int64((info.SwapTotalKB - info.SwapFreeKB) / 1024)
			}
		}
	}
	if text, err := readProcFile("/proc/pressure/memory"); err == nil {
		if critical, err := parsePressureCritical(text); err == nil {
			sample.MemoryCritical = critical
		}
	}
	return sample
}

// readProcFile reads at most maxProcFileBytes of a /proc file.
func readProcFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProcFileBytes))
	if err != nil {
		return "", err
	}
	return string(data), nil
}
