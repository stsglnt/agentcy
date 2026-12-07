package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
)

// testKey is a valid workspace key for tests.
var testKey = strings.Repeat("ab", 32)

// newDataDir returns a fresh private data directory.
func newDataDir(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

// newRegistry returns a registry for dataDir and closes its stores when the test ends.
func newRegistry(t *testing.T, dataDir string) *Registry {
	t.Helper()
	registry := NewRegistry(dataDir)
	t.Cleanup(func() {
		if err := registry.Close(); err != nil {
			t.Error(err)
		}
	})
	return registry
}

// openRaw opens path outside the store cache with the same PRAGMAs, for setting up and
// inspecting databases.
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", connectionString(path, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

// masterRows returns every sqlite_master row as type, name, tbl_name and sql, in rowid
// order, in the shape that encoding/json gives the checked-in fixture.
func masterRows(t *testing.T, database *sql.DB) [][]any {
	t.Helper()
	rows, err := database.Query("SELECT type, name, tbl_name, sql FROM sqlite_master ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result [][]any
	for rows.Next() {
		var kind, name, table string
		var text sql.NullString
		if err := rows.Scan(&kind, &name, &table, &text); err != nil {
			t.Fatal(err)
		}
		var statement any
		if text.Valid {
			statement = text.String
		}
		result = append(result, []any{kind, name, table, statement})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

// version19Fixture is the sqlite_master dump of a new version 19 workspace store.
const version19Fixture = "workspace_v19_master.jsonl"

// currentFixture is the sqlite_master dump of a new version 28 workspace store: the
// version 19 schema followed by the workspace migrations.
const currentFixture = "workspace_v28_master.jsonl"

// fixtureRows reads a checked-in sqlite_master dump: the ledger one the Python core wrote
// at commit 17eb9ce, or one of the Go workspace schemas.
func fixtureRows(t *testing.T, name string) [][]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		var row []any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	return result
}

// storePathIn returns the file of the testKey store in a data directory.
func storePathIn(directory string) string {
	return filepath.Join(directory, "stores", testKey+".sqlite3")
}

// newStoresDir returns a data directory with an existing private stores directory.
func newStoresDir(t *testing.T) string {
	t.Helper()
	directory := newDataDir(t)
	if err := os.Mkdir(filepath.Join(directory, "stores"), 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

// userVersion reads PRAGMA user_version.
func userVersion(t *testing.T, database *sql.DB) int {
	t.Helper()
	var version int
	if err := database.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

// compareRows reports the first differing row of two sqlite_master dumps.
func compareRows(t *testing.T, got, want [][]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%d sqlite_master rows, want %d", len(got), len(want))
	}
	for index := range min(len(got), len(want)) {
		if !reflect.DeepEqual(got[index], want[index]) {
			t.Errorf("row %d:\n got %q\nwant %q", index, got[index], want[index])
		}
	}
}

// TestNewStoreMatchesCurrentSchema compares a new store with the checked-in version 28
// dump and checks that it lives in a private stores directory.
func TestNewStoreMatchesCurrentSchema(t *testing.T) {
	directory := newDataDir(t)
	store, err := newRegistry(t, directory).Open(context.Background(), testKey)
	if err != nil {
		t.Fatal(err)
	}
	if store.Path() != storePathIn(directory) {
		t.Errorf("Path = %s", store.Path())
	}
	info, err := os.Lstat(filepath.Dir(store.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("stores directory mode = %v, want a directory with mode 700", info.Mode())
	}
	database := openRaw(t, store.Path())
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if version := userVersion(t, database); version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
}

// TestNewStoreHasANullableDirectory checks the conversation.directory column.
func TestNewStoreHasANullableDirectory(t *testing.T) {
	ctx := context.Background()
	store, err := newRegistry(t, newDataDir(t)).Open(ctx, testKey)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO conversation (id, brief, open, directory) VALUES ('r1', 'b', 1, '/work/repo'), ('r2', 'b', 1, NULL)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var directories []sql.NullString
	err = store.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT directory FROM conversation ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var directory sql.NullString
			if err := rows.Scan(&directory); err != nil {
				return err
			}
			directories = append(directories, directory)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []sql.NullString{{String: "/work/repo", Valid: true}, {}}
	if !reflect.DeepEqual(directories, want) {
		t.Errorf("directories = %v, want %v", directories, want)
	}
}

// TestUnsafeStoresDirectoryIsRefused applies the data directory checks to the stores
// directory: group or other bits and a symbolic link are refused.
func TestUnsafeStoresDirectoryIsRefused(t *testing.T) {
	open := newDataDir(t)
	if err := os.Mkdir(filepath.Join(open, "stores"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(open, "stores"), 0o750); err != nil {
		t.Fatal(err)
	}
	linked := newDataDir(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, "stores")); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{open, linked} {
		if _, err := newRegistry(t, directory).Open(context.Background(), testKey); !errors.Is(err, paths.ErrDataDirUnsafe) {
			t.Errorf("Open err = %v, want ErrDataDirUnsafe", err)
		}
	}
}

// TestOldStoresInTheDataDirectoryAreIgnored checks that a store an older version left in
// the data directory itself is never listed, read or changed.
func TestOldStoresInTheDataDirectoryAreIgnored(t *testing.T) {
	directory := newDataDir(t)
	oldPath := filepath.Join(directory, testKey+".sqlite3")
	if _, err := openRaw(t, oldPath).Exec("CREATE TABLE conversation (id TEXT PRIMARY KEY); PRAGMA user_version=17"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	registry := newRegistry(t, directory)
	if keys, err := registry.WorkspaceKeys(); err != nil || len(keys) != 0 {
		t.Errorf("WorkspaceKeys = %q, %v, want none", keys, err)
	}
	if registry.Exists(testKey) {
		t.Error("Exists = true for a store in the data directory root")
	}
	store, err := registry.Open(context.Background(), testKey)
	if err != nil {
		t.Fatal(err)
	}
	if store.Path() != storePathIn(directory) {
		t.Errorf("Path = %s", store.Path())
	}
	after, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Error("the old store changed")
	}
}

// A new ledger is the Python ledger schema migrated to LedgerSchemaVersion.
func TestNewLedgerIsTheMigratedPythonSchema(t *testing.T) {
	directory := newDataDir(t)
	ledger, err := newRegistry(t, directory).OpenLedger(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Path() != filepath.Join(directory, "token_ledger.sqlite3") {
		t.Errorf("Path = %s", ledger.Path())
	}
	database := openRaw(t, ledger.Path())
	compareRows(t, masterRows(t, database), fixtureRows(t, "ledger_v2_master.jsonl"))
	if version := userVersion(t, database); version != LedgerSchemaVersion {
		t.Errorf("user_version = %d, want %d", version, LedgerSchemaVersion)
	}
}

// A version 1 ledger keeps its rows when it is migrated, and then holds one row per model
// of a slot.
func TestVersion1LedgerIsMigrated(t *testing.T) {
	ctx := context.Background()
	directory := newDataDir(t)
	raw := openRaw(t, filepath.Join(directory, LedgerFilename))
	statements := []string{
		ledgerSchema,
		"INSERT INTO model_usage VALUES ('w', 'r', 1, 'model-a', 100, 50, 150, 'reported', 7)",
		"PRAGMA user_version=1",
	}
	for _, statement := range statements {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := newRegistry(t, directory).OpenLedger(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var count, total int64
	err = ledger.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO model_usage VALUES ('w', 'r', 1, 'model-b', 7, 3, 10, 'reported', 8)"); err != nil {
			return err
		}
		return tx.QueryRow("SELECT count(*), sum(total_tokens) FROM model_usage").Scan(&count, &total)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || total != 160 {
		t.Errorf("rows = %d, total = %d, want 2 rows and 160", count, total)
	}
	if version := userVersion(t, openRaw(t, ledger.Path())); version != LedgerSchemaVersion {
		t.Errorf("user_version = %d, want %d", version, LedgerSchemaVersion)
	}
}

// TestFullTextTriggersFire checks that the replayed triggers index new briefs and
// messages.
func TestFullTextTriggersFire(t *testing.T) {
	ctx := context.Background()
	store, err := newRegistry(t, newDataDir(t)).Open(ctx, testKey)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Write(ctx, func(tx *sql.Tx) error {
		statements := []string{
			"INSERT INTO conversation (id, brief, open) VALUES ('r1', 'zebra brief', 1)",
			"INSERT INTO participant (id, room, label, role) VALUES (1, 'r1', 'Lead', 1)",
			"INSERT INTO message (id, room, author, body, created) VALUES (7, 'r1', 1, 'giraffe body', 1)",
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = store.Read(ctx, func(tx *sql.Tx) error {
		var messageID sql.NullInt64
		row := tx.QueryRowContext(ctx, "SELECT message_id FROM conversation_search WHERE conversation_search MATCH ?", "giraffe")
		if err := row.Scan(&messageID); err != nil {
			return err
		}
		if messageID.Int64 != 7 {
			t.Errorf("message_id = %v, want 7", messageID)
		}
		row = tx.QueryRowContext(ctx, "SELECT message_id FROM conversation_search WHERE conversation_search MATCH ?", "zebra")
		if err := row.Scan(&messageID); err != nil {
			return err
		}
		if messageID.Valid {
			t.Errorf("brief row message_id = %v, want NULL", messageID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestOtherVersionsAreRefused covers older stores, which earlier versions migrated, a
// newer store, and a newer ledger.
func TestOtherVersionsAreRefused(t *testing.T) {
	ctx := context.Background()
	for _, version := range []int{14, 15, 16, 17, 18, 1, SchemaVersion + 1, -1} {
		directory := newStoresDir(t)
		path := storePathIn(directory)
		if _, err := openRaw(t, path).Exec("PRAGMA user_version=" + strconv.Itoa(version)); err != nil {
			t.Fatal(err)
		}
		_, err := newRegistry(t, directory).Open(ctx, testKey)
		if !errors.Is(err, ErrUnsupportedVersion) || err.Error() != "Unsupported bridge database version" {
			t.Errorf("version %d: err = %v", version, err)
		}
		if version := userVersion(t, openRaw(t, path)); version == SchemaVersion {
			t.Errorf("refused store was changed to version %d", version)
		}
	}
	directory := newDataDir(t)
	if _, err := openRaw(t, filepath.Join(directory, LedgerFilename)).Exec("PRAGMA user_version=" + strconv.Itoa(LedgerSchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	_, err := newRegistry(t, directory).OpenLedger(ctx)
	if err == nil || err.Error() != "Unsupported token ledger database version" {
		t.Errorf("ledger err = %v", err)
	}
}

func TestInvalidWorkspaceKeysAreRefused(t *testing.T) {
	directory := newDataDir(t)
	for _, key := range []string{"", "../" + testKey[3:], strings.ToUpper(testKey), testKey + "0", testKey[1:]} {
		if _, err := newRegistry(t, directory).Open(context.Background(), key); !errors.Is(err, ErrInvalidWorkspaceKey) {
			t.Errorf("Open(%q) err = %v", key, err)
		}
		if NewRegistry(directory).Exists(key) {
			t.Errorf("Exists(%q) = true", key)
		}
	}
	if entries, _ := os.ReadDir(directory); len(entries) != 0 {
		t.Errorf("files created: %v", entries)
	}
}

func TestOpenReturnsTheCachedStore(t *testing.T) {
	directory := newDataDir(t)
	registry := newRegistry(t, directory)
	if registry.Exists(testKey) {
		t.Fatal("store exists before Open")
	}
	var group sync.WaitGroup
	stores := make([]*Store, 8)
	for index := range stores {
		group.Go(func() {
			store, err := registry.Open(context.Background(), testKey)
			if err != nil {
				t.Error(err)
			}
			stores[index] = store
		})
	}
	group.Wait()
	for _, store := range stores[1:] {
		if store != stores[0] {
			t.Fatal("Open returned different stores for one key")
		}
	}
	if !registry.Exists(testKey) {
		t.Error("Exists = false after Open")
	}
}

// TestConcurrentFirstOpenCreatesOnce opens one new file through separate pools at once,
// as separate processes would, bypassing the per-process cache.
func TestConcurrentFirstOpenCreatesOnce(t *testing.T) {
	path := storePathIn(newStoresDir(t))
	var group sync.WaitGroup
	stores := make([]*Store, 6)
	errs := make([]error, len(stores))
	for index := range stores {
		group.Go(func() {
			stores[index], errs[index] = openDatabase(context.Background(), path, workspaceSpec)
		})
	}
	group.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("open %d: %v", index, err)
		}
		defer stores[index].close()
	}
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if version := userVersion(t, database); version != SchemaVersion {
		t.Errorf("user_version = %d", version)
	}
}

// TestPathsWithSpecialCharacters opens stores under directories whose names SQLite
// would misread in a plain "file:" URI.
func TestPathsWithSpecialCharacters(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"with space", "hash#mark", "per%25cent", "per%cent", "question?mark", "all #%?&=;"} {
		directory := filepath.Join(newDataDir(t), name)
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		store, err := newRegistry(t, directory).Open(ctx, testKey)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		err = store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO conversation (id, brief, open) VALUES ('r', 'b', 1)")
			return err
		})
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		entries, err := os.ReadDir(filepath.Join(directory, "stores"))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range entries {
			found = found || entry.Name() == testKey+".sqlite3"
		}
		if !found {
			t.Errorf("%q: store file missing, directory holds %v", name, entries)
		}
		parent, _ := os.ReadDir(filepath.Dir(directory))
		if len(parent) != 1 {
			t.Errorf("%q: stray files beside the directory: %v", name, parent)
		}
	}
}

func TestWriteIsVisibleToRead(t *testing.T) {
	ctx := context.Background()
	store, err := newRegistry(t, newDataDir(t)).Open(ctx, testKey)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO conversation (id, brief, open) VALUES (?, ?, 1)", "r1", "first")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("abort")
	err = store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO conversation (id, brief, open) VALUES ('r2', 'rolled back', 1)"); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v, want the work error", err)
	}
	var briefs []string
	err = store.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT brief FROM conversation ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var brief string
			if err := rows.Scan(&brief); err != nil {
				return err
			}
			briefs = append(briefs, brief)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(briefs, []string{"first"}) {
		t.Errorf("briefs = %q", briefs)
	}
}

// holdWriteLock takes the write lock of path from another connection pool, as another
// process would, and releases it after hold.
func holdWriteLock(t *testing.T, path, id string, hold time.Duration) <-chan struct{} {
	t.Helper()
	database, err := sql.Open("sqlite", connectionString(path, true))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO conversation (id, brief, open) VALUES (?, 'b', 1)", id); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(hold)
		_ = tx.Commit()
		_ = database.Close()
		close(released)
	}()
	return released
}

// TestWriteWaitsForAnotherWriter checks the 5 second busy timeout: a short hold is
// waited out, a long one ends in "database is locked".
func TestWriteWaitsForAnotherWriter(t *testing.T) {
	ctx := context.Background()
	store, err := newRegistry(t, newDataDir(t)).Open(ctx, testKey)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(id string) error {
		return store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO conversation (id, brief, open) VALUES (?, 'b', 1)", id)
			return err
		})
	}
	released := holdWriteLock(t, store.Path(), "short-hold", time.Second)
	started := time.Now()
	if err := insert("after-short-hold"); err != nil {
		t.Fatalf("write after a 1 s hold: %v", err)
	}
	if waited := time.Since(started); waited < 900*time.Millisecond {
		t.Errorf("write waited %v, want about 1 s", waited)
	}
	<-released
	released = holdWriteLock(t, store.Path(), "long-hold", 7*time.Second)
	started = time.Now()
	err = insert("during-long-hold")
	waited := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("write during a 7 s hold: err = %v", err)
	}
	if waited < 4500*time.Millisecond || waited > 6500*time.Millisecond {
		t.Errorf("write gave up after %v, want about 5 s", waited)
	}
	<-released
}

// TestNewFilesArePrivate checks that the store, ledger and their WAL files get mode 0600
// even under a permissive umask, as Python's daemon gets from its umask 077.
func TestNewFilesArePrivate(t *testing.T) {
	previous := syscall.Umask(0o022)
	defer syscall.Umask(previous)
	ctx := context.Background()
	directory := newDataDir(t)
	store, err := newRegistry(t, directory).Open(ctx, testKey)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := newRegistry(t, directory).OpenLedger(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{store.Path(), ledger.Path()} {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, err := os.Stat(path + suffix)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("%s mode = %o, want 600", filepath.Base(path+suffix), info.Mode().Perm())
			}
		}
	}
}

func TestWorkspaceKeysSkipsOtherFiles(t *testing.T) {
	directory := newStoresDir(t)
	other := strings.Repeat("0", 64)
	names := []string{
		testKey + ".sqlite3", other + ".sqlite3", "token_ledger.sqlite3",
		testKey + ".sqlite3-wal", strings.ToUpper(testKey) + ".sqlite3",
		testKey[1:] + ".sqlite3", testKey + "0.sqlite3", "tokens.json", "core.sock",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(directory, "stores", name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := NewRegistry(directory).WorkspaceKeys()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{other, testKey}; !reflect.DeepEqual(keys, want) {
		t.Errorf("WorkspaceKeys = %q, want %q", keys, want)
	}
}

// writeVersion19Store creates a store as the first core with StoresDirectory left it, with one
// conversation and two members, runs extra on it, and sets its version.
func writeVersion19Store(t *testing.T, path string, version int, extra ...string) {
	t.Helper()
	database := openRaw(t, path)
	statements := append([]string{
		workspaceSchema,
		"INSERT INTO conversation (id, brief, open) VALUES ('r1', 'brief', 1)",
		"INSERT INTO participant (id, room, label, role) VALUES (1, 'r1', 'Lead', 1), (2, 'r1', 'Worker', 3)",
	}, extra...)
	statements = append(statements, "PRAGMA user_version="+strconv.Itoa(version))
	for _, statement := range statements {
		if _, err := database.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

// columnValues runs a query that selects one nullable integer column and returns its
// values, nil for NULL.
func columnValues(t *testing.T, database *sql.DB, query string) []any {
	t.Helper()
	rows, err := database.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var values []any
	for rows.Next() {
		var value sql.NullInt64
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		if value.Valid {
			values = append(values, value.Int64)
		} else {
			values = append(values, nil)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

// TestVersion19StoreAddsContextColumns checks that the migration from version 19 adds the
// three context columns and the checkpoint column to participant, empty for existing
// rows, and keeps the rows.
func TestVersion19StoreAddsContextColumns(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 19)
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, version19Fixture))
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if version := userVersion(t, database); version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
	for _, column := range []string{"context_tokens", "context_window", "context_updated", "checkpoint"} {
		// column is one of four constant names.
		got := columnValues(t, database, "SELECT "+column+" FROM participant ORDER BY id")
		if !reflect.DeepEqual(got, []any{nil, nil}) {
			t.Errorf("%s = %v, want [<nil> <nil>]", column, got)
		}
	}
}

// TestVersion20StoreAddsCheckpointColumn checks that the migration from version 20 adds
// the checkpoint column to participant, empty for existing rows, and keeps the context
// fill.
func TestVersion20StoreAddsCheckpointColumn(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 20, version20Changes, "UPDATE participant SET context_tokens = 500 WHERE id = 2")
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, "workspace_v20_master.jsonl"))
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if version := userVersion(t, database); version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
	if got := columnValues(t, database, "SELECT checkpoint FROM participant ORDER BY id"); !reflect.DeepEqual(got, []any{nil, nil}) {
		t.Errorf("checkpoint = %v, want [<nil> <nil>]", got)
	}
	if got := columnValues(t, database, "SELECT context_tokens FROM participant ORDER BY id"); !reflect.DeepEqual(got, []any{nil, int64(500)}) {
		t.Errorf("context_tokens = %v, want [<nil> 500]", got)
	}
}

// TestVersion21StoreAddsConceptTables checks that the migration from version 21 creates
// the concept tables, keeps the existing rows and the checkpoint, and that the new
// constraints hold.
func TestVersion21StoreAddsConceptTables(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 21, version20Changes, version21Changes, "UPDATE participant SET checkpoint = 7 WHERE id = 1")
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, "workspace_v21_master.jsonl"))
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if version := userVersion(t, database); version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
	if got := columnValues(t, database, "SELECT checkpoint FROM participant ORDER BY id"); !reflect.DeepEqual(got, []any{int64(7), nil}) {
		t.Errorf("checkpoint = %v, want [7 <nil>]", got)
	}
	insertConcept := "INSERT INTO concept (room, path, type, title, body, status, author, generated, updated) VALUES ('r1', ?, 'Decision', 'Title', 'Body', ?, 1, 1, 1)"
	if _, err := database.Exec(insertConcept, "decisions/one", "draft"); err != nil {
		t.Fatalf("valid concept: %v", err)
	}
	refused := map[string]func() error{
		"unknown status": func() error {
			_, err := database.Exec(insertConcept, "decisions/two", "final")
			return err
		},
		"duplicate path": func() error {
			_, err := database.Exec(insertConcept, "decisions/one", "draft")
			return err
		},
		"source without message or resource": func() error {
			_, err := database.Exec("INSERT INTO concept_source (concept, source_id, message, resource) VALUES (1, 's1', NULL, NULL)")
			return err
		},
	}
	for name, insert := range refused {
		if insert() == nil {
			t.Errorf("%s: insert was accepted", name)
		}
	}
	if _, err := database.Exec("INSERT INTO concept_source (concept, source_id, resource, excerpt) VALUES (1, 'retry-go', 'internal/worker/retry.go', 'retry')"); err != nil {
		t.Errorf("file source: %v", err)
	}
	if _, err := database.Exec("INSERT INTO concept_review (concept, verifier, at, revision) VALUES (1, 2, 5, 1)"); err != nil {
		t.Errorf("verification: %v", err)
	}
}

// TestVersion22StoreKeepsLegacyReviews migrates review history without trusting it.
func TestVersion22StoreKeepsLegacyReviews(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 22, version20Changes, version21Changes, version22Changes,
		"INSERT INTO concept (room, path, type, title, body, author, generated, updated) VALUES ('r1', 'decisions/one', 'Decision', 'Title', 'Body', 1, 5, 5)",
		"INSERT INTO concept_verification (concept, verifier, at) VALUES (1, 2, 5)")
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if got := columnValues(t, database, "SELECT revision FROM concept_review"); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Errorf("legacy review revision = %v, want [0]", got)
	}
	if got := columnValues(t, database, "SELECT revision FROM concept"); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Errorf("concept revision = %v, want [1]", got)
	}
}

// TestVersion23StoreIndexesConceptsAndKeepsSourcesUnchecked migrates a version 23 store
// with a concept: the concept enters the search index, and its file source has no
// fingerprint.
func TestVersion23StoreIndexesConceptsAndKeepsSourcesUnchecked(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 23, version20Changes, version21Changes, version22Changes, version23Changes,
		"INSERT INTO concept (room, path, type, title, body, author, generated, updated) VALUES ('r1', 'decisions/retry', 'Decision', 'Retry only idempotent jobs', 'Body', 1, 5, 5)",
		"INSERT INTO concept_source (concept, source_id, resource, excerpt) VALUES (1, 'retry-go', 'retry.go#L4', 'if !job.Idempotent {')")
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if got := columnValues(t, database, "SELECT rowid FROM concept_fts WHERE concept_fts MATCH 'idempotent'"); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Errorf("search for the migrated concept = %v, want [1]", got)
	}
	if got := columnValues(t, database, "SELECT lines_sha256 FROM concept_source"); !reflect.DeepEqual(got, []any{nil}) {
		t.Errorf("migrated source fingerprint = %v, want [nil]", got)
	}
}

