package main

// This file implements `agentcy claude-hook`, a Claude Code PreToolUse hook, and the
// handler it shares with `agentcy codex-hook`: Codex sends the same PreToolUse payload and
// reads the same deny answer. The handler denies a Bash call that starts a heavy command
// outside `agentcy run` and tells the model the wrapped form. It fails open: on any other
// input, or on any error, it prints nothing and exits 0, and the host goes on with its
// normal permission flow.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/witseko/agentcy/internal/paths"
)

// Usage lines of the PreToolUse hook subcommands.
const (
	claudeHookUsage = "usage: agentcy claude-hook"
	codexHookUsage  = "usage: agentcy codex-hook"
)

// preToolUseInput is the part of a PreToolUse payload the hook reads.
type preToolUseInput struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

// preToolUseOutput is the PreToolUse answer that denies a call. The host shows the reason
// to the model.
type preToolUseOutput struct {
	HookSpecificOutput preToolUseDecision `json:"hookSpecificOutput"`
}

// preToolUseDecision is the hook-specific part of preToolUseOutput.
type preToolUseDecision struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// runClaudeHook is `agentcy claude-hook`.
func runClaudeHook(arguments []string) int {
	return runPreToolUseHook("claude-hook", claudeHookUsage, arguments)
}

// runCodexHook is `agentcy codex-hook`.
func runCodexHook(arguments []string) int {
	return runPreToolUseHook("codex-hook", codexHookUsage, arguments)
}

// runPreToolUseHook validates arguments and runs the shared PreToolUse handler.
func runPreToolUseHook(name, usage string, arguments []string) int {
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy %s: error: unrecognized arguments: %s\n", usage, name, strings.Join(arguments, " "))
		return exitUsage
	}
	return handlePreToolUseHook(os.Stdin, os.Stdout, paths.RunCommand(ownExecutable()))
}

// handlePreToolUseHook reads one PreToolUse payload from stdin and writes a deny answer to
// stdout when the payload is a Bash call with a heavy command. runCommand is the wrapper
// command. It always returns 0, so a failure never blocks the call.
func handlePreToolUseHook(stdin io.Reader, stdout io.Writer, runCommand string) int {
	if runCommand == "" {
		return 0
	}
	content, ok := readHookInput(stdin)
	if !ok {
		return 0
	}
	var input preToolUseInput
	if json.Unmarshal(content, &input) != nil || input.HookEventName != "PreToolUse" || input.ToolName != "Bash" {
		return 0
	}
	reason, heavy := heavyReason(input.ToolInput.Command, runCommand)
	if !heavy {
		return 0
	}
	answer, err := json.Marshal(preToolUseOutput{HookSpecificOutput: preToolUseDecision{
		HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: reason,
	}})
	if err != nil {
		return 0
	}
	// A failed write leaves no answer, which lets the call through: the fail-open rule.
	_, _ = stdout.Write(append(answer, '\n'))
	return 0
}
