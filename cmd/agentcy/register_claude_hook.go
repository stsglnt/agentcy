package main

// This file implements `agentcy register-claude-hook`, which adds the `agentcy
// claude-hook` PreToolUse hook to the Claude Code user settings. It also holds the merge
// that `register-codex-hook` shares: it keeps every other key and hook in the file,
// replaces an entry that an older agentcy path wrote, and refuses a file it cannot read as
// JSON. Like `register-zcode`, it edits a symbolically linked file through the link,
// wherever the link points, and names both paths.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/witseko/agentcy/internal/wire"
)

// Usage lines of the PreToolUse hook registration subcommands.
const (
	registerClaudeHookUsage = "usage: agentcy register-claude-hook"
	registerCodexHookUsage  = "usage: agentcy register-codex-hook"
)

// Configuration locations and subcommands for Claude Code and Codex hooks.
const (
	claudeConfigVariable = "CLAUDE_CONFIG_DIR"
	claudeSettingsFile   = "settings.json"
	claudeSettingsLabel  = "Claude Code settings"
	claudeHookArgument   = "claude-hook"

	codexHomeVariable = "CODEX_HOME"
	codexHooksFile    = "hooks.json"
	codexHookArgument = "codex-hook"
)

// hookTimeoutSeconds is the timeout of the registered hooks, in seconds, which the host
// applies to each hook run.
const hookTimeoutSeconds = 10

// preToolUseHookTarget describes where a register command puts its PreToolUse hook entry
// and what the entry holds.
type preToolUseHookTarget struct {
	// command names the register subcommand in errors, such as "register-claude-hook".
	command string
	// usage is the usage line of the register subcommand.
	usage string
	// host names the host in errors, such as "Claude Code".
	host string
	// label names the hook file in errors.
	label string
	// directoryVariable names the variable that sets the host's configuration directory.
	directoryVariable string
	// defaultDirectory is the configuration directory under HOME when the variable is unset.
	defaultDirectory string
	// file is the hook file inside the configuration directory.
	file string
	// argument is the agentcy subcommand the entry runs.
	argument string
	// statusMessage is the text the host shows while the hook runs; "" leaves it out.
	statusMessage string
	// trustNote is the trailing sentence explaining how the host enables the hook.
	trustNote string
}

// claudeHookTarget returns the Claude Code target of `register-claude-hook`.
func claudeHookTarget() preToolUseHookTarget {
	return preToolUseHookTarget{
		command: "register-claude-hook", usage: registerClaudeHookUsage,
		host: "Claude Code", label: claudeSettingsLabel, directoryVariable: claudeConfigVariable,
		defaultDirectory: ".claude", file: claudeSettingsFile, argument: claudeHookArgument,
		trustNote: "Hooks run only in folders where you accepted the workspace trust dialog.",
	}
}

// codexHookTarget returns the Codex target of `register-codex-hook`.
func codexHookTarget() preToolUseHookTarget {
	return preToolUseHookTarget{
		command: "register-codex-hook", usage: registerCodexHookUsage,
		host: "Codex", label: "Codex hooks file", directoryVariable: codexHomeVariable,
		defaultDirectory: ".codex", file: codexHooksFile, argument: codexHookArgument,
		statusMessage: "Checking for heavy commands",
		trustNote:     "Codex skips the hook until you review and trust it with /hooks.",
	}
}

// runRegisterClaudeHook is `agentcy register-claude-hook`.
func runRegisterClaudeHook(arguments []string) int {
	return runRegisterPreToolUseHook(claudeHookTarget(), arguments)
}

// runRegisterCodexHook is `agentcy register-codex-hook`.
func runRegisterCodexHook(arguments []string) int {
	return runRegisterPreToolUseHook(codexHookTarget(), arguments)
}

