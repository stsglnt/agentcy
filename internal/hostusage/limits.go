package hostusage

import (
	"io"
	"math"
	"os"

	"github.com/witseko/agentcy/internal/wire"
)

// Window minutes that Codex gives its two subscription rate-limit windows.
const (
	fiveHourWindowMinutes = 5 * 60
	weeklyWindowMinutes   = 7 * 24 * 60
)

// maxLimitsFileBytes caps the read of a rate-limit file that a status line wrote.
const maxLimitsFileBytes = 64 * 1024

// Window is how much of one subscription rate-limit window the host account has used.
// Known is false when the host recorded nothing for the window.
type Window struct {
	Known       bool
	UsedPercent int64
	// ResetsAt is the reset time in Unix seconds, 0 when the host gave none.
	ResetsAt int64
}

// Limits are the host account's 5-hour and weekly rate-limit windows.
type Limits struct {
	FiveHour Window
	Weekly   Window
}

// Reading is one read of a host session: its token counts and the account's windows.
type Reading struct {
	Counters Counters
	Limits   Limits
	// Model is the model of the latest own response, "" when the host did not record a
	// name that report_usage accepts.
	Model string
}

// newWindow returns a known window with the percent rounded and both values clamped to
// the range that report_usage accepts.
func newWindow(usedPercent float64, resetsAt int64) Window {
	if math.IsNaN(usedPercent) {
		usedPercent = 0
	}
	bounded := max(float64(wire.PercentRange.Minimum), min(usedPercent, float64(wire.PercentRange.Maximum)))
	percent := int64(math.Round(bounded))
	resetsAt = max(wire.UnixTimeRange.Minimum, min(resetsAt, wire.UnixTimeRange.Maximum))
	return Window{Known: true, UsedPercent: percent, ResetsAt: resetsAt}
}

// readSmallFile returns the content of the regular file at path, or nil when there is
// none, it is not a regular file, it cannot be read, or it is larger than
// maxLimitsFileBytes. The type is checked before the open, so a named pipe cannot block.
func readSmallFile(path string) []byte {
	return readRegularFile(path, maxLimitsFileBytes)
}

// readRegularFile returns the content of the regular file at path, or nil when there is
// none, it is not a regular file, it cannot be read, or it is larger than maxBytes.
func readRegularFile(path string, maxBytes int64) []byte {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(content)) > maxBytes {
		return nil
	}
	return content
}
