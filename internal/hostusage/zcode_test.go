package hostusage

import (
	"bytes"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureZcodeSession = "sess_11111111-2222-3333-4444-555555555555"

// zcodeSchema is the model_usage table of ZCode 4.1.2, reduced to the columns that the
// reader and the tests read.
const zcodeSchema = `CREATE TABLE model_usage (
	id text primary key,
	session_id text not null,
	status text not null,
	input_tokens integer not null default 0,
	output_tokens integer not null default 0,
	reasoning_tokens integer not null default 0,
	cache_creation_input_tokens integer not null default 0,
	cache_read_input_tokens integer not null default 0
)`

func zcodeEnviron(directory string) []string {
	return []string{zcodeStorageVariable + "=" + directory}
}

// zcodeMeta is the _meta of a ZCode tool call, reduced to the session ID.
func zcodeMeta(session string) map[string]any {
	return map[string]any{zcodeRequestContext: map[string]any{zcodeSessionMember: session}}
}

// createZcodeDatabase creates a usage database with its model_usage table in write-ahead
// logging mode, as ZCode keeps it, and returns the open connection that made it.
func createZcodeDatabase(t *testing.T, database string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", "file:"+database+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	if _, err := writer.Exec(zcodeSchema); err != nil {
		t.Fatal(err)
	}
	return writer
}

// insertZcodeRequest records one model request of a session.
func insertZcodeRequest(t *testing.T, writer *sql.DB, session string, input, output, cacheRead, cacheCreation int64) {
	t.Helper()
	_, err := writer.Exec("INSERT INTO model_usage (id, session_id, status, input_tokens, output_tokens, "+
		"cache_creation_input_tokens, cache_read_input_tokens) VALUES (lower(hex(randomblob(16))), ?, 'completed', ?, ?, ?, ?)",
		session, input, output, cacheCreation, cacheRead)
	if err != nil {
		t.Fatal(err)
	}
}

// The ZCode reader sums every request of the session and takes the cached counts out of
// the input count. Requests of other sessions do not count.
func TestZcodeReaderSumsTheSessionWithoutCachedInput(t *testing.T) {
	directory := t.TempDir()
	writer := createZcodeDatabase(t, filepath.Join(directory, zcodeDatabase))
	insertZcodeRequest(t, writer, fixtureZcodeSession, 1000, 50, 800, 100)
	insertZcodeRequest(t, writer, fixtureZcodeSession, 500, 20, 0, 0)
	insertZcodeRequest(t, writer, fixtureZcodeSession, 0, 0, 0, 0)
	insertZcodeRequest(t, writer, "sess_99999999-2222-3333-4444-555555555555", 90000, 900, 89000, 0)
	reader, found := Detect(zcodeEnviron(directory), zcodeMeta(fixtureZcodeSession))
	if !found {
		t.Fatal("the ZCode session was not detected")
	}

	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 600, Output: 70, CacheRead: 800, CacheCreation: 100}
	if reading.Counters != want {
		t.Fatalf("got %+v, want %+v", reading.Counters, want)
	}
	if reading.Limits != (Limits{}) {
		t.Fatalf("got windows %+v, and ZCode records none", reading.Limits)
	}
}

// Cached counts above the input count leave no negative uncached input.
func TestZcodeReaderClampsCachedCountsAboveTheInput(t *testing.T) {
	directory := t.TempDir()
	writer := createZcodeDatabase(t, filepath.Join(directory, zcodeDatabase))
	insertZcodeRequest(t, writer, fixtureZcodeSession, 100, 5, 300, 50)
	reader, _ := Detect(zcodeEnviron(directory), zcodeMeta(fixtureZcodeSession))

	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 0, Output: 5, CacheRead: 300, CacheCreation: 50}
	if reading.Counters != want {
		t.Fatalf("got %+v, want %+v", reading.Counters, want)
	}
}

// The reader reads the database while ZCode has it open and after ZCode closed it, and
// never writes it: the database and its write-ahead log keep their bytes, its connection
// refuses a write, and a missing database stays missing.
func TestZcodeReaderOpensTheDatabaseReadOnly(t *testing.T) {
	directory := t.TempDir()
	database := filepath.Join(directory, zcodeDatabase)
	writer := createZcodeDatabase(t, database)
	insertZcodeRequest(t, writer, fixtureZcodeSession, 1000, 50, 800, 100)
	reader, _ := Detect(zcodeEnviron(directory), zcodeMeta(fixtureZcodeSession))

	before, logBefore := readFile(t, database), readFile(t, database+"-wal")
	for range 2 {
		if reading, err := reader.Read(); err != nil || reading.Counters.Output != 50 {
			t.Fatalf("the open database gave %+v, %v", reading, err)
		}
	}
	if !bytes.Equal(before, readFile(t, database)) || !bytes.Equal(logBefore, readFile(t, database+"-wal")) {
		t.Error("a read changed the open database or its write-ahead log")
	}

	// Closing the last writer moves the log into the database, so the baseline is new.
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	closed := readFile(t, database)
	if reading, err := reader.Read(); err != nil || reading.Counters.Output != 50 {
		t.Fatalf("the closed database gave %+v, %v", reading, err)
	}
	if !bytes.Equal(closed, readFile(t, database)) {
		t.Error("a read changed the closed database")
	}

	readOnly, err := sql.Open("sqlite", zcodeConnectionString(database))
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	if _, err := readOnly.Exec("DELETE FROM model_usage"); err == nil {
		t.Error("a write went through the read-only connection string")
	}

	empty := t.TempDir()
	missing, _ := Detect(zcodeEnviron(empty), zcodeMeta(fixtureZcodeSession))
	if _, err := missing.Read(); !errors.Is(err, ErrNoSessionFile) {
		t.Fatalf("got %v, want ErrNoSessionFile", err)
	}
	if _, err := os.Stat(filepath.Join(empty, zcodeDatabase)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the reader created the database: %v", err)
	}
}

