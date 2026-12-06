package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// codexHookFixture is a Codex home under a temporary folder.
type codexHookFixture struct {
	home      string
	codexHome string
}

// newCodexHookFixture returns a fixture whose CODEX_HOME is a temporary folder.
func newCodexHookFixture(t *testing.T) codexHookFixture {
	t.Helper()
	home := t.TempDir()
	return codexHookFixture{home: home, codexHome: filepath.Join(home, "codex-home")}
}

// lookupEnv is the environment of the fixture.
func (fixture codexHookFixture) lookupEnv(name string) string {
	switch name {
	case "HOME":
		return fixture.home
	case codexHomeVariable:
		return fixture.codexHome
	}
	return ""
}

// hooksPath is the hook file of the fixture.
func (fixture codexHookFixture) hooksPath() string {
	return filepath.Join(fixture.codexHome, codexHooksFile)
}

// writeHooks writes content to the hook file with mode.
func (fixture codexHookFixture) writeHooks(t *testing.T, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(fixture.codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.hooksPath(), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	// Other tests in this package set a 077 umask, so set the mode explicitly.
	if err := os.Chmod(fixture.hooksPath(), mode); err != nil {
		t.Fatal(err)
	}
}

// fileMode returns the permission bits of the file at path.
func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

const codexHookCommand = "Bash: " + testHookExecutable + " codex-hook"

func TestRegisterCodexHookCreatesTheHooksFile(t *testing.T) {
	fixture := newCodexHookFixture(t)
	message, err := registerCodexHook(fixture.lookupEnv, testHookExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "codex-home/"+codexHooksFile) || !strings.Contains(message, "/hooks") || !strings.HasPrefix(message, "Added") {
		t.Fatalf("message %q", message)
	}
	content := readTestFile(t, fixture.hooksPath())
	expected := "{\n  \"hooks\": {\n    \"PreToolUse\": [\n      {\n        \"matcher\": \"Bash\",\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"/opt/agentcy/bin/agentcy codex-hook\",\n            \"timeout\": 10,\n            \"statusMessage\": \"Checking for heavy commands\"\n          }\n        ]\n      }\n    ]\n  }\n}\n"
	if content != expected {
		t.Fatalf("hooks file\n%s", content)
	}
	if mode := fileMode(t, fixture.hooksPath()); mode != 0o600 {
		t.Fatalf("mode %v", mode)
	}
}

func TestRegisterCodexHookTreatsAnEmptyFileAsEmptyHooks(t *testing.T) {
	fixture := newCodexHookFixture(t)
	fixture.writeHooks(t, "", 0o600)
	if _, err := registerCodexHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	commands := preToolUseCommands(t, readTestFile(t, fixture.hooksPath()))
	if strings.Join(commands, "|") != codexHookCommand {
		t.Fatalf("commands %v", commands)
	}
}

func TestRegisterCodexHookKeepsOtherHooksAndTheFileMode(t *testing.T) {
	fixture := newCodexHookFixture(t)
	original := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"./start.sh"}]}],"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/bin/python3 policy.py","statusMessage":"Checking Bash command"}]},{"matcher":"apply_patch","hooks":[{"type":"command","command":"./patch.sh"}]}]}}`
	fixture.writeHooks(t, original, 0o640)
	if _, err := registerCodexHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	content := readTestFile(t, fixture.hooksPath())
	commands := preToolUseCommands(t, content)
	want := "Bash: /usr/bin/python3 policy.py|apply_patch: ./patch.sh|" + codexHookCommand
	if strings.Join(commands, "|") != want {
		t.Fatalf("commands %v", commands)
	}
	if !strings.Contains(content, `"./start.sh"`) || !strings.Contains(content, `"Checking Bash command"`) {
		t.Fatalf("lost a hook:\n%s", content)
	}
	if mode := fileMode(t, fixture.hooksPath()); mode != 0o640 {
		t.Fatalf("mode %v", mode)
	}
}

func TestRegisterCodexHookIsIdempotent(t *testing.T) {
	fixture := newCodexHookFixture(t)
	if _, err := registerCodexHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	first := readTestFile(t, fixture.hooksPath())
	message, err := registerCodexHook(fixture.lookupEnv, testHookExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "already") || !strings.Contains(message, "/hooks") {
		t.Fatalf("message %q", message)
	}
	if second := readTestFile(t, fixture.hooksPath()); second != first {
		t.Fatalf("second run changed the file:\n%s", second)
	}
}

func TestRegisterCodexHookReplacesAnOlderPathAndKeepsTheClaudeHook(t *testing.T) {
	fixture := newCodexHookFixture(t)
	fixture.writeHooks(t, `{"hooks":{"PreToolUse":[
		{"matcher":"Bash","hooks":[{"type":"command","command":"/old/clone/bin/agentcy codex-hook","timeout":10},{"type":"command","command":"/opt/agentcy/bin/agentcy claude-hook"}]},
		{"matcher":"Bash","hooks":[{"type":"command","command":"'/older/My Agents/agentcy' codex-hook"}]}
	]}}`, 0o600)
	if _, err := registerCodexHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	content := readTestFile(t, fixture.hooksPath())
	commands := preToolUseCommands(t, content)
	if strings.Join(commands, "|") != codexHookCommand+"|Bash: "+testHookExecutable+" claude-hook" {
		t.Fatalf("commands %v\n%s", commands, content)
	}
	var parsed struct {
		Hooks struct {
			PreToolUse []json.RawMessage `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(content), &parsed); err != nil || len(parsed.Hooks.PreToolUse) != 1 {
		t.Fatalf("the emptied group was kept:\n%s", content)
	}
}

