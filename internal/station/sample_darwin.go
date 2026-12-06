package station

import "golang.org/x/sys/unix"

// read takes one reading from macOS sysctl values. A value that cannot be read stays
// zero. CPU use percent is not available without cgo.
func (sampler *systemSampler) read() Sample {
	sample := Sample{CPUUsedPercent: -1}
	if raw, err := unix.SysctlRaw("vm.loadavg"); err == nil {
		if load1, load5, err := parseDarwinLoadavg(raw); err == nil {
			sample.Load1, sample.Load5 = load1, load5
		}
	}
	if total, err := unix.SysctlUint64("hw.memsize"); err == nil {
		if level, err := unix.SysctlUint32("kern.memorystatus_level"); err == nil {
			sample.TotalMB = bytesToMB(total)
			sample.AvailableMB = darwinAvailableMB(sample.TotalMB, level)
		}
	}
	if level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level"); err == nil {
		sample.MemoryCritical = level >= darwinPressureCritical
	}
	if raw, err := unix.SysctlRaw("vm.swapusage"); err == nil {
		if total, used, err := parseDarwinSwapUsage(raw); err == nil {
			sample.SwapTotalMB, sample.SwapUsedMB = bytesToMB(total), bytesToMB(used)
		}
	}
	return sample
}
