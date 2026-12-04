// Package hostusage reads the token usage that a host application records for its own
// session, so the stdio shim can report it without the model's help. It is the one place
// in the core that knows host file formats: one file per host, each behind Reader.
// Claude Code and Codex identify the session from the process environment or the tool
// call. Cursor does not, so the cursor-hook subcommand records it from Cursor's hooks.
package hostusage

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/witseko/agentcy/internal/wire"
)

// ErrNoSessionFile reports that the host has not written a file for the session.
var ErrNoSessionFile = errors.New("the host session file was not found")

// sessionIDPattern matches the native session IDs of the supported hosts (UUIDs). An ID
// becomes part of a file name pattern, so nothing else is accepted.
var sessionIDPattern = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// sessionKeyDigestLength is the number of hex characters of the digest in a session key.
const sessionKeyDigestLength = 16

// Counters are the cumulative token counts of one host session. Input is uncached input.
// The two context fields describe the latest model response, not a sum.
type Counters struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
	// ContextTokens is the number of tokens in the context window at the latest model
	// response. It goes down after the host compacts the conversation.
	ContextTokens int64
	// ContextWindow is the window size in tokens when the session file states it, else 0.
	ContextWindow int64
}

// IsZero reports whether no tokens were counted.
func (counters Counters) IsZero() bool {
	return counters == Counters{}
}

// Reader reads the usage of one host session.
type Reader interface {
	// SessionKey names the session without revealing its native ID.
	SessionKey() string
	// Read returns the cumulative counters, each clamped to the report limit, and the
	// account's rate-limit windows when the host recorded them.
	Read() (Reading, error)
}

// Detect returns the reader of the host session that started this process. environ is
// the process environment and meta the "_meta" object of a tool call. It returns false
// when no supported host is recognized. ZCode is checked first, because it also sets the
// Claude Code session variable for the processes it starts.
func Detect(environ []string, meta map[string]any) (Reader, bool) {
	if reader, found := detectZcode(environ, meta); found {
		return reader, true
	}
	if reader, found := detectCodex(environ, meta); found {
		return reader, true
	}
	return detectClaude(environ)
}

// sessionKey returns prefix plus a digest of the native session ID.
func sessionKey(prefix, nativeID string) string {
	digest := sha256.Sum256([]byte(nativeID))
	return prefix + hex.EncodeToString(digest[:])[:sessionKeyDigestLength]
}

// lookup returns the value of name in environ, or "".
func lookup(environ []string, name string) string {
	for _, entry := range environ {
		if value, found := strings.CutPrefix(entry, name+"="); found {
			return value
		}
	}
	return ""
}

// configDirectory returns the directory named by the variable override, or child of the
// home directory in environ. It returns "" when neither is set.
func configDirectory(environ []string, override, child string) string {
	if directory := lookup(environ, override); directory != "" {
		return directory
	}
	if home := lookup(environ, "HOME"); home != "" {
		return filepath.Join(home, child)
	}
	return ""
}

// findSessionFile returns the one file that matches pattern, or ErrNoSessionFile.
func findSessionFile(pattern string) (string, error) {
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return "", ErrNoSessionFile
	}
	return matches[0], nil
}

// eachLine calls visit for every line of the file at path. A line has no size limit,
// because hosts write whole messages on one line.
func eachLine(path string, visit func(line []byte)) error {
	file, err := os.Open(path)
	if err != nil {
		return withoutPath(err)
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			visit(line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return withoutPath(err)
		}
	}
}

// withoutPath drops the file path from a file error, because the path holds the native
// session ID and the caller logs the error.
func withoutPath(err error) error {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return pathError.Err
	}
	return err
}

// clamp limits a count to the range that report_usage accepts.
func clamp(count int64) int64 {
	return max(0, min(count, wire.MaxTokenCount))
}

// clamped returns counters with every count inside the report range.
func (counters Counters) clamped() Counters {
	return Counters{
		Input:         clamp(counters.Input),
		Output:        clamp(counters.Output),
		CacheRead:     clamp(counters.CacheRead),
		CacheCreation: clamp(counters.CacheCreation),
		ContextTokens: clamp(counters.ContextTokens),
		ContextWindow: clamp(counters.ContextWindow),
	}
}
