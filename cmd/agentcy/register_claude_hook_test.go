package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testHookExecutable = "/opt/agentcy/bin/agentcy"

// claudeHookFixture is a Claude Code configuration directory under a temporary home.
type claudeHookFixture struct {
	home      string
	configDir string
}

// newClaudeHookFixture returns a fixture whose CLAUDE_CONFIG_DIR is a temporary folder.
func newClaudeHookFixture(t *testing.T) claudeHookFixture {
	t.Helper()
	home := t.TempDir()
	return claudeHookFixture{home: home, configDir: filepath.Join(home, "claude-config")}
}

// lookupEnv is the environment of the fixture.
func (fixture claudeHookFixture) lookupEnv(name string) string {
	switch name {
	case "HOME":
		return fixture.home
	case claudeConfigVariable:
		return fixture.configDir
	}
	return ""
}

// settingsPath is the settings file of the fixture.
func (fixture claudeHookFixture) settingsPath() string {
	return filepath.Join(fixture.configDir, claudeSettingsFile)
}

// writeSettings writes content to the settings file with mode.
func (fixture claudeHookFixture) writeSettings(t *testing.T, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(fixture.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.settingsPath(), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	// Other tests in this package set a 077 umask, so set the mode explicitly.
	if err := os.Chmod(fixture.settingsPath(), mode); err != nil {
		t.Fatal(err)
	}
}

// preToolUseCommands returns the commands of the Bash PreToolUse hooks in the settings.
func preToolUseCommands(t *testing.T, content string) []string {
	t.Helper()
	var settings struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
					Timeout int    `json:"timeout"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(content), &settings); err != nil {
		t.Fatalf("settings %q: %v", content, err)
	}
	var commands []string
	for _, group := range settings.Hooks.PreToolUse {
		for _, hook := range group.Hooks {
			commands = append(commands, group.Matcher+": "+hook.Command)
		}
	}
	return commands
}

func TestRegisterClaudeHookCreatesTheSettingsFile(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	message, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, claudeSettingsFile) || !strings.Contains(message, "workspace trust dialog") {
		t.Fatalf("message %q", message)
	}
	content := readTestFile(t, fixture.settingsPath())
	expected := "{\n  \"hooks\": {\n    \"PreToolUse\": [\n      {\n        \"matcher\": \"Bash\",\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"/opt/agentcy/bin/agentcy claude-hook\",\n            \"timeout\": 10\n          }\n        ]\n      }\n    ]\n  }\n}\n"
	if content != expected {
		t.Fatalf("settings\n%s", content)
	}
	info, err := os.Stat(fixture.settingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func TestRegisterClaudeHookTreatsAnEmptyFileAsEmptySettings(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	fixture.writeSettings(t, "", 0o600)
	if _, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	commands := preToolUseCommands(t, readTestFile(t, fixture.settingsPath()))
	if len(commands) != 1 || commands[0] != "Bash: "+testHookExecutable+" claude-hook" {
		t.Fatalf("commands %v", commands)
	}
}

func TestRegisterClaudeHookKeepsEverythingElse(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	original := `{"model":"opus","permissions":{"allow":["Bash(ls:*)"]},"hooks":{"PostToolUse":[{"matcher":"Write","hooks":[{"type":"command","command":"./format.sh"}]}],"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"./audit.sh"}]}]},"statusLine":{"type":"command","command":"x"}}`
	fixture.writeSettings(t, original, 0o640)
	if _, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	content := readTestFile(t, fixture.settingsPath())
	keys := []string{`"model"`, `"permissions"`, `"PostToolUse"`, `"PreToolUse"`, `"statusLine"`}
	last := -1
	for _, key := range keys {
		position := strings.Index(content, key)
		if position <= last {
			t.Fatalf("key %s lost or moved:\n%s", key, content)
		}
		last = position
	}
	commands := preToolUseCommands(t, content)
	if strings.Join(commands, "|") != "Bash: ./audit.sh|Bash: "+testHookExecutable+" claude-hook" {
		t.Fatalf("commands %v", commands)
	}
	if !strings.Contains(content, `"./format.sh"`) || !strings.Contains(content, `"Bash(ls:*)"`) {
		t.Fatalf("lost a setting:\n%s", content)
	}
	info, err := os.Stat(fixture.settingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func TestRegisterClaudeHookIsIdempotent(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	if _, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	first := readTestFile(t, fixture.settingsPath())
	message, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "already") {
		t.Fatalf("message %q", message)
	}
	if second := readTestFile(t, fixture.settingsPath()); second != first {
		t.Fatalf("second run changed the file:\n%s", second)
	}
}

func TestRegisterClaudeHookReplacesAnOlderPath(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	fixture.writeSettings(t, `{"hooks":{"PreToolUse":[
		{"matcher":"Bash","hooks":[{"type":"command","command":"./audit.sh"},{"type":"command","command":"/old/clone/bin/agentcy claude-hook","timeout":10}]},
		{"matcher":"Bash","hooks":[{"type":"command","command":"'/older/My Agents/agentcy' claude-hook"}]}
	]}}`, 0o600)
	if _, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	content := readTestFile(t, fixture.settingsPath())
	commands := preToolUseCommands(t, content)
	if strings.Join(commands, "|") != "Bash: ./audit.sh|Bash: "+testHookExecutable+" claude-hook" {
		t.Fatalf("commands %v\n%s", commands, content)
	}
}

func TestRegisterClaudeHookRefusesSettingsItCannotEdit(t *testing.T) {
	cases := map[string]string{
		"invalid JSON":         `{"hooks":`,
		"not an object":        `[1, 2]`,
		"hooks not an object":  `{"hooks":[]}`,
		"PreToolUse not alist": `{"hooks":{"PreToolUse":{"matcher":"Bash"}}}`,
		"hooks null":           `{"hooks":null}`,
	}
	for name, content := range cases {
		fixture := newClaudeHookFixture(t)
		fixture.writeSettings(t, content, 0o600)
		if _, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable); err == nil {
			t.Errorf("%s: no error", name)
		}
		if readTestFile(t, fixture.settingsPath()) != content {
			t.Errorf("%s: the file changed", name)
		}
	}
}

func TestRegisterClaudeHookUsesTheHomeFolderWithoutAConfigVariable(t *testing.T) {
	home := t.TempDir()
	lookupEnv := func(name string) string {
		if name == "HOME" {
			return home
		}
		return ""
	}
	if _, err := registerClaudeHook(lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", claudeSettingsFile)); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterClaudeHookEditsThroughASymbolicLink(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	target := filepath.Join(t.TempDir(), "dotfiles-settings.json")
	if err := os.WriteFile(target, []byte(`{"model":"opus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixture.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, fixture.settingsPath()); err != nil {
		t.Fatal(err)
	}
	message, err := registerClaudeHook(fixture.lookupEnv, testHookExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "through the link") {
		t.Fatalf("message %q", message)
	}
	info, err := os.Lstat(fixture.settingsPath())
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	if commands := preToolUseCommands(t, readTestFile(t, target)); len(commands) != 1 {
		t.Fatalf("commands %v", commands)
	}
}

func TestRegisterClaudeHookRefusesARelativePath(t *testing.T) {
	fixture := newClaudeHookFixture(t)
	if _, err := registerClaudeHook(fixture.lookupEnv, "bin/agentcy"); err == nil {
		t.Fatal("a relative path was accepted")
	}
}
