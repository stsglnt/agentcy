package main

// This file implements `agentcy codex-hook`, a Codex PreToolUse hook. Codex sends the
// same payload as Claude Code and reads the same deny answer, so it uses the handler of
// `agentcy claude-hook`. Codex skips the hook until the user reviews and trusts it with
// /hooks.

import (
	"fmt"
	"os"
	"strings"
)

// codexHookUsage is the usage line of `agentcy codex-hook`.
const codexHookUsage = "usage: agentcy codex-hook"

// runCodexHook is `agentcy codex-hook`.
func runCodexHook(arguments []string) int {
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy codex-hook: error: unrecognized arguments: %s\n", codexHookUsage, strings.Join(arguments, " "))
		return exitUsage
	}
	return handlePreToolUseHook(os.Stdin, os.Stdout, hookRunCommand(ownExecutable()))
}
