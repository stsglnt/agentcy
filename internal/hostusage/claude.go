package hostusage

import (
	"bytes"
	"encoding/json"
	"path/filepath"

	"github.com/witseko/agentcy/internal/wire"
)

// claudeSessionVariable is the variable in which Claude Code gives its session ID to the
// MCP servers it starts. Claude Desktop does not set it.
const claudeSessionVariable = "CLAUDE_CODE_SESSION_ID"

// ClaudeLimitsDirectory is the directory, inside the Claude config directory, where a
// status line command writes the rate_limits object of each session as
// "<session ID>.json". Claude Code gives the windows only to its status line command.
const ClaudeLimitsDirectory = "agentcy-rate-limits"

// claudeReader reads the session JSONL file of one Claude Code session.
type claudeReader struct {
	sessionID string
	// pattern matches the session file in any project directory.
	pattern string
	// limitsPath is the file that the status line writes the session's windows to.
	limitsPath string
}

// claudeLimitsFile is the rate_limits object of the Claude Code status line input.
type claudeLimitsFile struct {
	FiveHour *claudeWindow `json:"five_hour"`
	SevenDay *claudeWindow `json:"seven_day"`
}

// claudeWindow is one window of the status line input. ResetsAt is in Unix seconds.
type claudeWindow struct {
	UsedPercentage float64 `json:"used_percentage"`
	ResetsAt       int64   `json:"resets_at"`
}

// claudeLine is the part of a session line that carries usage.
type claudeLine struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	// RequestSessionID is set on a line that a fork copied from its parent session.
	RequestSessionID string `json:"requestSessionId"`
	// IsSidechain is true on a line of a subagent turn.
	IsSidechain bool `json:"isSidechain"`
	Message     struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// claudeResponse is one own assistant line with usage.
type claudeResponse struct {
	MessageID string
	Model     string
	Usage     Counters
	// Sidechain is true for a subagent turn, which has its own context window.
	Sidechain bool
}

// detectClaude returns a reader when environ names a Claude Code session.
func detectClaude(environ []string) (Reader, bool) {
	sessionID := lookup(environ, claudeSessionVariable)
	directory := configDirectory(environ, "CLAUDE_CONFIG_DIR", ".claude")
	if !sessionIDPattern.MatchString(sessionID) || directory == "" {
		return nil, false
	}
	pattern := filepath.Join(directory, "projects", "*", sessionID+".jsonl")
	limitsPath := filepath.Join(directory, ClaudeLimitsDirectory, sessionID+".json")
	return &claudeReader{sessionID: sessionID, pattern: pattern, limitsPath: limitsPath}, true
}

// SessionKey returns "claude-" plus a digest of the session ID.
func (reader *claudeReader) SessionKey() string {
	return sessionKey("claude-", reader.sessionID)
}

// Read sums the usage of the session's own model responses and reads the windows that
// the status line recorded.
func (reader *claudeReader) Read() (Reading, error) {
	counters, model, err := reader.counters()
	if err != nil {
		return Reading{}, err
	}
	return Reading{Counters: counters, Limits: reader.limits(), Model: model}, nil
}

// counters sums the usage of the session's own model responses. One response spans
// several lines with the same message ID, so the last line of each ID counts once. The
// context size is the input side of the last own response outside a subagent turn, and
// the model is the model of that response.
func (reader *claudeReader) counters() (Counters, string, error) {
	path, err := findSessionFile(reader.pattern)
	if err != nil {
		return Counters{}, "", err
	}
	perMessage := map[string]Counters{}
	var contextTokens int64
	var model string
	err = eachLine(path, func(line []byte) {
		response, found := reader.ownUsage(line)
		if !found {
			return
		}
		perMessage[response.MessageID] = response.Usage
		if !response.Sidechain {
			usage := response.Usage
			contextTokens = usage.Input + usage.CacheRead + usage.CacheCreation
			if wire.IsModelName(response.Model) {
				model = response.Model
			}
		}
	})
	if err != nil {
		return Counters{}, "", err
	}
	var total Counters
	for _, usage := range perMessage {
		total.Input += usage.Input
		total.Output += usage.Output
		total.CacheRead += usage.CacheRead
		total.CacheCreation += usage.CacheCreation
	}
	total.ContextTokens = contextTokens
	return total.clamped(), model, nil
}

// limits reads the windows that the status line wrote for the session. A missing or
// unreadable file gives no windows and does not stop the counters from being reported,
// because the status line hook is optional and its file is outside the host's control.
func (reader *claudeReader) limits() Limits {
	content := readSmallFile(reader.limitsPath)
	var parsed claudeLimitsFile
	if content == nil || json.Unmarshal(content, &parsed) != nil {
		return Limits{}
	}
	var limits Limits
	if parsed.FiveHour != nil {
		limits.FiveHour = newWindow(parsed.FiveHour.UsedPercentage, parsed.FiveHour.ResetsAt)
	}
	if parsed.SevenDay != nil {
		limits.Weekly = newWindow(parsed.SevenDay.UsedPercentage, parsed.SevenDay.ResetsAt)
	}
	return limits
}

// ownUsage returns the response of a line that this session produced. It
// skips history that a resume or a fork copied from another session, which that session
// already counted.
func (reader *claudeReader) ownUsage(line []byte) (claudeResponse, bool) {
	if !bytes.Contains(line, []byte(`"usage"`)) {
		return claudeResponse{}, false
	}
	var parsed claudeLine
	if err := json.Unmarshal(line, &parsed); err != nil {
		return claudeResponse{}, false
	}
	usage := parsed.Message.Usage
	if parsed.Type != "assistant" || usage == nil || parsed.Message.ID == "" {
		return claudeResponse{}, false
	}
	copied := parsed.SessionID != reader.sessionID ||
		(parsed.RequestSessionID != "" && parsed.RequestSessionID != reader.sessionID)
	if copied {
		return claudeResponse{}, false
	}
	return claudeResponse{
		MessageID: parsed.Message.ID,
		Model:     parsed.Message.Model,
		Usage: Counters{
			Input: usage.Input, Output: usage.Output,
			CacheRead: usage.CacheRead, CacheCreation: usage.CacheCreation,
		},
		Sidechain: parsed.IsSidechain,
	}, true
}
