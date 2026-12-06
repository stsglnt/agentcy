package station

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// The limits of one process listing.
const (
	processListTimeout   = 2 * time.Second
	maxProcessListBytes  = 4 * 1024 * 1024
	maxCommandNameLength = 64
)

// errNoPS is returned when ps is not on PATH.
var errNoPS = errors.New("ps not found")

// Process is one row of the station's process list.
type Process struct {
	PID        int     `json:"pid"`
	CPUPercent float64 `json:"cpu_percent"`
	MemoryMB   int64   `json:"memory_mb"`
	// Command is the program's base name only, never its arguments, which can hold
	// secrets.
	Command string `json:"command"`
}

// TopProcesses returns the limit busiest processes, ordered by CPU percent, then memory.
// It runs `ps -A -o pid=,pcpu=,rss=,comm=` with a 2 s timeout.
func TopProcesses(ctx context.Context, limit int) ([]Process, error) {
	if limit <= 0 {
		return []Process{}, nil
	}
	pathValue, pathSet := os.LookupEnv("PATH")
	program := paths.FindOnPath("ps", pathValue, pathSet)
	if program == "" {
		return nil, errNoPS
	}
	ctx, cancel := context.WithTimeout(ctx, processListTimeout)
	defer cancel()
	output := &cappedBuffer{limit: maxProcessListBytes}
	command := exec.CommandContext(ctx, program, "-A", "-o", "pid=,pcpu=,rss=,comm=")
	// LC_ALL=C keeps the decimal point of pcpu a dot.
	command.Env = []string{"LC_ALL=C"}
	command.Stdout = output
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	processes := parseProcesses(string(output.data))
	return processes[:min(limit, len(processes))], nil
}

// cappedBuffer keeps at most limit bytes and drops the rest without failing the writer,
// so ps is not stopped by a broken pipe.
type cappedBuffer struct {
	data  []byte
	limit int
}

// Write appends what still fits under the limit.
func (buffer *cappedBuffer) Write(chunk []byte) (int, error) {
	room := buffer.limit - len(buffer.data)
	if room > 0 {
		buffer.data = append(buffer.data, chunk[:min(room, len(chunk))]...)
	}
	return len(chunk), nil
}

// parseProcesses reads `ps -A -o pid=,pcpu=,rss=,comm=` output (RSS in KiB) and returns
// the rows ordered by CPU percent, then memory, then PID. Unreadable lines are skipped.
// The command name is the rest of the line, so it may hold spaces.
func parseProcesses(output string) []Process {
	processes := []Process{}
	for _, line := range strings.Split(output, "\n") {
		process, ok := parseProcessLine(line)
		if ok {
			processes = append(processes, process)
		}
	}
	sort.Slice(processes, func(left, right int) bool {
		a, b := processes[left], processes[right]
		if a.CPUPercent != b.CPUPercent {
			return a.CPUPercent > b.CPUPercent
		}
		if a.MemoryMB != b.MemoryMB {
			return a.MemoryMB > b.MemoryMB
		}
		return a.PID < b.PID
	})
	return processes
}

// parseProcessLine reads one ps line: pid, pcpu, rss in KiB, then the command name.
func parseProcessLine(line string) (Process, bool) {
	pidText, rest := nextField(line)
	cpuText, rest := nextField(rest)
	rssText, rest := nextField(rest)
	pid, pidErr := strconv.Atoi(pidText)
	cpu, cpuErr := parseFinite(cpuText)
	rss, rssErr := strconv.ParseInt(rssText, 10, 64)
	if pidErr != nil || cpuErr != nil || rssErr != nil || pid <= 0 || rss < 0 {
		return Process{}, false
	}
	return Process{
		PID:        pid,
		CPUPercent: math.Round(cpu*10) / 10,
		MemoryMB:   rss / 1024,
		Command:    commandName(rest),
	}, true
}

// nextField splits off the first space-separated field of text.
func nextField(text string) (field, rest string) {
	text = strings.TrimLeft(text, " \t")
	end := strings.IndexAny(text, " \t")
	if end < 0 {
		return text, ""
	}
	return text[:end], text[end:]
}

// commandName cleans a ps comm value: an absolute path (macOS) becomes its base name, a
// bare name (Linux, where it may hold a slash such as "kworker/0:1") stays as it is.
// Control characters are removed and the result is at most maxCommandNameLength
// characters.
func commandName(comm string) string {
	comm = strings.TrimSpace(comm)
	if strings.HasPrefix(comm, "/") {
		comm = path.Base(comm)
	}
	var builder strings.Builder
	length := 0
	for _, character := range comm {
		if unicode.IsControl(character) || character == unicode.ReplacementChar {
			continue
		}
		if length == maxCommandNameLength {
			break
		}
		builder.WriteRune(character)
		length++
	}
	return strings.TrimSpace(builder.String())
}

// ProcessesValue encodes rows as an ordered wire array of
// {"pid","cpu_percent","memory_mb","command"}.
func ProcessesValue(processes []Process) wire.Value {
	items := make([]wire.Value, 0, len(processes))
	for _, process := range processes {
		item := wire.NewObject()
		item.Set("pid", wire.IntValue(int64(process.PID)))
		item.Set("cpu_percent", decimalValue(process.CPUPercent))
		item.Set("memory_mb", wire.IntValue(process.MemoryMB))
		item.Set("command", wire.TextValue(process.Command))
		items = append(items, item)
	}
	return wire.ListValue(items)
}
