// Package station shares the computer's cores among the heavy runs of all members. It
// holds an in-memory core budget with a FIFO queue, a RAM gate, and a CPU and RAM
// sampler. Nothing is stored: a grant lives only as long as its connection.
package station

import (
	"errors"
	"path/filepath"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// SettingsFilename is the name of the station settings file inside the data directory.
const SettingsFilename = "station.json"

// MaxSettingsBytes caps the size of station.json.
const MaxSettingsBytes = 65_536

// The two errors of a station.json that cannot be used. No input is echoed.
var (
	ErrSettingsUnsafe  = errors.New("Station configuration must be a private file")
	ErrSettingsInvalid = errors.New("Invalid station configuration")
)

// Settings is a validated station.json. Zero and -1 values mean "detect automatically",
// as described on each field.
type Settings struct {
	// TotalCores is the number of cores of the station; 0 uses the detected count.
	TotalCores int
	// ReserveCores is kept free for the human; -1 means max(2, cores/4).
	ReserveCores int
	// DefaultCores is the grant of a request without a core count; 0 means ceil(budget/2).
	DefaultCores int
	// MaxCoresPerRun clamps each request; 0 means the budget.
	MaxCoresPerRun int
	// MemoryMinAvailablePercent holds the queue head while less RAM is available; 0
	// disables the RAM gate.
	MemoryMinAvailablePercent int
	// MemoryGateMaxWaitSeconds is how long the RAM gate holds the head while no run holds
	// a grant.
	MemoryGateMaxWaitSeconds int
	// MemoryAlertPercent gives "high" pressure when less RAM is available; 0 disables it.
	MemoryAlertPercent int
	// LoadAlertPercent gives "high" pressure when the 1 minute load reaches this percent
	// of the cores; 0 disables CPU alerts.
	LoadAlertPercent int
	// Nice is the scheduling priority offset given to granted runs.
	Nice int
}

// DefaultSettings returns the settings used when station.json does not exist.
func DefaultSettings() *Settings {
	return &Settings{
		TotalCores:                0,
		ReserveCores:              -1,
		DefaultCores:              0,
		MaxCoresPerRun:            0,
		MemoryMinAvailablePercent: 10,
		MemoryGateMaxWaitSeconds:  300,
		MemoryAlertPercent:        15,
		LoadAlertPercent:          125,
		Nice:                      10,
	}
}

// settingField is one key of station.json with its inclusive bounds and its target.
type settingField struct {
	key              string
	minimum, maximum int64
	target           *int
}

// fields lists every key of station.json, bound to the fields of settings.
func (settings *Settings) fields() []settingField {
	return []settingField{
		{"total_cores", 0, 1024, &settings.TotalCores},
		{"reserve_cores", -1, 1023, &settings.ReserveCores},
		{"default_cores", 0, 1024, &settings.DefaultCores},
		{"max_cores_per_run", 0, 1024, &settings.MaxCoresPerRun},
		{"memory_min_available_percent", 0, 90, &settings.MemoryMinAvailablePercent},
		{"memory_gate_max_wait_seconds", 0, 86400, &settings.MemoryGateMaxWaitSeconds},
		{"memory_alert_percent", 0, 95, &settings.MemoryAlertPercent},
		{"load_alert_percent", 0, 1000, &settings.LoadAlertPercent},
		{"nice", 0, 19, &settings.Nice},
	}
}

// ParseSettings validates the content of station.json: an object with only known keys,
// each a strict JSON integer in its bounds. Missing keys keep their defaults. Every
// problem returns ErrSettingsInvalid.
func ParseSettings(data []byte) (*Settings, error) {
	document, err := wire.Parse(data)
	if err != nil {
		return nil, ErrSettingsInvalid
	}
	settings := DefaultSettings()
	fields := settings.fields()
	known := make([]string, 0, len(fields))
	for _, field := range fields {
		known = append(known, field.key)
	}
	if !document.OnlyKnownFields(known...) {
		return nil, ErrSettingsInvalid
	}
	for _, field := range fields {
		value, found := document.Get(field.key)
		if !found {
			continue
		}
		number, ok := value.IntOf()
		if !ok || number < field.minimum || number > field.maximum {
			return nil, ErrSettingsInvalid
		}
		*field.target = int(number)
	}
	return settings, nil
}

// SettingsFile loads station.json and keeps the parsed result while the file stays the
// same. The file's safety checks run on every Load. It is safe for concurrent use.
type SettingsFile struct {
	file *paths.PrivateConfigFile[*Settings]
}

// NewSettingsFile returns the loader of station.json inside dataDir, the directory that
// paths.DataDir returns.
func NewSettingsFile(dataDir string) *SettingsFile {
	return &SettingsFile{
		file: paths.NewPrivateConfigFile(
			filepath.Join(dataDir, SettingsFilename),
			MaxSettingsBytes,
			ErrSettingsUnsafe,
			ErrSettingsInvalid,
			ParseSettings,
		),
	}
}

// Load returns the settings, or nil and no error when station.json does not exist. On an
// error the caller logs it once and uses the defaults (nil).
func (file *SettingsFile) Load() (*Settings, error) {
	return file.file.Load()
}
