package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/store"
	"github.com/witseko/agentcy/internal/wire"
)

// writeStoreAtVersion creates a workspace store file whose user_version is version, as a
// store written by another agentcy version has.
func writeStoreAtVersion(t *testing.T, dataDir, workspace string, version int) {
	t.Helper()
	storesDir := filepath.Join(dataDir, store.StoresDirectory)
	if err := os.MkdirAll(storesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	database, err := sql.Open("sqlite", filepath.Join(storesDir, workspace+".sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec("CREATE TABLE conversation (id TEXT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
		t.Fatal(err)
	}
}

func TestStoreAtAnotherVersionIsRefusedAndLoggedWithTheFix(t *testing.T) {
	dataDir := t.TempDir()
	workspace := strings.Repeat("cd", 32)
	writeStoreAtVersion(t, dataDir, workspace, store.SchemaVersion+1)
	var logged bytes.Buffer
	handler := NewHandler(newTestShared(t, dataDir, log.New(&logged, "", 0)), nil, nil)

	_, err := handler.Member(context.Background(), &wire.ListClosed{Workspace: workspace}, time.Unix(startUnix, 0))

	rejection, isRejection := err.(*core.Rejection)
	if !isRejection || rejection.Message != "Unsupported bridge database version" {
		t.Fatalf("error = %v, want the rejection %q", err, "Unsupported bridge database version")
	}
	line := logged.String()
	for _, want := range []string{"stores/" + workspace + ".sqlite3", "schema version " + strconv.Itoa(store.SchemaVersion), "upgrade agentcy"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q lacks %q", line, want)
		}
	}
}

func TestIdleCheckRefusesAStoreAtAnotherVersion(t *testing.T) {
	dataDir := t.TempDir()
	writeStoreAtVersion(t, dataDir, strings.Repeat("ef", 32), 18)
	var logged bytes.Buffer
	handler := NewHandler(newTestShared(t, dataDir, log.New(&logged, "", 0)), nil, nil)

	_, err := handler.HasActiveWork(context.Background(), time.Unix(startUnix, 0))

	if err == nil || err.Error() != "Unsupported bridge database version" {
		t.Fatalf("error = %v, want %q", err, "Unsupported bridge database version")
	}
	if !strings.Contains(logged.String(), "upgrade agentcy") {
		t.Errorf("log %q does not tell the user to upgrade agentcy", logged.String())
	}
}

// TestOldStoresInTheDataDirectoryAreIgnored checks that a store an older version left in
// the data directory itself, with an open conversation, is neither listed nor read.
func TestOldStoresInTheDataDirectoryAreIgnored(t *testing.T) {
	dataDir := t.TempDir()
	workspace := strings.Repeat("ab", 32)
	database, err := sql.Open("sqlite", filepath.Join(dataDir, workspace+".sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec("CREATE TABLE conversation (id TEXT PRIMARY KEY, open INTEGER); INSERT INTO conversation VALUES ('old', 1); PRAGMA user_version=17"); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(newTestShared(t, dataDir, log.New(io.Discard, "", 0)), nil, nil)

	active, err := handler.HasActiveWork(context.Background(), time.Unix(startUnix, 0))
	if err != nil || active {
		t.Errorf("HasActiveWork = %v, %v, want false without an error", active, err)
	}
	outcome, err := handler.Member(context.Background(), &wire.ListClosed{Workspace: workspace}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got := outcome.Result.Compact(); got != `{"conversations":[]}` {
		t.Errorf("result = %s, want no conversations", got)
	}
}
