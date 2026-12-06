package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/witseko/agentcy/internal/hostusage"
	"github.com/witseko/agentcy/internal/paths"
)

const (
	cursorHookUsage     = "usage: agentcy cursor-hook before|after|stop|shell"
	registerCursorUsage = "usage: agentcy register-cursor"
	// cursorHookShell is the phase of Cursor's beforeShellExecution hook.
	cursorHookShell = "shell"
)

// runCursorHook handles one Cursor hook payload from standard input.
func runCursorHook(arguments []string) int {
	if len(arguments) != 1 || !cursorHookPhase(arguments[0]) {
		fmt.Fprintf(os.Stderr, "%s\n", cursorHookUsage)
		return exitUsage
	}
	if arguments[0] == cursorHookShell {
		return runCursorShellHook(os.Stdin, os.Stdout, hookRunCommand(ownExecutable()))
	}
	if _, err := os.Stdout.Write(hostusage.HandleCursorHook(os.Environ(), os.Stdin, arguments[0])); err != nil {
		return fail(err)
	}
	return 0
}

// cursorHookPhase reports whether phase is one this command serves.
func cursorHookPhase(phase string) bool {
	switch phase {
	case hostusage.CursorHookBefore, hostusage.CursorHookAfter, hostusage.CursorHookStop, cursorHookShell:
		return true
	default:
		return false
	}
}

// runRegisterCursor writes the project MCP entry and the user-level usage hook.
func runRegisterCursor(arguments []string) int {
	if len(arguments) > 0 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy register-cursor: error: unrecognized arguments: %s\n", registerCursorUsage, strings.Join(arguments, " "))
		return exitUsage
	}
	project, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	project, err = paths.RealPath(project, true)
	if err != nil {
		return fail(err)
	}
	executable, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	executable, err = paths.RealPath(executable, true)
	if err != nil {
		return fail(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	cursorDir := filepath.Join(home, ".cursor")
	if err := registerCursor(project, cursorDir, executable); err != nil {
		return fail(err)
	}
	fmt.Printf("Registered Cursor for %s.\nRestart Cursor. The usage and shell hooks are in %s.\n", project, filepath.Join(cursorDir, "hooks.json"))
	return 0
}

// registerCursor merges the agentcy MCP server into the project's .cursor/mcp.json and
// the usage and shell hooks into the Cursor config directory's hooks.json.
func registerCursor(projectDir, cursorDir, executable string) error {
	events, err := cursorHookCommands(executable)
	if err != nil {
		return err
	}
	mcpPath := filepath.Join(projectDir, ".cursor", "mcp.json")
	if err := mergePrivateJSON(mcpPath, func(existing []byte) ([]byte, error) {
		return mergeCursorMCP(existing, executable)
	}); err != nil {
		return err
	}
	return mergePrivateJSON(filepath.Join(cursorDir, "hooks.json"), func(existing []byte) ([]byte, error) {
		return mergeCursorHooks(existing, events)
	})
}

// cursorHookEvent is one hook registration: the Cursor event name and the command.
type cursorHookEvent struct {
	name    string
	command string
}

// cursorHookCommands returns the hook commands for executable: the three usage hooks and
// the shell hook that catches heavy commands not run behind `agentcy run`.
func cursorHookCommands(executable string) ([]cursorHookEvent, error) {
	quoted, err := hookExecutable(executable)
	if err != nil {
		return nil, err
	}
	phases := []struct {
		event string
		phase string
	}{
		{"beforeMCPExecution", hostusage.CursorHookBefore},
		{"afterMCPExecution", hostusage.CursorHookAfter},
		{"stop", hostusage.CursorHookStop},
		{"beforeShellExecution", cursorHookShell},
	}
	events := make([]cursorHookEvent, 0, len(phases))
	for _, phase := range phases {
		events = append(events, cursorHookEvent{
			name: phase.event, command: quoted + " cursor-hook " + phase.phase,
		})
	}
	return events, nil
}

// hookExecutable returns executable as the first word of a hook command that a host runs
// through a shell, quoted by paths.ShellQuotedExecutable, or an error when that function
// refuses it.
func hookExecutable(executable string) (string, error) {
	quoted, ok := paths.ShellQuotedExecutable(executable)
	if !ok {
		return "", errors.New("the agentcy path cannot be used as a hook command")
	}
	return quoted, nil
}

// mergeCursorMCP sets mcpServers.agentcy to executable and keeps every other entry.
func mergeCursorMCP(existing []byte, executable string) ([]byte, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		existing = []byte(`{"mcpServers":{}}`)
	}
	root, err := rawObject(existing, "the Cursor MCP file could not be parsed")
	if err != nil {
		return nil, err
	}
	servers, err := rawObjectField(root, "mcpServers", "the Cursor MCP file could not be parsed")
	if err != nil {
		return nil, err
	}
	entry, err := json.Marshal(map[string]string{"command": executable})
	if err != nil {
		return nil, err
	}
	servers["agentcy"] = entry
	return putRawField(root, "mcpServers", servers)
}

