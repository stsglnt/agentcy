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

// codexLine is the part of a rollout line that carries the running token total.
type codexLine struct {
	Payload struct {
		Type string `json:"type"`
		Info *struct {
			Total *codexTotal `json:"total_token_usage"`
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
// out of the input count.
func (reader *codexReader) Read() (Counters, error) {
	path, err := findSessionFile(reader.pattern)
	if err != nil {
		return Counters{}, err
	}
	var last codexTotal
	err = eachLine(path, func(line []byte) {
		if total, found := codexTotalOf(line); found {
			last = total
		}
	})
	if err != nil {
		return Counters{}, err
	}
	return Counters{
		Input:         last.Input - last.Cached - last.CacheWrite,
		Output:        last.Output,
		CacheRead:     last.Cached,
		CacheCreation: last.CacheWrite,
	}.clamped(), nil
}

// codexTotalOf returns the running total of a token_count line.
func codexTotalOf(line []byte) (codexTotal, bool) {
	if !bytes.Contains(line, []byte(`"token_count"`)) {
		return codexTotal{}, false
	}
	var parsed codexLine
	if err := json.Unmarshal(line, &parsed); err != nil {
		return codexTotal{}, false
	}
	info := parsed.Payload.Info
	if parsed.Payload.Type != "token_count" || info == nil || info.Total == nil {
		return codexTotal{}, false
	}
	return *info.Total, true
}
