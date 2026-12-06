package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestClaudeHookDeniesAHeavyBashCommand(t *testing.T) {
	input := `{"session_id":"abc123","cwd":"/home/user/project","permission_mode":"default","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"npm test","description":"Run test suite","timeout":120000,"run_in_background":false},"tool_use_id":"toolu_01"}`
	var output bytes.Buffer
	if status := handlePreToolUseHook(strings.NewReader(input), &output, testRunCommand); status != 0 {
		t.Fatalf("status %d", status)
	}
	var answer struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(output.Bytes(), &answer); err != nil {
		t.Fatalf("output %q: %v", output.String(), err)
	}
	decision := answer.HookSpecificOutput
	if decision.HookEventName != "PreToolUse" || decision.PermissionDecision != "deny" {
		t.Fatalf("decision %+v", decision)
	}
	if !strings.Contains(decision.PermissionDecisionReason, "`"+testRunCommand+" npm test`") {
		t.Fatalf("reason %q", decision.PermissionDecisionReason)
	}
}

func TestClaudeHookStaysSilentOtherwise(t *testing.T) {
	cases := map[string]string{
		"light command":   `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`,
		"wrapped command": `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"/opt/agentcy/bin/agentcy run -- go test ./..."}}`,
		"other tool":      `{"hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"command":"go test ./..."}}`,
		"other event":     `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"go test ./..."}}`,
		"malformed":       `{"hook_event_name":"PreToolUse",`,
		"wrong types":     `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":42}}`,
		"empty":           ``,
		"too large":       `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"go test ` + strings.Repeat("x", maxHookInputBytes) + `"}}`,
	}
	for name, input := range cases {
		var output bytes.Buffer
		if status := handlePreToolUseHook(strings.NewReader(input), &output, testRunCommand); status != 0 || output.Len() != 0 {
			t.Errorf("%s: status %d, output %q", name, status, output.String())
		}
	}
}

func TestClaudeHookStaysSilentWithoutARunCommand(t *testing.T) {
	input := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"go test ./..."}}`
	var output bytes.Buffer
	if status := handlePreToolUseHook(strings.NewReader(input), &output, ""); status != 0 || output.Len() != 0 {
		t.Fatalf("status %d, output %q", status, output.String())
	}
}
