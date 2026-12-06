package main

// This file implements `agentcy register-codex-hook`, which adds the `agentcy codex-hook`
// PreToolUse hook to the Codex user hook file with the merge of `register-claude-hook`.

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// registerCodexHookUsage is the usage line of `agentcy register-codex-hook`.
const registerCodexHookUsage = "usage: agentcy register-codex-hook"

// codexHomeVariable names the Codex configuration directory when it is set.
const codexHomeVariable = "CODEX_HOME"

// codexHooksFile is the user hook file inside the Codex configuration directory.
const codexHooksFile = "hooks.json"

// codexHookArgument is the subcommand the Codex hook entry runs.
const codexHookArgument = "codex-hook"

// codexHookTarget returns the Codex target of `register-codex-hook`.
func codexHookTarget() preToolUseHookTarget {
	return preToolUseHookTarget{
		host: "Codex", label: "Codex hooks file", directoryVariable: codexHomeVariable,
		defaultDirectory: ".codex", file: codexHooksFile, argument: codexHookArgument,
		statusMessage: "Checking for heavy commands",
	}
}

// runRegisterCodexHook is `agentcy register-codex-hook`.
func runRegisterCodexHook(arguments []string) int {
	if len(arguments) == 1 && (arguments[0] == "-h" || arguments[0] == "--help") {
		fmt.Println(registerCodexHookUsage)
		return 0
	}
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy register-codex-hook: error: unrecognized arguments: %s\n", registerCodexHookUsage, strings.Join(arguments, " "))
		return exitUsage
	}
	executable := ownExecutable()
	if executable == "" {
		return fail(errors.New("Cannot find the path of this agentcy"))
	}
	message, err := registerCodexHook(os.Getenv, executable)
	if err != nil {
		return fail(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, message); err != nil {
		return fail(err)
	}
	return 0
}

// registerCodexHook puts the hook entry for executable into the Codex user hook file and
// returns the line to print. lookupEnv reads the environment.
func registerCodexHook(lookupEnv func(string) string, executable string) (string, error) {
	shown, changed, err := registerPreToolUseHook(codexHookTarget(), lookupEnv, executable)
	if err != nil {
		return "", err
	}
	if !changed {
		return fmt.Sprintf("The agentcy hook is already in %s. Codex skips the hook until you review and trust it with /hooks.", shown), nil
	}
	return fmt.Sprintf("Added the agentcy hook to %s. Codex skips the hook until you review and trust it with /hooks.", shown), nil
}
