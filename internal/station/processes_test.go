package station

import (
	"context"
	"strings"
	"testing"
)

// macOSPSOutput is recorded `ps -A -o pid=,pcpu=,rss=,comm=` output from macOS, where
// comm is the executable path and may hold spaces.
const macOSPSOutput = `    1   0.3  43216 /sbin/launchd
  551   0.0    224 /System/Library/CoreServices/Setup Assistant.app/Contents/Resources/mbuseragent
  676  12.5   8160 /System/Applications/Siri AI.app/Contents/MacOS/Siri AI
  812  12.5 204800 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome
  900   0.0   1024 (bash)
`

// linuxPSOutput is recorded `ps -A -o pid=,pcpu=,rss=,comm=` output from Linux, where
// comm is the bare name and may hold a slash or a space.
const linuxPSOutput = `      1  0.0 12345 systemd
     14  0.0     0 kworker/0:1H-events_highpri
   2203 98.7 2097152 python3
   2210  3.1 51200 Web Content
garbage line
`

func TestParseProcessesFromMacOS(t *testing.T) {
	got := parseProcesses(macOSPSOutput)
	want := []Process{
		{PID: 812, CPUPercent: 12.5, MemoryMB: 200, Command: "Google Chrome"},
		{PID: 676, CPUPercent: 12.5, MemoryMB: 7, Command: "Siri AI"},
		{PID: 1, CPUPercent: 0.3, MemoryMB: 42, Command: "launchd"},
		{PID: 900, CPUPercent: 0, MemoryMB: 1, Command: "(bash)"},
		{PID: 551, CPUPercent: 0, MemoryMB: 0, Command: "mbuseragent"},
	}
	requireProcesses(t, got, want)
}

func TestParseProcessesFromLinux(t *testing.T) {
	got := parseProcesses(linuxPSOutput)
	want := []Process{
		{PID: 2203, CPUPercent: 98.7, MemoryMB: 2048, Command: "python3"},
		{PID: 2210, CPUPercent: 3.1, MemoryMB: 50, Command: "Web Content"},
		{PID: 1, CPUPercent: 0, MemoryMB: 12, Command: "systemd"},
		{PID: 14, CPUPercent: 0, MemoryMB: 0, Command: "kworker/0:1H-events_highpri"},
	}
	requireProcesses(t, got, want)
}

// requireProcesses fails unless got equals want, row by row.
func requireProcesses(t *testing.T, got, want []Process) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows %+v; want %d", len(got), got, len(want))
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("row %d = %+v; want %+v", index, got[index], want[index])
		}
	}
}

func TestCommandNameRemovesControlCharactersAndIsCapped(t *testing.T) {
	if got := commandName("evil\x1b[31mname\x07"); got != "evil[31mname" {
		t.Errorf("commandName = %q", got)
	}
	long := strings.Repeat("é", 100)
	if got := commandName("/usr/bin/" + long); got != strings.Repeat("é", maxCommandNameLength) {
		t.Errorf("commandName kept %d characters", len([]rune(got)))
	}
}

func TestProcessesValueFieldOrder(t *testing.T) {
	got := ProcessesValue([]Process{{PID: 42, CPUPercent: 98.7, MemoryMB: 2048, Command: "python3"}}).Compact()
	want := `[{"pid":42,"cpu_percent":98.7,"memory_mb":2048,"command":"python3"}]`
	if got != want {
		t.Errorf("ProcessesValue = %s; want %s", got, want)
	}
	if empty := ProcessesValue(nil).Compact(); empty != "[]" {
		t.Errorf("empty ProcessesValue = %s", empty)
	}
}

func TestTopProcessesListsThisComputer(t *testing.T) {
	processes, err := TopProcesses(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(processes) == 0 || len(processes) > 5 {
		t.Fatalf("got %d processes; want 1 to 5", len(processes))
	}
	for index := 1; index < len(processes); index++ {
		if processes[index].CPUPercent > processes[index-1].CPUPercent {
			t.Errorf("rows not ordered by CPU: %+v", processes)
		}
	}
}

func TestCappedBufferDropsOutputPastTheLimit(t *testing.T) {
	buffer := &cappedBuffer{limit: 4}
	written, err := buffer.Write([]byte("abcdef"))
	if err != nil || written != 6 || string(buffer.data) != "abcd" {
		t.Errorf("Write = %d, %v, data %q", written, err, buffer.data)
	}
}