// mergeCursorHooks adds each event command once and keeps every other hook.
func mergeCursorHooks(existing []byte, events []cursorHookEvent) ([]byte, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		existing = []byte(`{"version":1,"hooks":{}}`)
	}
	root, err := rawObject(existing, "the Cursor hooks file could not be parsed")
	if err != nil {
		return nil, err
	}
	hooks, err := rawHooks(root)
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		if hookCommandPresent(hooks[event.name], event.command) {
			continue
		}
		entry, err := json.Marshal(map[string]string{"command": event.command})
		if err != nil {
			return nil, err
		}
		hooks[event.name] = append(hooks[event.name], entry)
	}
	encoded, err := json.Marshal(hooks)
	if err != nil {
		return nil, err
	}
	root["hooks"] = encoded
	if _, ok := root["version"]; !ok {
		root["version"] = []byte("1")
	}
	return marshalIndent(root)
}

// rawObject parses a JSON object. message is the error a user sees.
func rawObject(content []byte, message string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(content, &object) != nil || object == nil {
		return nil, errors.New(message)
	}
	return object, nil
}

// rawObjectField returns the object at key, or an empty one when the key is absent.
func rawObjectField(root map[string]json.RawMessage, key, message string) (map[string]json.RawMessage, error) {
	raw, ok := root[key]
	if !ok || len(bytes.TrimSpace(raw)) == 0 || string(raw) == "null" {
		return map[string]json.RawMessage{}, nil
	}
	return rawObject(raw, message)
}

// rawHooks returns the hooks object as event name to a list of raw hook entries.
func rawHooks(root map[string]json.RawMessage) (map[string][]json.RawMessage, error) {
	raw, ok := root["hooks"]
	if !ok || len(bytes.TrimSpace(raw)) == 0 || string(raw) == "null" {
		return map[string][]json.RawMessage{}, nil
	}
	var hooks map[string][]json.RawMessage
	if json.Unmarshal(raw, &hooks) != nil || hooks == nil {
		return nil, errors.New("the Cursor hooks file could not be parsed")
	}
	return hooks, nil
}

// hookCommandPresent reports whether entries already contain command.
func hookCommandPresent(entries []json.RawMessage, command string) bool {
	for _, entry := range entries {
		var fields struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(entry, &fields) == nil && fields.Command == command {
			return true
		}
	}
	return false
}

// putRawField stores object at key and returns the indented root.
func putRawField(root map[string]json.RawMessage, key string, object map[string]json.RawMessage) ([]byte, error) {
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, err
	}
	root[key] = encoded
	return marshalIndent(root)
}

// marshalIndent returns content indented the way Cursor's own examples are.
func marshalIndent(value any) ([]byte, error) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

// mergePrivateJSON reads path, passes its contents to merge, and writes the result.
// A missing file is an empty document. An existing file that is not a regular file is
// left untouched.
func mergePrivateJSON(path string, merge func([]byte) ([]byte, error)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
	}
	updated, err := merge(existing)
	if err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, updated, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// cursorShellInput is the part of a beforeShellExecution payload the shell hook reads.
type cursorShellInput struct {
	Command string `json:"command"`
}

// cursorShellAnswer is the answer of the shell hook. Unverified: these field names come
// from memory and were not checked against Cursor's hook documentation as of 2026-12-06.
// The allow answer is byte for byte what the beforeMCPExecution hook writes for a call it
// lets through, so both hooks follow the existing register-cursor format.
type cursorShellAnswer struct {
	Permission   string `json:"permission"`
	UserMessage  string `json:"user_message,omitempty"`
	AgentMessage string `json:"agent_message,omitempty"`
}

// runCursorShellHook reads one beforeShellExecution payload from stdin and answers deny
// on stdout when the command is heavy and does not run behind runCommand. Any other
// input, and any error, gives allow. It always returns 0.
func runCursorShellHook(stdin io.Reader, stdout io.Writer, runCommand string) int {
	encoded, err := json.Marshal(cursorShellDecision(stdin, runCommand))
	if err != nil {
		encoded = []byte(`{"permission":"allow"}`)
	}
	// A failed write leaves Cursor without an answer; nothing else can be done here.
	_, _ = stdout.Write(append(encoded, '\n'))
	return 0
}

// cursorShellDecision returns deny with the wrapped form for a heavy command, and allow
// for anything else, a payload it cannot read included.
func cursorShellDecision(stdin io.Reader, runCommand string) cursorShellAnswer {
	allow := cursorShellAnswer{Permission: "allow"}
	content, ok := readHookInput(stdin)
	if !ok || runCommand == "" {
		return allow
	}
	var input cursorShellInput
	if json.Unmarshal(content, &input) != nil {
		return allow
	}
	reason, heavy := heavyReason(input.Command, runCommand)
	if !heavy {
		return allow
	}
	return cursorShellAnswer{
		Permission:   "deny",
		UserMessage:  "agentcy: run heavy commands behind agentcy run so agents share the cores.",
		AgentMessage: reason,
	}
}
