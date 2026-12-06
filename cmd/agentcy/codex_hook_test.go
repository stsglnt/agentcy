package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// codexPreToolUse returns a Codex PreToolUse payload with the documented fields.
func codexPreToolUse(toolName, command string) string {
	payload := map[string]any{
		"session_id": "019a", "transcript_path": "/home/user/.codex/sessions/s.jsonl", "cwd": "/home/user/project",
		"hook_event_name": "PreToolUse", "model": "gpt-5-codex", "permission_mode": "default", "turn_id": "t1",
		"tool_name": toolName, "tool_use_id": "call_1", "tool_input": map[string]any{"command": command},
	}
	content, _ := json.Marshal(payload)
	return string(content)
}

func TestCodexHookDeniesAHeavyBashCommand(t *testing.T) {
	var output bytes.Buffer
	if status := handlePreToolUseHook(strings.NewReader(codexPreToolUse("Bash", "cargo test")), &output, testRunCommand); status != 0 {
		t.Fatalf("status %d", status)
	}
	var answer struct {
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(output.Bytes(), &answer); err != nil {
		t.Fatalf("output %q: %v", output.String(), err)
	}
	decision := answer.HookSpecificOutput
	if len(decision) != 3 || decision["hookEventName"] != "PreToolUse" || decision["permissionDecision"] != "deny" {
		t.Fatalf("decision %v", decision)
	}
	if !strings.Contains(decision["permissionDecisionReason"], "`"+testRunCommand+" cargo test`") {
		t.Fatalf("reason %q", decision["permissionDecisionReason"])
	}
}

func TestCodexHookStaysSilentOtherwise(t *testing.T) {
	cases := map[string]string{
		"light command": codexPreToolUse("Bash", "git status"),
		"other tool":    codexPreToolUse("apply_patch", "go test ./..."),
		"malformed":     `{"hook_event_name":"PreToolUse","tool_name":"Bash",`,
	}
	for name, input := range cases {
		var output bytes.Buffer
		if status := handlePreToolUseHook(strings.NewReader(input), &output, testRunCommand); status != 0 || output.Len() != 0 {
			t.Errorf("%s: status %d, output %q", name, status, output.String())
		}
	}
}

func TestCodexHookRefusesArguments(t *testing.T) {
	if status := runCodexHook([]string{"extra"}); status != exitUsage {
		t.Fatalf("status %d", status)
	}
}
