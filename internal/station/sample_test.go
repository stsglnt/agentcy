package station

import (
	"encoding/binary"
	"testing"
	"time"
)

func TestParseLoadavg(t *testing.T) {
	load1, load5, err := parseLoadavg("0.52 1.58 0.59 1/467 12345\n")
	if err != nil || load1 != 0.52 || load5 != 1.58 {
		t.Errorf("parseLoadavg = %v %v %v", load1, load5, err)
	}
	for _, text := range []string{"", "0.52", "x 1.0 1.0", "NaN 1 1", "-1 1 1"} {
		if _, _, err := parseLoadavg(text); err == nil {
			t.Errorf("parseLoadavg(%q) accepted", text)
		}
	}
}

// meminfoText is a recorded /proc/meminfo excerpt.
const meminfoText = `MemTotal:       16318284 kB
MemFree:          843204 kB
MemAvailable:    9876544 kB
Buffers:          512000 kB
SwapCached:            0 kB
SwapTotal:       2097148 kB
SwapFree:        1048574 kB
`

func TestParseMeminfo(t *testing.T) {
	info, err := parseMeminfo(meminfoText)
	want := memInfo{TotalKB: 16318284, AvailableKB: 9876544, SwapTotalKB: 2097148, SwapFreeKB: 1048574}
	if err != nil || info != want {
		t.Errorf("parseMeminfo = %+v, %v; want %+v", info, err, want)
	}
}

func TestParseMeminfoRequiresMemAvailable(t *testing.T) {
	if _, err := parseMeminfo("MemTotal: 1000 kB\nMemFree: 10 kB\n"); err == nil {
		t.Error("meminfo without MemAvailable accepted")
	}
}

func TestParsePressureCritical(t *testing.T) {
	cases := []struct {
		text     string
		critical bool
	}{
		{"some avg10=40.00 avg60=1.00 avg300=0.50 total=1\nfull avg10=9.99 avg60=1.00 avg300=0.00 total=1\n", false},
		{"some avg10=40.00 avg60=1.00 avg300=0.50 total=1\nfull avg10=10.00 avg60=1.00 avg300=0.00 total=1\n", true},
	}
	for _, testCase := range cases {
		critical, err := parsePressureCritical(testCase.text)
		if err != nil || critical != testCase.critical {
			t.Errorf("parsePressureCritical = %v, %v; want %v", critical, err, testCase.critical)
		}
	}
	if _, err := parsePressureCritical("some avg10=1.00 avg60=0 avg300=0 total=0\n"); err == nil {
		t.Error("pressure without a full line accepted")
	}
}

func TestProcStatDeltaGivesCPUUse(t *testing.T) {
	before, err := parseProcStat("cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 2 3 4 5 6 7 8 9 10\n")
	if err != nil {
		t.Fatal(err)
	}
	after, err := parseProcStat("cpu  250 0 150 900 100 0 0 0 80 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if before != (cpuTimes{idle: 800, total: 1000}) {
		t.Errorf("before %+v; guest time must not count", before)
	}
	// 400 ticks passed, 200 of them idle.
	if used := cpuUsedPercent(before, after); used != 50 {
		t.Errorf("cpuUsedPercent = %d; want 50", used)
	}
	if used := cpuUsedPercent(after, after); used != -1 {
		t.Errorf("cpuUsedPercent without elapsed time = %d; want -1", used)
	}
	if _, err := parseProcStat("intr 1 2 3\n"); err == nil {
		t.Error("/proc/stat without a cpu line accepted")
	}
}

func TestParseDarwinLoadavg(t *testing.T) {
	raw := make([]byte, darwinLoadavgSize)
	binary.LittleEndian.PutUint32(raw[0:4], 5530)
	binary.LittleEndian.PutUint32(raw[4:8], 2048)
	binary.LittleEndian.PutUint32(raw[8:12], 1024)
	binary.LittleEndian.PutUint64(raw[16:24], 2048)
	load1, load5, err := parseDarwinLoadavg(raw)
	if err != nil || load1 != 2.7001953125 || load5 != 1 {
		t.Errorf("parseDarwinLoadavg = %v %v %v", load1, load5, err)
	}
	if _, _, err := parseDarwinLoadavg(raw[:16]); err == nil {
		t.Error("short loadavg accepted")
	}
	if _, _, err := parseDarwinLoadavg(make([]byte, darwinLoadavgSize)); err == nil {
		t.Error("loadavg with zero scale accepted")
	}
}

func TestParseDarwinSwapUsage(t *testing.T) {
	raw := make([]byte, 32)
	binary.LittleEndian.PutUint64(raw[0:8], 7168*1024*1024)
	binary.LittleEndian.PutUint64(raw[8:16], 1482*1024*1024)
	binary.LittleEndian.PutUint64(raw[16:24], 5686*1024*1024)
	binary.LittleEndian.PutUint32(raw[24:28], 16384)
	binary.LittleEndian.PutUint32(raw[28:32], 1)
	total, used, err := parseDarwinSwapUsage(raw)
	if err != nil || bytesToMB(total) != 7168 || bytesToMB(used) != 5686 {
		t.Errorf("parseDarwinSwapUsage = %v %v %v", total, used, err)
	}
	if _, _, err := parseDarwinSwapUsage(raw[:20]); err == nil {
		t.Error("short swapusage accepted")
	}
}

func TestDarwinAvailableMB(t *testing.T) {
	if got := darwinAvailableMB(16384, 40); got != 6553 {
		t.Errorf("darwinAvailableMB = %d; want 6553", got)
	}
	if got := darwinAvailableMB(16384, 250); got != 16384 {
		t.Errorf("darwinAvailableMB over 100 percent = %d; want 16384", got)
	}
}

func TestSystemSamplerReadsThisComputerAndCaches(t *testing.T) {
	sampler := NewSystemSampler()
	first := sampler.Sample(startTime)
	if first.TotalMB <= 0 || first.AvailableMB < 0 || first.AvailableMB > first.TotalMB {
		t.Errorf("sample %+v; want a plausible memory reading", first)
	}
	if again := sampler.Sample(startTime.Add(time.Second)); again != first {
		t.Errorf("sample within 2 s changed: %+v then %+v", first, again)
	}
}
