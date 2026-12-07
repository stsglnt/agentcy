package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/wire"
)

// The sweep deletes an expired shared file and logs its count, never its name.
func TestSweepFilesOnceLogsCountsOnly(t *testing.T) {
	dataDir := t.TempDir()
	fileStore, err := files.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	stagingKey := strings.Repeat("ab", 32)
	if err := fileStore.Append(stagingKey, 0, []byte("old note\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	blob, _, err := fileStore.Adopt(stagingKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, files.Directory, blob)
	created := time.Now().Add(-wire.MaxFileAge - time.Minute)
	if err := os.Chtimes(path, created, created); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	sweepFilesOnce(fileStore, log.New(&logged, "", 0), time.Now())

	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("expired file still exists: %v", err)
	}
	if got := logged.String(); got != "Deleted 1 expired shared files and 0 stale uploads\n" {
		t.Errorf("log = %q", got)
	}
}
