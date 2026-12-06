package station

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSettingsKeepsDefaultsForMissingKeys(t *testing.T) {
	settings, err := ParseSettings([]byte(`{"total_cores": 8, "nice": 0}`))
	if err != nil {
		t.Fatal(err)
	}
	want := DefaultSettings()
	want.TotalCores = 8
	want.Nice = 0
	if *settings != *want {
		t.Errorf("settings %+v; want %+v", *settings, *want)
	}
}

func TestParseSettingsAcceptsEveryBound(t *testing.T) {
	documents := []string{
		`{}`,
		`{"total_cores":0,"reserve_cores":-1,"default_cores":0,"max_cores_per_run":0,"memory_min_available_percent":0,"memory_gate_max_wait_seconds":0,"memory_alert_percent":0,"load_alert_percent":0,"nice":0}`,
		`{"total_cores":1024,"reserve_cores":1023,"default_cores":1024,"max_cores_per_run":1024,"memory_min_available_percent":90,"memory_gate_max_wait_seconds":86400,"memory_alert_percent":95,"load_alert_percent":1000,"nice":19}`,
	}
	for _, document := range documents {
		if _, err := ParseSettings([]byte(document)); err != nil {
			t.Errorf("ParseSettings(%s) = %v", document, err)
		}
	}
}

func TestParseSettingsRejectsInvalidDocuments(t *testing.T) {
	documents := []string{
		`{"total_cores":1025}`,
		`{"total_cores":-1}`,
		`{"reserve_cores":-2}`,
		`{"reserve_cores":1024}`,
		`{"default_cores":1025}`,
		`{"max_cores_per_run":-1}`,
		`{"memory_min_available_percent":91}`,
		`{"memory_gate_max_wait_seconds":86401}`,
		`{"memory_alert_percent":96}`,
		`{"load_alert_percent":1001}`,
		`{"nice":20}`,
		`{"nice":5.0}`,
		`{"nice":"5"}`,
		`{"nice":true}`,
		`{"nice":null}`,
		`{"unknown":1}`,
		`[]`,
		`not json`,
	}
	for _, document := range documents {
		if _, err := ParseSettings([]byte(document)); !errors.Is(err, ErrSettingsInvalid) {
			t.Errorf("ParseSettings(%s) = %v; want ErrSettingsInvalid", document, err)
		}
	}
}

// newDataDir returns a fresh private data directory.
func newDataDir(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestSettingsFileLoadsAPrivateFile(t *testing.T) {
	directory := newDataDir(t)
	file := NewSettingsFile(directory)
	if settings, err := file.Load(); settings != nil || err != nil {
		t.Fatalf("missing file Load = %v, %v; want nil, nil", settings, err)
	}
	path := filepath.Join(directory, SettingsFilename)
	if err := os.WriteFile(path, []byte(`{"total_cores":4}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := file.Load()
	if err != nil || settings == nil || settings.TotalCores != 4 {
		t.Fatalf("Load = %+v, %v; want total_cores 4", settings, err)
	}
}

func TestSettingsFileRejectsAFileOthersCanRead(t *testing.T) {
	directory := newDataDir(t)
	path := filepath.Join(directory, SettingsFilename)
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSettingsFile(directory).Load(); !errors.Is(err, ErrSettingsUnsafe) {
		t.Fatalf("Load = %v; want ErrSettingsUnsafe", err)
	}
}