// runRegisterPreToolUseHook runs a PreToolUse hook registration subcommand for target.
func runRegisterPreToolUseHook(target preToolUseHookTarget, arguments []string) int {
	if len(arguments) == 1 && (arguments[0] == "-h" || arguments[0] == "--help") {
		fmt.Println(target.usage)
		return 0
	}
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy %s: error: unrecognized arguments: %s\n", target.usage, target.command, strings.Join(arguments, " "))
		return exitUsage
	}
	executable := ownExecutable()
	if executable == "" {
		return fail(errors.New("Cannot find the path of this agentcy"))
	}
	message, err := registerPreToolUseMessage(target, os.Getenv, executable)
	if err != nil {
		return fail(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, message); err != nil {
		return fail(err)
	}
	return 0
}

// registerClaudeHook puts the hook entry for executable into the Claude Code user settings
// and returns the line to print. lookupEnv reads the environment.
func registerClaudeHook(lookupEnv func(string) string, executable string) (string, error) {
	return registerPreToolUseMessage(claudeHookTarget(), lookupEnv, executable)
}

// registerCodexHook puts the hook entry for executable into the Codex user hook file and
// returns the line to print. lookupEnv reads the environment.
func registerCodexHook(lookupEnv func(string) string, executable string) (string, error) {
	return registerPreToolUseMessage(codexHookTarget(), lookupEnv, executable)
}

// registerPreToolUseMessage puts the hook entry of target into its file and returns the
// user-facing summary line.
func registerPreToolUseMessage(target preToolUseHookTarget, lookupEnv func(string) string, executable string) (string, error) {
	shown, changed, err := registerPreToolUseHook(target, lookupEnv, executable)
	if err != nil {
		return "", err
	}
	if !changed {
		return fmt.Sprintf("The agentcy hook is already in %s. %s", shown, target.trustNote), nil
	}
	return fmt.Sprintf("Added the agentcy hook to %s. %s", shown, target.trustNote), nil
}

// registerPreToolUseHook puts the hook entry for executable into the hook file of target.
// It returns the file as the line to print shows it and whether the file changed.
func registerPreToolUseHook(target preToolUseHookTarget, lookupEnv func(string) string, executable string) (string, bool, error) {
	quoted, err := hookExecutable(executable)
	if err != nil {
		return "", false, err
	}
	link, path, err := hookFilePath(target, lookupEnv)
	if err != nil {
		return "", false, err
	}
	settings, err := readConfigObject(path, target.label)
	if err != nil {
		return "", false, err
	}
	before := settings.Compact()
	if err := setPreToolUseHook(settings, target, quoted+" "+target.argument, path); err != nil {
		return "", false, err
	}
	shown := shownPath(path, lookupEnv("HOME"))
	if link != path {
		shown += " (through the link " + shownPath(link, lookupEnv("HOME")) + ")"
	}
	if settings.Compact() == before {
		return shown, false, nil
	}
	if err := replaceConfigFile(path, settings, existingFileMode(path), target.label); err != nil {
		return "", false, err
	}
	return shown, true, nil
}

// hookFilePath returns the path of the hook file of target and the file to edit, which
// differs when the hook file is a symbolic link. It creates the configuration directory,
// private to the user, when the host has not written one yet.
func hookFilePath(target preToolUseHookTarget, lookupEnv func(string) string) (string, string, error) {
	directory, home := lookupEnv(target.directoryVariable), lookupEnv("HOME")
	if directory == "" && home == "" {
		return "", "", fmt.Errorf("Cannot find the %s: neither %s nor HOME is set", target.label, target.directoryVariable)
	}
	if directory == "" {
		directory = filepath.Join(home, target.defaultDirectory)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", "", fmt.Errorf("Cannot create the %s configuration directory: %w", target.host, err)
	}
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", "", fmt.Errorf("Cannot find the %s configuration directory: %w", target.host, err)
	}
	link := filepath.Join(directory, target.file)
	path, err := resolveConfigLink(link, directory)
	return link, path, err
}

