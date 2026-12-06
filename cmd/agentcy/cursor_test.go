package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/hostusage"
)

func TestRegisterCursorMergesAndDoesNotDuplicate(t *testing.T) {
	project := t.TempDir()
	cursorDir := t.TempDir()
	executable := filepath.Join(t.TempDir(), "agentcy")
	mcp := filepath.Join(project, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(mcp), 0o700); err != nil {
		t.Fatal(err)
	}
	original := []byte("{\n  \"mcpServers\": {\n    \"other\": {\"command\": \"other\"}\n  }\n}\n")
	if err := os.WriteFile(mcp, original, 0o600); err != nil {
		t.Fatal(err)
	}
	hooksPath := filepath.Join(cursorDir, "hooks.json")
	if err := os.WriteFile(hooksPath, []byte("{\n  \"version\": 1,\n  \"hooks\": {\n    \"stop\": [{\"command\": \"./audit.sh\"}]\n  }\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := registerCursor(project, cursorDir, executable); err != nil {
		t.Fatal(err)
	}
	if err := registerCursor(project, cursorDir, executable); err != nil {
		t.Fatal(err)
	}
	mcpText := readTestFile(t, mcp)
	if !strings.Contains(mcpText, `"other"`) || strings.Count(mcpText, executable) != 1 {
		t.Fatalf("mcp.json lost a server or duplicated agentcy: %s", mcpText)
	}
	if strings.Contains(mcpText, "--workspace") {
		t.Fatalf("mcp.json passes a folder: %s", mcpText)
	}
	hooksText := readTestFile(t, hooksPath)
	if !strings.Contains(hooksText, `"./audit.sh"`) {
		t.Fatalf("hooks.json lost an existing hook: %s", hooksText)
	}
	for _, phase := range []string{"before", "after", "stop"} {
		command := executable + " cursor-hook " + phase
		if strings.Count(hooksText, command) != 1 {
			t.Fatalf("hooks.json has %d copies of %s: %s", strings.Count(hooksText, command), command, hooksText)
		}
	}
}

func TestRegisterCursorLeavesAnInvalidFile(t *testing.T) {
	project := t.TempDir()
	cursorDir := t.TempDir()
	executable := filepath.Join(t.TempDir(), "agentcy")
	mcp := filepath.Join(project, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(mcp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcp, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := registerCursor(project, cursorDir, executable); err == nil {
		t.Fatal("an invalid MCP file was overwritten")
	}
	if readTestFile(t, mcp) != "{" {
		t.Fatal("an invalid MCP file was changed")
	}
}

func TestCursorHookCommandQuotesAPathWithSpaces(t *testing.T) {
	events, err := cursorHookCommands("/opt/My Agents/agentcy")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].command != "'/opt/My Agents/agentcy' cursor-hook before" {
		t.Fatalf("commands %+v", events)
	}
	if _, err := cursorHookCommands("/tmp/agent'cy"); err == nil {
		t.Fatal("a path with a quote was accepted")
	}
}

func TestMergeCursorMCPReplacesTheAgentcyEntry(t *testing.T) {
	updated, err := mergeCursorMCP([]byte(`{"mcpServers":{"agentcy":{"command":"/old","args":["--workspace","/proj"]}}}`), "/new/agentcy")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(updated, &parsed); err != nil {
		t.Fatal(err)
	}
	entry := parsed.MCPServers["agentcy"]
	if entry.Command != "/new/agentcy" || len(entry.Args) != 0 {
		t.Fatalf("agentcy entry %+v", entry)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestRegisterCursorAddsTheShellHookAndKeepsTheOthers(t *testing.T) {
	project := t.TempDir()
	cursorDir := t.TempDir()
	executable := filepath.Join(t.TempDir(), "agentcy")
	if err := registerCursor(project, cursorDir, executable); err != nil {
		t.Fatal(err)
	}
	if err := registerCursor(project, cursorDir, executable); err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Hooks map[string][]struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(readTestFile(t, filepath.Join(cursorDir, "hooks.json"))), &parsed); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{
		"beforeMCPExecution":   executable + " cursor-hook before",
		"afterMCPExecution":    executable + " cursor-hook after",
		"stop":                 executable + " cursor-hook stop",
		"beforeShellExecution": executable + " cursor-hook shell",
	}
	for event, command := range expected {
		entries := parsed.Hooks[event]
		if len(entries) != 1 || entries[0].Command != command {
			t.Errorf("%s: %+v", event, entries)
		}
	}
}

func TestCursorShellHookDeniesAHeavyCommand(t *testing.T) {
	input := `{"command":"go test ./...","cwd":"/home/user/project","conversation_id":"c1"}`
	var output bytes.Buffer
	if status := runCursorShellHook(strings.NewReader(input), &output, testRunCommand); status != 0 {
		t.Fatalf("status %d", status)
	}
	var answer struct {
		Permission   string `json:"permission"`
		UserMessage  string `json:"user_message"`
		AgentMessage string `json:"agent_message"`
	}
	if err := json.Unmarshal(output.Bytes(), &answer); err != nil {
		t.Fatalf("output %q: %v", output.String(), err)
	}
	if answer.Permission != "deny" || answer.UserMessage == "" || !strings.Contains(answer.AgentMessage, "`"+testRunCommand+" go test ./...`") {
		t.Fatalf("answer %+v", answer)
	}
}

func TestCursorShellHookAllowsEverythingElse(t *testing.T) {
	cases := map[string]string{
		"light command":   `{"command":"ls -la","cwd":"/tmp"}`,
		"wrapped command": `{"command":"/opt/agentcy/bin/agentcy run -- go test ./..."}`,
		"no command":      `{"cwd":"/tmp"}`,
		"unknown fields":  `{"shell":"zsh","argv":["go","test"]}`,
		"wrong types":     `{"command":["go","test"]}`,
		"malformed":       `{"command":`,
		"empty":           ``,
	}
	for name, input := range cases {
		var output bytes.Buffer
		if status := runCursorShellHook(strings.NewReader(input), &output, testRunCommand); status != 0 || output.String() != "{\"permission\":\"allow\"}\n" {
			t.Errorf("%s: status %d, output %q", name, status, output.String())
		}
	}
}

func TestCursorShellHookAllowsWithTheBytesOfTheMCPHook(t *testing.T) {
	expected := hostusage.HandleCursorHook(nil, strings.NewReader(""), hostusage.CursorHookBefore)
	var output bytes.Buffer
	runCursorShellHook(strings.NewReader(`{"command":"ls"}`), &output, testRunCommand)
	if output.String() != string(expected) {
		t.Fatalf("shell hook allow %q, MCP hook allow %q", output.String(), expected)
	}
}
