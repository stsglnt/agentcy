package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"unicode"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/paths"
)

// Provider names, as the hook's --provider flag and the configuration spell them.
const (
	ProviderClaude = "claude"
	ProviderCodex  = "codex"
)

// Hook events used by current and earlier pilot hook registrations.
const (
	EventPermission = "permission"
	EventPostTool   = "post-tool"
)

// MaxHookInputBytes caps the hook input that the hook reads and the broker accepts.
const MaxHookInputBytes = 256 << 10

// MaxCommandBytes caps a command that may leave the machine. A Slack plain_text section
// holds at most 3000 characters, and a longer command stays with the desktop dialog.
const MaxCommandBytes = 2500

// ErrNotEligible marks a request that the desktop dialog must handle alone.
var ErrNotEligible = errors.New("not eligible for Slack approval")

// hookInput is the subset of PermissionRequest fields shared by Claude Code and Codex.
type hookInput struct {
	SessionID     string          `json:"session_id"`
	TurnID        string          `json:"turn_id"`
	Cwd           string          `json:"cwd"`
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
}

// Action is one live permission request of a provider, as the operator sees it.
type Action struct {
	Provider  string
	SessionID string
	TurnID    string
	Cwd       string
	Command   string
}

// Digest returns the SHA-256 of the fields that identify what would run, so a decision
// audit can name the action without keeping its text.
func (action Action) Digest() string {
	hash := sha256.New()
	for _, part := range []string{action.Provider, action.SessionID, action.TurnID, action.Cwd, action.Command} {
		hash.Write([]byte(part))
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// ParseAction reads a hook input of provider for event and returns its action. It
// returns an error wrapping ErrNotEligible for anything other than a Bash command that
// can be shown in full: another tool, an oversized or invisible-character command, or
// missing session fields.
func ParseAction(provider, event string, raw []byte) (Action, error) {
	if provider != ProviderClaude && provider != ProviderCodex {
		return Action{}, fmt.Errorf("%w: unknown provider", ErrNotEligible)
	}
	if len(raw) > MaxHookInputBytes || !utf8.Valid(raw) {
		return Action{}, fmt.Errorf("%w: input too large", ErrNotEligible)
	}
	var input hookInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return Action{}, fmt.Errorf("%w: input is not JSON", ErrNotEligible)
	}
	if err := checkEventName(event, input.HookEventName); err != nil {
		return Action{}, err
	}
	if input.ToolName != "Bash" {
		return Action{}, fmt.Errorf("%w: tool %q", ErrNotEligible, input.ToolName)
	}
	if input.SessionID == "" || !filepath.IsAbs(input.Cwd) {
		return Action{}, fmt.Errorf("%w: missing session or working directory", ErrNotEligible)
	}
	// Only the command and its descriptive label are understood. Extra fields
	// can change the sandbox, background execution, or other execution scope.
	var tool struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	if err := decodeStrictJSON(input.ToolInput, &tool); err != nil {
		return Action{}, fmt.Errorf("%w: unsupported Bash input", ErrNotEligible)
	}
	if err := checkDisplayable(tool.Command); err != nil {
		return Action{}, err
	}
	cwd, err := paths.RealPath(input.Cwd, true)
	if err != nil || len(cwd) > MaxCommandBytes || !visiblePath(cwd) {
		return Action{}, fmt.Errorf("%w: working directory cannot be shown in full", ErrNotEligible)
	}

	return Action{
		Provider:  provider,
		SessionID: input.SessionID,
		TurnID:    input.TurnID,
		Cwd:       cwd,
		Command:   tool.Command,
	}, nil
}

// checkEventName limits approval to synchronous permission requests.
func checkEventName(event, name string) error {
	if event == EventPermission && name == "PermissionRequest" {
		return nil
	}
	return fmt.Errorf("%w: event %q", ErrNotEligible, name)
}

// visiblePath rejects controls and formatting characters in the displayed scope.
func visiblePath(path string) bool {
	if !utf8.ValidString(path) {
		return false
	}
	for _, character := range path {
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) || character == '\uFFFD' {
			return false
		}
	}
	return true
}

// checkDisplayable accepts a command that the card can show exactly: valid UTF-8, not
// empty, within MaxCommandBytes, and without control or format characters other than
// tab and newline. Format characters include bidirectional overrides and zero-width
// characters, which can make the text shown differ from the text that runs.
func checkDisplayable(command string) error {
	if command == "" || len(command) > MaxCommandBytes || !utf8.ValidString(command) {
		return fmt.Errorf("%w: command cannot be shown in full", ErrNotEligible)
	}
	for _, character := range command {
		if character == '\n' || character == '\t' {
			continue
		}
		if unicode.IsControl(character) || unicode.Is(unicode.Cf, character) || character == '\uFFFD' {
			return fmt.Errorf("%w: command has hidden characters", ErrNotEligible)
		}
	}
	return nil
}

// HookOutput returns the stdout line that tells Claude Code or Codex to allow or deny
// the waiting PermissionRequest. Both providers read the same shape.
func HookOutput(behavior, message string) []byte {
	type decision struct {
		Behavior string `json:"behavior"`
		Message  string `json:"message,omitempty"`
	}
	type specific struct {
		HookEventName string   `json:"hookEventName"`
		Decision      decision `json:"decision"`
	}
	type output struct {
		HookSpecificOutput specific `json:"hookSpecificOutput"`
	}
	line, err := json.Marshal(output{specific{"PermissionRequest", decision{behavior, message}}})
	if err != nil {
		panic(err) // Marshal of these fixed types cannot fail.
	}
	return append(line, '\n')
}