// TestVersion25StoreAddsPauses checks that the migration from version 25 leaves existing
// conversations and fresh runs running and creates the pause table.
func TestVersion25StoreAddsPauses(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 25, version20Changes, version21Changes, version22Changes, version23Changes,
		version24Changes, version25Changes,
		"INSERT INTO assignment (id, slot, room, plugin, invite_hash, state, deadline) VALUES ('a1', 2, 'r1', 'glm', 'hash', 'running', 100)")
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if got := columnValues(t, database, "SELECT paused_at FROM conversation"); !reflect.DeepEqual(got, []any{nil}) {
		t.Errorf("paused_at = %v, want [<nil>]", got)
	}
	if got := columnValues(t, database, "SELECT paused FROM assignment"); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Errorf("assignment paused = %v, want [0]", got)
	}
	if _, err := database.Exec("INSERT INTO conversation_pause (room, started, ended) VALUES ('r1', 10, 20)"); err != nil {
		t.Errorf("insert a pause: %v", err)
	}
}

// TestVersion26StoreAddsGoalTable checks that the migration from version 26 creates the
// goal table, keeps the existing rows, allows one team goal and one goal per slot in a
// conversation, and refuses a second team goal and an unknown state.
func TestVersion26StoreAddsGoalTable(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 26, version20Changes, version21Changes, version22Changes, version23Changes,
		version24Changes, version25Changes, version26Changes)
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if got := columnValues(t, database, "SELECT id FROM participant ORDER BY id"); !reflect.DeepEqual(got, []any{int64(1), int64(2)}) {
		t.Errorf("participants = %v, want [1 2]", got)
	}
	if _, err := database.Exec("INSERT INTO message (id, room, author, body, created) VALUES (1, 'r1', 1, 'goal', 1)"); err != nil {
		t.Fatal(err)
	}
	insertGoal := "INSERT INTO goal (room, slot, body, state, author, message, updated) VALUES ('r1', ?, 'Ship it', ?, 1, 1, 1)"
	for _, slot := range []any{nil, 1, 2} {
		if _, err := database.Exec(insertGoal, slot, "active"); err != nil {
			t.Fatalf("goal for slot %v: %v", slot, err)
		}
	}
	refused := map[string]func() error{
		"second team goal": func() error {
			_, err := database.Exec(insertGoal, nil, "active")
			return err
		},
		"second goal for a slot": func() error {
			_, err := database.Exec(insertGoal, 1, "met")
			return err
		},
		"unknown state": func() error {
			_, err := database.Exec("INSERT INTO goal (room, slot, body, state, author, message, updated) VALUES ('r2', NULL, 'x', 'paused', 1, 1, 1)")
			return err
		},
	}
	for name, insert := range refused {
		if insert() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// TestVersion27StoreAddsSharedFileTable checks that the migration from version 27 creates
// the shared_file table, keeps the existing rows, allows a file without a message, and
// refuses a second row for the same blob.
func TestVersion27StoreAddsSharedFileTable(t *testing.T) {
	directory := newStoresDir(t)
	path := storePathIn(directory)
	writeVersion19Store(t, path, 27, version20Changes, version21Changes, version22Changes, version23Changes,
		version24Changes, version25Changes, version26Changes, version27Changes)
	database := openRaw(t, path)
	compareRows(t, masterRows(t, database), fixtureRows(t, "workspace_v27_master.jsonl"))
	if _, err := newRegistry(t, directory).Open(context.Background(), testKey); err != nil {
		t.Fatal(err)
	}
	compareRows(t, masterRows(t, database), fixtureRows(t, currentFixture))
	if version := userVersion(t, database); version != SchemaVersion {
		t.Errorf("user_version = %d, want %d", version, SchemaVersion)
	}
	if got := columnValues(t, database, "SELECT id FROM participant ORDER BY id"); !reflect.DeepEqual(got, []any{int64(1), int64(2)}) {
		t.Errorf("participants = %v, want [1 2]", got)
	}
	insertFile := "INSERT INTO shared_file (room, uploader, name, media_type, size, blob, created) VALUES ('r1', 1, 'shot.png', 'image/png', 10, ?, 5)"
	if _, err := database.Exec(insertFile, "0123456789abcdef0123456789abcdef.png"); err != nil {
		t.Fatalf("insert a file: %v", err)
	}
	if got := columnValues(t, database, "SELECT message FROM shared_file"); !reflect.DeepEqual(got, []any{nil}) {
		t.Errorf("message = %v, want [<nil>]", got)
	}
	if got := columnValues(t, database, "SELECT removed FROM shared_file"); !reflect.DeepEqual(got, []any{nil}) {
		t.Errorf("removed = %v, want [<nil>]", got)
	}
	if _, err := database.Exec(insertFile, "0123456789abcdef0123456789abcdef.png"); err == nil {
		t.Error("a second row for the same blob was accepted")
	}
}
