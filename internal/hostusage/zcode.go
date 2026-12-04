package hostusage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	_ "modernc.org/sqlite"
)

// zcodeRequestContext is the "_meta" member in which ZCode sends its request context with
// every tool call. ZCode gives its MCP servers no session variable to rely on.
const zcodeRequestContext = "com.zcode/request-context"

// zcodeSessionMember is the member of the request context that holds the session ID.
const zcodeSessionMember = "session_id"

// zcodeStorageVariable names the directory that holds the command-line state of ZCode.
// ZCode reads it itself, so an override moves the usage database too.
const zcodeStorageVariable = "ZCODE_STORAGE_DIR"

// zcodeDatabase is the usage database inside the ZCode storage directory.
const zcodeDatabase = "cli/db/db.sqlite"

// zcodeSessionIDPattern matches the native session IDs of ZCode: "sess_" and a UUID.
var zcodeSessionIDPattern = regexp.MustCompile(`^sess_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ErrZcodeUnreadable reports that the usage database of ZCode exists but cannot be read,
// for example after a ZCode upgrade changed its tables. The shim logs it and reports
// nothing. Its text has no path.
var ErrZcodeUnreadable = errors.New("the ZCode usage database could not be read")

// zcodeQuery sums the usage of every model request of one session. ZCode counts cached
// input in input_tokens.
const zcodeQuery = "SELECT COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), " +
	"COALESCE(SUM(cache_read_input_tokens), 0), COALESCE(SUM(cache_creation_input_tokens), 0) " +
	"FROM model_usage WHERE session_id = ?"

// zcodeReadTimeout bounds one read of the database.
const zcodeReadTimeout = 5 * time.Second

// zcodeReader reads the usage that ZCode records in its SQLite database for one session.
type zcodeReader struct {
	sessionID string
	// database is the path of the usage database of ZCode.
	database string
}

// detectZcode returns a reader when the tool call meta names a ZCode session.
func detectZcode(environ []string, meta map[string]any) (Reader, bool) {
	requestContext, _ := meta[zcodeRequestContext].(map[string]any)
	sessionID, _ := requestContext[zcodeSessionMember].(string)
	directory := configDirectory(environ, zcodeStorageVariable, ".zcode")
	if !zcodeSessionIDPattern.MatchString(sessionID) || directory == "" {
		return nil, false
	}
	return &zcodeReader{sessionID: sessionID, database: filepath.Join(directory, zcodeDatabase)}, true
}

// SessionKey returns "zcode-" plus a digest of the session ID.
func (reader *zcodeReader) SessionKey() string {
	return sessionKey("zcode-", reader.sessionID)
}

// Read sums the usage of every model request that ZCode recorded for the session, with the
// cached counts taken out of the input count. ZCode records no rate-limit windows. A
// missing database means that ZCode has not written one yet. Any other failure, such as a
// table that a new ZCode release renamed, is ErrZcodeUnreadable.
func (reader *zcodeReader) Read() (Reading, error) {
	if _, err := os.Stat(reader.database); errors.Is(err, fs.ErrNotExist) {
		return Reading{}, ErrNoSessionFile
	}
	ctx, cancel := context.WithTimeout(context.Background(), zcodeReadTimeout)
	defer cancel()
	database, err := sql.Open("sqlite", zcodeConnectionString(reader.database))
	if err != nil {
		return Reading{}, fmt.Errorf("%w: %v", ErrZcodeUnreadable, err)
	}
	defer database.Close()
	var input, output, cacheRead, cacheCreation int64
	err = database.QueryRowContext(ctx, zcodeQuery, reader.sessionID).Scan(&input, &output, &cacheRead, &cacheCreation)
	if err != nil {
		return Reading{}, fmt.Errorf("%w: %v", ErrZcodeUnreadable, err)
	}
	counters := Counters{Input: input - cacheRead - cacheCreation, Output: output, CacheRead: cacheRead, CacheCreation: cacheCreation}
	return Reading{Counters: counters.clamped()}, nil
}

// zcodeConnectionString returns the DSN of the usage database. mode ro opens it read-only:
// SQLite does not create a missing file, and no statement can write. The DSN is built with
// net/url because SQLite reads "#" and "?" in a plain "file:" path as the end of the file
// name.
func zcodeConnectionString(database string) string {
	query := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}}
	return (&url.URL{Scheme: "file", Path: database, RawQuery: query.Encode()}).String()
}