func TestRegisterCodexHookRefusesAFileItCannotEdit(t *testing.T) {
	cases := map[string]string{
		"invalid JSON":         `{"hooks":`,
		"not an object":        `[1, 2]`,
		"hooks not an object":  `{"hooks":[]}`,
		"PreToolUse not alist": `{"hooks":{"PreToolUse":{"matcher":"Bash"}}}`,
	}
	for name, content := range cases {
		fixture := newCodexHookFixture(t)
		fixture.writeHooks(t, content, 0o600)
		if _, err := registerCodexHook(fixture.lookupEnv, testHookExecutable); err == nil {
			t.Errorf("%s: no error", name)
		}
		if readTestFile(t, fixture.hooksPath()) != content {
			t.Errorf("%s: the file changed", name)
		}
	}
}

func TestRegisterCodexHookUsesCodexHomeOrTheHomeFolder(t *testing.T) {
	fixture := newCodexHookFixture(t)
	if _, err := registerCodexHook(fixture.lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fixture.home, ".codex")); !os.IsNotExist(err) {
		t.Fatalf("wrote under ~/.codex although CODEX_HOME is set: %v", err)
	}
	home := t.TempDir()
	lookupEnv := func(name string) string {
		if name == "HOME" {
			return home
		}
		return ""
	}
	if _, err := registerCodexHook(lookupEnv, testHookExecutable); err != nil {
		t.Fatal(err)
	}
	if commands := preToolUseCommands(t, readTestFile(t, filepath.Join(home, ".codex", codexHooksFile))); len(commands) != 1 {
		t.Fatalf("commands %v", commands)
	}
}

func TestRegisterCodexHookEditsThroughASymbolicLink(t *testing.T) {
	fixture := newCodexHookFixture(t)
	target := filepath.Join(t.TempDir(), "dotfiles-hooks.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fixture.codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, fixture.hooksPath()); err != nil {
		t.Fatal(err)
	}
	message, err := registerCodexHook(fixture.lookupEnv, testHookExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "through the link") {
		t.Fatalf("message %q", message)
	}
	info, err := os.Lstat(fixture.hooksPath())
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	if commands := preToolUseCommands(t, readTestFile(t, target)); strings.Join(commands, "|") != codexHookCommand {
		t.Fatalf("commands %v", commands)
	}
}
