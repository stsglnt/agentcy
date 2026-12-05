package hostusage

import (
	"bytes"
	"encoding/json"
	"path/filepath"

	"github.com/witseko/agentcy/internal/wire"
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

// codexLine is the part of a token_count line that carries the running token total, the
// context size, and the account's rate-limit windows.
type codexLine struct {
	Payload struct {
		Type string `json:"type"`
		Info *struct {
			Total *codexTotal `json:"total_token_usage"`
			Last  *codexTotal `json:"last_token_usage"`
			// ModelContextWindow is the window size in tokens.
			ModelContextWindow int64 `json:"model_context_window"`
		} `json:"info"`
		RateLimits *struct {
			Primary   *codexWindow `json:"primary"`
			Secondary *codexWindow `json:"secondary"`
		} `json:"rate_limits"`
	} `json:"payload"`
}

// codexWindow is one rate-limit window. ResetsAt is in Unix seconds.
type codexWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int64   `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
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
// out of the input count, the context size of the latest request, the last rate-limit
// windows, and the model of the latest turn.
func (reader *codexReader) Read() (Reading, error) {
	path, err := findSessionFile(reader.pattern)
	if err != nil {
		return Reading{}, err
	}
	var last codexSnapshot
	var limits Limits
	var model string
	err = eachLine(path, func(line []byte) {
		if turnModel, found := parseTurnModel(line); found {
			model = turnModel
			return
		}
		parsed, found := parseTokenCount(line)
		if !found {
			return
		}
		if info := parsed.Payload.Info; info != nil && info.Total != nil {
			last = codexSnapshot{Total: *info.Total, ContextWindow: info.ModelContextWindow}
			if info.Last != nil {
				last.ContextTokens = info.Last.Input
			}
		}
		if rateLimits := parsed.Payload.RateLimits; rateLimits != nil {
			limits = codexLimits(rateLimits.Primary, rateLimits.Secondary)
		}
	})
	if err != nil {
		return Reading{}, err
	}
	counters := Counters{
		Input:         last.Total.Input - last.Total.Cached - last.Total.CacheWrite,
		Output:        last.Total.Output,
		CacheRead:     last.Total.Cached,
		CacheCreation: last.Total.CacheWrite,
		ContextTokens: last.ContextTokens,
		ContextWindow: last.ContextWindow,
	}
	return Reading{Counters: counters.clamped(), Limits: limits, Model: model}, nil
}

// codexTurnContext is the part of a turn_context line that names the turn's model.
type codexTurnContext struct {
	Type    string `json:"type"`
	Payload struct {
		Model string `json:"model"`
	} `json:"payload"`
}

// parseTurnModel returns the model of a turn_context line.
func parseTurnModel(line []byte) (string, bool) {
	if !bytes.Contains(line, []byte(`"turn_context"`)) {
		return "", false
	}
	var parsed codexTurnContext
	if err := json.Unmarshal(line, &parsed); err != nil || parsed.Type != "turn_context" {
		return "", false
	}
	return parsed.Payload.Model, wire.IsModelName(parsed.Payload.Model)
}

// parseTokenCount returns the parsed form of a token_count line.
func parseTokenCount(line []byte) (codexLine, bool) {
	var parsed codexLine
	if !bytes.Contains(line, []byte(`"token_count"`)) {
		return parsed, false
	}
	if err := json.Unmarshal(line, &parsed); err != nil {
		return parsed, false
	}
	return parsed, parsed.Payload.Type == "token_count"
}

// codexLimits sorts the windows of a token_count line by their length. Codex names them
// primary and secondary, and either can be the weekly one.
func codexLimits(windows ...*codexWindow) Limits {
	var limits Limits
	for _, window := range windows {
		if window == nil {
			continue
		}
		switch window.WindowMinutes {
		case fiveHourWindowMinutes:
			limits.FiveHour = newWindow(window.UsedPercent, window.ResetsAt)
		case weeklyWindowMinutes:
			limits.Weekly = newWindow(window.UsedPercent, window.ResetsAt)
		}
	}
	return limits
}