// existingFileMode returns the permission bits of the file at path, or 0600 when it does
// not exist yet.
func existingFileMode(path string) fs.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0o600
	}
	return info.Mode().Perm()
}

// setPreToolUseHook puts the hook entry of target that runs command into settings, in
// place. It refuses settings whose hooks or hooks.PreToolUse value has a type the host
// does not accept.
func setPreToolUseHook(settings wire.Value, target preToolUseHookTarget, command, path string) error {
	hooks, found := settings.Get("hooks")
	if found && hooks.Kind != wire.Object {
		return fmt.Errorf("The hooks value in the %s %s is not an object; edit it by hand", target.label, path)
	}
	if !found {
		hooks = wire.NewObject()
		settings.Set("hooks", hooks)
	}
	groups, found := hooks.Get("PreToolUse")
	if found && groups.Kind != wire.Array {
		return fmt.Errorf("The hooks.PreToolUse value in the %s %s is not a list; edit it by hand", target.label, path)
	}
	entry := hookEntry(target, command)
	items, placed := replaceAgentcyHooks(groups.Items, entry, target.argument)
	if !placed {
		group := wire.NewObject()
		group.Set("matcher", wire.TextValue("Bash"))
		group.Set("hooks", wire.ListValue([]wire.Value{entry}))
		items = append(items, group)
	}
	hooks.Set("PreToolUse", wire.ListValue(items))
	return nil
}

// hookEntry returns the hook entry of target in the form Claude Code and Codex document.
func hookEntry(target preToolUseHookTarget, command string) wire.Value {
	entry := wire.NewObject()
	entry.Set("type", wire.TextValue("command"))
	entry.Set("command", wire.TextValue(command))
	entry.Set("timeout", wire.IntValue(hookTimeoutSeconds))
	if target.statusMessage != "" {
		entry.Set("statusMessage", wire.TextValue(target.statusMessage))
	}
	return entry
}

// replaceAgentcyHooks puts entry in place of the first agentcy hook of a Bash group and
// removes every other agentcy hook that runs argument. A group left empty by a removal is
// dropped. The second result tells whether entry was placed.
func replaceAgentcyHooks(groups []wire.Value, entry wire.Value, argument string) ([]wire.Value, bool) {
	kept := make([]wire.Value, 0, len(groups))
	placed := false
	for _, group := range groups {
		keep, placedHere := updateHookGroup(group, entry, argument, !placed)
		placed = placed || placedHere
		if keep {
			kept = append(kept, group)
		}
	}
	return kept, placed
}

// updateHookGroup replaces or removes the agentcy hooks that run argument in one matcher
// group, in place. mayPlace allows it to put entry in place of the first one when the
// group matches Bash. It reports whether to keep the group and whether it placed entry.
func updateHookGroup(group, entry wire.Value, argument string, mayPlace bool) (bool, bool) {
	list, found := group.Get("hooks")
	if !found || list.Kind != wire.Array {
		return true, false
	}
	matcher, _ := group.Get("matcher")
	canPlace := mayPlace && matcher.Kind == wire.String && matcher.Text == "Bash"
	kept := make([]wire.Value, 0, len(list.Items))
	placed, removed := false, false
	for _, hook := range list.Items {
		switch {
		case !isAgentcyHook(hook, argument):
			kept = append(kept, hook)
		case canPlace && !placed:
			kept = append(kept, entry)
			placed = true
		default:
			removed = true
		}
	}
	if removed && len(kept) == 0 {
		return false, false
	}
	group.Set("hooks", wire.ListValue(kept))
	return true, placed
}

// isAgentcyHook reports whether hook runs `agentcy <argument>` from any path.
func isAgentcyHook(hook wire.Value, argument string) bool {
	command, _ := hook.Get("command")
	if command.Kind != wire.String {
		return false
	}
	program, found := strings.CutSuffix(command.Text, " "+argument)
	if !found {
		return false
	}
	return strings.HasPrefix(filepath.Base(strings.Trim(program, "'")), "agentcy")
}