// A database that is not what the reader expects gives ErrZcodeUnreadable, whose text has
// no path, instead of a usage report.
func TestZcodeReaderReportsAnUnusableDatabase(t *testing.T) {
	directory := t.TempDir()
	database := filepath.Join(directory, zcodeDatabase)
	writer := createZcodeDatabase(t, database)
	if _, err := writer.Exec("DROP TABLE model_usage"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, _ := Detect(zcodeEnviron(directory), zcodeMeta(fixtureZcodeSession))
	if _, err := reader.Read(); !errors.Is(err, ErrZcodeUnreadable) || strings.Contains(err.Error(), directory) {
		t.Errorf("without the table: got %v, want ErrZcodeUnreadable without the path", err)
	}

	writeFile(t, database, "not a database")
	if _, err := reader.Read(); !errors.Is(err, ErrZcodeUnreadable) || strings.Contains(err.Error(), directory) {
		t.Errorf("with a foreign file: got %v, want ErrZcodeUnreadable without the path", err)
	}
}

// A ZCode session is found through the namespaced request context of the call, and only
// there: a bare ID, another member name, or a top-level member names no session.
func TestZcodeIsDetectedOnlyFromItsRequestContext(t *testing.T) {
	if _, found := Detect(zcodeEnviron(t.TempDir()), zcodeMeta(fixtureZcodeSession)); !found {
		t.Fatal("the ZCode session was not detected")
	}
	for name, meta := range map[string]map[string]any{
		"bare id":            {zcodeRequestContext: map[string]any{zcodeSessionMember: "11111111-2222-3333-4444-555555555555"}},
		"legacy prefix":      {zcodeRequestContext: map[string]any{zcodeSessionMember: "session_11111111-2222-3333-4444-555555555555"}},
		"camel case member":  {zcodeRequestContext: map[string]any{"sessionId": fixtureZcodeSession}},
		"context not object": {zcodeRequestContext: fixtureZcodeSession},
		"top level member":   {zcodeSessionMember: fixtureZcodeSession},
		"id not text":        {zcodeRequestContext: map[string]any{zcodeSessionMember: 7}},
		"path in id":         {zcodeRequestContext: map[string]any{zcodeSessionMember: "sess_../../" + fixtureZcodeSession}},
	} {
		if _, found := Detect(zcodeEnviron(t.TempDir()), meta); found {
			t.Errorf("%s: a reader was returned", name)
		}
	}
	if _, found := Detect(nil, zcodeMeta(fixtureZcodeSession)); found {
		t.Error("a reader was returned without a storage directory")
	}
}

// ZCode comes before the Claude Code variable and the Codex meta, which ZCode sessions
// must never be mistaken for.
func TestZcodeIsDetectedBeforeTheOtherHosts(t *testing.T) {
	uuid := "11111111-2222-3333-4444-555555555555"
	meta := zcodeMeta(fixtureZcodeSession)
	meta["sessionId"] = uuid
	environ := append(zcodeEnviron(t.TempDir()), "CLAUDE_CODE_SESSION_ID="+uuid)
	reader, found := Detect(environ, meta)
	if !found || !strings.HasPrefix(reader.SessionKey(), "zcode-") {
		t.Fatalf("got %v, want the ZCode reader", reader)
	}
}

// A ZCode session key is a valid report_usage session name that does not contain the
// native ID and stays the same.
func TestZcodeSessionKeyHidesTheNativeID(t *testing.T) {
	reader, _ := Detect(zcodeEnviron(t.TempDir()), zcodeMeta(fixtureZcodeSession))
	key := reader.SessionKey()
	if !sessionNamePattern.MatchString(key) || strings.Contains(key, strings.TrimPrefix(fixtureZcodeSession, "sess_")[:8]) {
		t.Errorf("session key %q is not a valid name without the native ID", key)
	}
	if reader.SessionKey() != key {
		t.Error("the session key changed between calls")
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}
