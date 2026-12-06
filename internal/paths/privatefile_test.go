package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWritePrivateFileCreatesMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "teams.json")
	if err := WritePrivateFile(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWritePrivateFileReplacesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "teams.json")
	if err := os.WriteFile(path, []byte("old content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateFile(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("content = %q, want %q", data, "new")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWritePrivateFileLeavesNoTemporaryFile(t *testing.T) {
	directory := t.TempDir()
	if err := WritePrivateFile(filepath.Join(directory, "teams.json"), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "teams.json" {
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("directory holds %v, want only teams.json", names)
	}
}

func TestWritePrivateFileFailsInMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "teams.json")
	if err := WritePrivateFile(path, []byte("{}")); err == nil {
		t.Fatal("want an error for a missing directory")
	}
}
