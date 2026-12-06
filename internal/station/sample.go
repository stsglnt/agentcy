package station

import (
	"sync"
	"time"
)

// sampleCacheDuration is how long one reading of the system is reused.
const sampleCacheDuration = 2 * time.Second

// Sample is one reading of the station's CPU and RAM. Zero fields mean "not available".
type Sample struct {
	// Load1 and Load5 are the 1 and 5 minute load averages.
	Load1, Load5 float64
	// CPUUsedPercent is the CPU use since the previous reading, or -1 when not available
	// (always on macOS, and on the first Linux reading).
	CPUUsedPercent int
	TotalMB        int64
	AvailableMB    int64
	SwapUsedMB     int64
	SwapTotalMB    int64
	// MemoryCritical is the operating system's own critical memory pressure signal.
	MemoryCritical bool
}

// Sampler reads the station's CPU and RAM.
type Sampler interface {
	Sample(now time.Time) Sample
}

// systemSampler reads the operating system on demand and caches the reading for
// sampleCacheDuration. The per-OS read method is in sample_darwin.go and sample_linux.go.
type systemSampler struct {
	mutex   sync.Mutex
	takenAt time.Time
	last    Sample
	// previousCPU and hasPreviousCPU hold the last /proc/stat reading on Linux.
	previousCPU    cpuTimes
	hasPreviousCPU bool
}

// NewSystemSampler returns the sampler of this computer, with a 2 s cache.
func NewSystemSampler() Sampler {
	return &systemSampler{}
}

// Sample returns the cached reading while it is younger than sampleCacheDuration, else a
// new one.
func (sampler *systemSampler) Sample(now time.Time) Sample {
	sampler.mutex.Lock()
	defer sampler.mutex.Unlock()
	age := now.Sub(sampler.takenAt)
	if !sampler.takenAt.IsZero() && age >= 0 && age < sampleCacheDuration {
		return sampler.last
	}
	sampler.last = sampler.read()
	sampler.takenAt = now
	return sampler.last
}

// bytesToMB converts a byte count to whole mebibytes.
func bytesToMB(bytes uint64) int64 {
	return int64(bytes / (1024 * 1024))
}
