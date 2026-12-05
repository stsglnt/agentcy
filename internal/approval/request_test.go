package approval

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseActionReadsABashPermissionRequest(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	input := hookInputJSON("PermissionRequest", "session-1", project+"/", "touch marker.txt")
	action, err := ParseAction(ProviderCodex, EventPermission, input)
	if err != nil {
		t.Fatal(err)
	}
	want := Action{Provider: ProviderCodex, SessionID: "session-1", TurnID: "turn-1", Cwd: project, Command: "touch marker.txt"}
	if action != want {
		t.Fatalf("got %+v, want %+v", action, want)
	}
	other := action
	other.SessionID = "session-2"
	if other.Digest() == action.Digest() {
		t.Fatal("the same command in another session has the same digest")
	}
}

func TestParseActionRejectsWhatCannotBeShownInFull(t *testing.T) {
	cases := map[string]json.RawMessage{
		"another tool":       []byte(`{"session_id":"s","cwd":"/p","hook_event_name":"PermissionRequest","tool_name":"Write","tool_input":{"file_path":"x"}}`),
		"another event":      hookInputJSON("PreToolUse", "s", "/p", "ls"),
		"a relative folder":  hookInputJSON("PermissionRequest", "s", "p", "ls"),
		"no session":         hookInputJSON("PermissionRequest", "", "/p", "ls"),
		"an empty command":   hookInputJSON("PermissionRequest", "s", "/p", ""),
		"a long command":     hookInputJSON("PermissionRequest", "s", "/p", strings.Repeat("a", MaxCommandBytes+1)),
		"a zero width space": hookInputJSON("PermissionRequest", "s", "/p", "rm​ -rf x"),
		"an escape sequence": hookInputJSON("PermissionRequest", "s", "/p", "echo \x1b[2Jhi"),
		"not JSON":           []byte("command"),
	}
	for name, input := range cases {
		if _, err := ParseAction(ProviderClaude, EventPermission, input); !errors.Is(err, ErrNotEligible) {
			t.Errorf("%s: got %v, want ErrNotEligible", name, err)
		}
	}
	multiline := hookInputJSON("PermissionRequest", "s", t.TempDir(), "cd sub &&\n\tmake")
	if _, err := ParseAction(ProviderClaude, EventPermission, multiline); err != nil {
		t.Fatalf("a multi-line command was refused: %v", err)
	}
}

func TestHookOutputMatchesTheProviderSchema(t *testing.T) {
	var output struct {
		HookSpecificOutput struct {
			HookEventName string `json:"hookEventName"`
			Decision      struct {
				Behavior string `json:"behavior"`
				Message  string `json:"message"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	line := HookOutput(DecisionDeny, "no")
	if err := json.Unmarshal(line, &output); err != nil {
		t.Fatal(err)
	}
	if output.HookSpecificOutput.HookEventName != "PermissionRequest" || output.HookSpecificOutput.Decision.Behavior != "deny" ||
		output.HookSpecificOutput.Decision.Message != "no" {
		t.Fatalf("unexpected output %s", line)
	}
	if strings.Contains(string(HookOutput(DecisionAllow, "")), "message") {
		t.Fatal("allow carries a message field, which Codex refuses")
	}
}

func TestCardShowsTheCommandAsPlainTextAndKeepsItOutOfNotifications(t *testing.T) {
	record := Record{Ref: "ref", State: StatePending, Project: "/p/app", Host: "h",
		Action: Action{Provider: ProviderClaude, SessionID: "0123456789", Cwd: "/p/app", Command: "echo <!channel> *bold*"}}
	card := RenderCard(record, "mac")
	if strings.Contains(card.Text, "echo") {
		t.Fatal("the notification text holds the command")
	}
	data, _ := json.Marshal(card.Blocks)
	commandBlock := map[string]any{"type": "section", "text": plainText(record.Action.Command)}
	if !reflect.DeepEqual(card.Blocks[2], commandBlock) {
		t.Fatalf("the command is not shown verbatim as plain text: %v", card.Blocks[2])
	}
	if strings.Contains(string(data), `"mrkdwn"`) {
		t.Fatal("the card uses mrkdwn for request fields")
	}
}

func TestActionRejectsUnrepresentedBashScope(t *testing.T) {
	input, err := json.Marshal(map[string]any{
		"session_id": "session", "cwd": t.TempDir(), "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "make test", "run_in_background": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAction(ProviderClaude, EventPermission, input); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("unsupported Bash scope returned %v", err)
	}
}

func TestActionResolvesWorkingDirectoryBeforeEnrollment(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(outside, "child")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(project, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	action, err := ParseAction(ProviderClaude, EventPermission,
		hookInputJSON("PermissionRequest", "session", link+"/..", "make test"))
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Projects: []string{project}}
	if action.Cwd != outside || config.ProjectFor(action.Cwd) != "" {
		t.Fatalf("resolved working directory %q, want unenrolled %q", action.Cwd, outside)
	}
}

func TestAcknowledgedDenialLeavesAppOutcomeUnknown(t *testing.T) {
	status := StatusLine(Record{
		Action:   Action{Provider: ProviderClaude},
		State:    StateDenied,
		Delivery: DeliveryDelivered,
	})
	if !strings.Contains(status, "hook wrote Deny") || !strings.Contains(status, "app outcome is unknown") {
		t.Fatalf("unexpected denial status: %q", status)
	}
}
