package hostusage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/witseko/agentcy/internal/wire"
)

const (
	// CursorHookBefore is the phase of Cursor's beforeMCPExecution hook.
	CursorHookBefore = "before"
	// CursorHookAfter is the phase of Cursor's afterMCPExecution hook.
	CursorHookAfter = "after"
	// CursorHookStop is the phase of Cursor's stop hook.
	CursorHookStop = "stop"

	cursorServerName         = "agentcy"
	cursorUsageDirectoryName = "agentcy-usage"
	// maxCursorHookBytes bounds one hook payload. A tool result carries the conversation
	// page, and anything larger is ignored rather than parsed.
	maxCursorHookBytes = 4 << 20
	// maxCursorSessionBytes bounds the per-chat usage file.
	maxCursorSessionBytes = 1 << 20
)

// cursorTokenPattern matches a participant token and rejects path characters. A real
// token is 43 URL-safe characters; the bounds leave room for that and nothing else.
var cursorTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{20,128}$`)

// errCursorUsageUnreadable is returned when the usage file exists but cannot be used.
// It names no path, because the path holds the chat id.
var errCursorUsageUnreadable = errors.New("the cursor usage file could not be read")

// cursorReader reads the usage file of one Cursor chat.
type cursorReader struct {
	sessionID string
	path      string
}

// cursorSessionFile is the usage of one Cursor chat, one entry per agent turn.
type cursorSessionFile struct {
	Generations map[string]cursorGeneration `json:"generations"`
}

// cursorGeneration is one turn's token counts. Input is uncached input.
type cursorGeneration struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
}

// cursorHookPayload is the part of a Cursor hook payload this package reads.
type cursorHookPayload struct {
	ConversationID string `json:"conversation_id"`
	GenerationID   string `json:"generation_id"`
	Server         string `json:"mcp_server_name"`
	ToolInput      string `json:"tool_input"`
	ResultJSON     string `json:"result_json"`
	InputTokens    *int64 `json:"input_tokens"`
	OutputTokens   *int64 `json:"output_tokens"`
	CacheRead      *int64 `json:"cache_read_tokens"`
	CacheWrite     *int64 `json:"cache_write_tokens"`
}

// DetectCursor returns the reader of the Cursor chat linked to token, and false when
// no link has been written. environ supplies HOME. A linked chat is reported even before
// its first turn is recorded, so a model's own report_usage joins the same session.
func DetectCursor(environ []string, token string) (Reader, bool) {
	directory := cursorUsageDirectory(environ)
	conversation, ok := cursorConversation(directory, token)
	if !ok {
		return nil, false
	}
	return &cursorReader{
		sessionID: conversation,
		path:      filepath.Join(directory, "sessions", conversation+".json"),
	}, true
}

// SessionKey returns "cursor-" plus a digest of the chat id.
func (reader *cursorReader) SessionKey() string {
	return sessionKey("cursor-", reader.sessionID)
}

// Read sums the turns of the chat. Cursor's hooks do not record rate-limit windows, and
// their counts cover a whole turn rather than one request, so they give no context fill.
func (reader *cursorReader) Read() (Reading, error) {
	info, err := os.Lstat(reader.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Reading{}, ErrNoSessionFile
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCursorSessionBytes {
		return Reading{}, errCursorUsageUnreadable
	}
	content := readRegularFile(reader.path, maxCursorSessionBytes)
	if content == nil {
		return Reading{}, errCursorUsageUnreadable
	}
	var file cursorSessionFile
	if json.Unmarshal(content, &file) != nil {
		return Reading{}, errCursorUsageUnreadable
	}
	return Reading{Counters: file.counters()}, nil
}

// counters sums the turns. A generation id that could not have been written by the hook
// is skipped.
func (file cursorSessionFile) counters() Counters {
	var total Counters
	for id, generation := range file.Generations {
		if !sessionIDPattern.MatchString(id) {
			continue
		}
		total.Input = addCount(total.Input, generation.Input)
		total.Output = addCount(total.Output, generation.Output)
		total.CacheRead = addCount(total.CacheRead, generation.CacheRead)
		total.CacheCreation = addCount(total.CacheCreation, generation.CacheCreation)
	}
	return total.clamped()
}

// addCount adds extra to total without passing the largest count a report accepts.
func addCount(total, extra int64) int64 {
	extra = clamp(extra)
	if total > wire.MaxTokenCount-extra {
		return wire.MaxTokenCount
	}
	return total + extra
}

// HandleCursorHook applies one Cursor hook payload and returns the response Cursor
// should read. phase is the hook that was registered (before, after, or stop), which
// decides the response even when the payload cannot be parsed: a before hook that
// answers with anything else blocks the tool call.
func HandleCursorHook(environ []string, input io.Reader, phase string) []byte {
	payload, ok := readCursorPayload(input)
	if ok {
		applyCursorPayload(environ, phase, payload)
	}
	if phase == CursorHookBefore {
		return []byte("{\"permission\":\"allow\"}\n")
	}
	return []byte("{}\n")
}

// readCursorPayload reads and parses one hook payload. A payload that is too large or
// not JSON is refused.
func readCursorPayload(input io.Reader) (cursorHookPayload, bool) {
	content, err := io.ReadAll(io.LimitReader(input, maxCursorHookBytes+1))
	if err != nil || len(content) == 0 || len(content) > maxCursorHookBytes {
		return cursorHookPayload{}, false
	}
	var payload cursorHookPayload
	if json.Unmarshal(content, &payload) != nil {
		return cursorHookPayload{}, false
	}
	return payload, true
}

// applyCursorPayload records a link or a turn. Failures stay on disk only: the hook
// must not print a path or a token.
func applyCursorPayload(environ []string, phase string, payload cursorHookPayload) {
	directory := cursorUsageDirectory(environ)
	if directory == "" || !sessionIDPattern.MatchString(payload.ConversationID) {
		return
	}
	switch phase {
	case CursorHookBefore, CursorHookAfter:
		if payload.Server != cursorServerName {
			return
		}
		token := tokenFromToolInput(payload.ToolInput)
		if token == "" && phase == CursorHookAfter {
			token = tokenFromToolResult(payload.ResultJSON)
		}
		linkCursorToken(directory, payload.ConversationID, token)
	case CursorHookStop:
		recordCursorTurn(directory, payload)
	}
}

// linkCursorToken remembers which chat a participant token belongs to. The token is
// stored only as a digest. A call that is not for the agentcy server, or that carries
// no token yet, changes nothing.
func linkCursorToken(directory, conversation, token string) {
	if !cursorTokenPattern.MatchString(token) {
		return
	}
	_ = withCursorLock(directory, func() error {
		if err := os.MkdirAll(filepath.Join(directory, "conversations"), 0o700); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(directory, "tokens"), 0o700); err != nil {
			return err
		}
		marker := filepath.Join(directory, "conversations", conversation)
		if err := writeNewFile(marker, nil); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		return writePrivateFile(filepath.Join(directory, "tokens", cursorTokenFile(token)), []byte(conversation+"\n"))
	})
}

// recordCursorTurn stores one turn's counts for a chat that has already called agentcy.
// Cursor's input_tokens include both cache figures, so the uncached input is the remainder.
func recordCursorTurn(directory string, payload cursorHookPayload) {
	if !sessionIDPattern.MatchString(payload.GenerationID) || !payload.hasTokens() {
		return
	}
	// A chat that has not called agentcy has no marker. Stop runs for every Cursor chat,
	// so missing markers must not create the usage directory.
	marker := filepath.Join(directory, "conversations", payload.ConversationID)
	if _, err := os.Lstat(marker); err != nil {
		return
	}
	_ = withCursorLock(directory, func() error {
		if _, err := os.Lstat(marker); err != nil {
			return nil
		}
		if err := os.MkdirAll(filepath.Join(directory, "sessions"), 0o700); err != nil {
			return err
		}
		path := filepath.Join(directory, "sessions", payload.ConversationID+".json")
		file := readCursorSession(path)
		if file.Generations == nil {
			file.Generations = map[string]cursorGeneration{}
		}
		file.Generations[payload.GenerationID] = payload.generation()
		encoded, err := json.Marshal(file)
		if err != nil {
			return err
		}
		return writePrivateFile(path, encoded)
	})
}

// hasTokens reports whether the payload carries any token count.
func (payload cursorHookPayload) hasTokens() bool {
	return payload.InputTokens != nil || payload.OutputTokens != nil ||
		payload.CacheRead != nil || payload.CacheWrite != nil
}

// generation returns the turn's counts with cache separated from uncached input.
func (payload cursorHookPayload) generation() cursorGeneration {
	input := hookCount(payload.InputTokens)
	cacheRead := hookCount(payload.CacheRead)
	cacheWrite := hookCount(payload.CacheWrite)
	uncached := input - cacheRead - cacheWrite
	if uncached < 0 {
		uncached = 0
	}
	return cursorGeneration{
		Input: clamp(uncached), Output: clamp(hookCount(payload.OutputTokens)),
		CacheRead: clamp(cacheRead), CacheCreation: clamp(cacheWrite),
	}
}

// hookCount returns a missing count as zero.
func hookCount(count *int64) int64 {
	if count == nil {
		return 0
	}
	return *count
}

// readCursorSession returns the usage file, or an empty one when it is missing or
// unreadable. The next write replaces an unreadable file.
func readCursorSession(path string) cursorSessionFile {
	content := readRegularFile(path, maxCursorSessionBytes)
	var file cursorSessionFile
	if content != nil {
		_ = json.Unmarshal(content, &file)
	}
	return file
}

// tokenFromToolInput returns the participant token of an agentcy tool argument object.
func tokenFromToolInput(raw string) string {
	if !strings.Contains(raw, `"token"`) {
		return ""
	}
	var fields map[string]any
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return ""
	}
	token, _ := fields["token"].(string)
	if cursorTokenPattern.MatchString(token) {
		return token
	}
	return ""
}

// tokenFromToolResult returns the participant token from a tool result's text block.
// join and create put the token there, not in the arguments.
func tokenFromToolResult(raw string) string {
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal([]byte(raw), &result) != nil {
		return ""
	}
	for _, content := range result.Content {
		if token := tokenFromToolInput(content.Text); token != "" {
			return token
		}
	}
	return ""
}

// cursorUsageDirectory returns ~/.cursor/agentcy-usage, or "" when HOME is unset.
func cursorUsageDirectory(environ []string) string {
	home := lookup(environ, "HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".cursor", cursorUsageDirectoryName)
}

// cursorConversation reads the chat id linked to token.
func cursorConversation(directory, token string) (string, bool) {
	if directory == "" || !cursorTokenPattern.MatchString(token) {
		return "", false
	}
	content := readSmallFile(filepath.Join(directory, "tokens", cursorTokenFile(token)))
	conversation := strings.TrimSpace(string(content))
	if !sessionIDPattern.MatchString(conversation) {
		return "", false
	}
	return conversation, true
}

// cursorTokenFile is the SHA-256 hex digest of a participant token.
func cursorTokenFile(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

// withCursorLock runs body while holding the usage directory lock.
func withCursorLock(directory string, body func() error) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err := rejectSymlink(directory); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(directory, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	return body()
}

// writeNewFile creates path with content and fails when it already exists.
func writeNewFile(path string, content []byte) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(content)
	return err
}

// writePrivateFile replaces path with content. A temporary file in the same directory
// is renamed over the destination, so a reader never sees a partial file.
func writePrivateFile(path string, content []byte) error {
	if err := rejectSymlink(filepath.Dir(path)); err != nil {
		return err
	}
	if err := rejectSymlink(path); err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, content, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// rejectSymlink returns an error when path is a symbolic link. A missing path is not
// an error.
func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return errCursorUsageUnreadable
	}
	return nil
}
