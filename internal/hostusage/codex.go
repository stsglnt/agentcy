package hostusage

import (
	"bytes"
	"encoding/json"
	"path/filepath"
)

// codexSessionMeta is the "_meta" member in which Codex sends its session ID with every
// tool call. Codex gives its MCP servers no session variable.
const codexSessionMeta = "sessionId"

// codexReader reads the rollout file of one Codex session.
type codexReader struct {
	sessionID string
	// pattern matches the rollout file in any day directory.
	pattern string
}

// codexLine is the part of a rollout line that carries the token usage.
type codexLine struct {
	Payload struct {
		Type string `json:"type"`
		Info *struct {
			Total *codexTotal `json:"total_token_usage"`
			Last  *codexTotal `json:"last_token_usage"`
			// ModelContextWindow is the window size in tokens.
			ModelContextWindow int64 `json:"model_context_window"`
		} `json:"info"`
	} `json:"payload"`
}

// codexTotal is the cumulative usage of a session. Input includes the cached counts.
type codexTotal struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
}

// codexSnapshot is the usage state that one token_count line reports.
type codexSnapshot struct {
	Total codexTotal
	// ContextTokens is the input of the latest request, cached input included.
	ContextTokens int64
	ContextWindow int64
}

// detectCodex returns a reader when the tool call meta names a Codex session.
func detectCodex(environ []string, meta map[string]any) (Reader, bool) {
	sessionID, _ := meta[codexSessionMeta].(string)
	directory := configDirectory(environ, "CODEX_HOME", ".codex")
	if !sessionIDPattern.MatchString(sessionID) || directory == "" {
		return nil, false
	}
	pattern := filepath.Join(directory, "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl")
	return &codexReader{sessionID: sessionID, pattern: pattern}, true
}

// SessionKey returns "codex-" plus a digest of the session ID.
func (reader *codexReader) SessionKey() string {
	return sessionKey("codex-", reader.sessionID)
}

// Read returns the last running total of the rollout file, with the cached counts taken
// out of the input count. The context size is the input of the latest request.
func (reader *codexReader) Read() (Counters, error) {
	path, err := findSessionFile(reader.pattern)
	if err != nil {
		return Counters{}, err
	}
	var last codexSnapshot
	err = eachLine(path, func(line []byte) {
		if snapshot, found := codexSnapshotOf(line); found {
			last = snapshot
		}
	})
	if err != nil {
		return Counters{}, err
	}
	return Counters{
		Input:         last.Total.Input - last.Total.Cached - last.Total.CacheWrite,
		Output:        last.Total.Output,
		CacheRead:     last.Total.Cached,
		CacheCreation: last.Total.CacheWrite,
		ContextTokens: last.ContextTokens,
		ContextWindow: last.ContextWindow,
	}.clamped(), nil
}

// codexSnapshotOf returns the usage state of a token_count line.
func codexSnapshotOf(line []byte) (codexSnapshot, bool) {
	if !bytes.Contains(line, []byte(`"token_count"`)) {
		return codexSnapshot{}, false
	}
	var parsed codexLine
	if err := json.Unmarshal(line, &parsed); err != nil {
		return codexSnapshot{}, false
	}
	info := parsed.Payload.Info
	if parsed.Payload.Type != "token_count" || info == nil || info.Total == nil {
		return codexSnapshot{}, false
	}
	snapshot := codexSnapshot{Total: *info.Total, ContextWindow: info.ModelContextWindow}
	if info.Last != nil {
		snapshot.ContextTokens = info.Last.Input
	}
	return snapshot, true
}
