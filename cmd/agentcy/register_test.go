package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

// registerEnv returns an environment lookup with a ZCode storage directory and a home
// directory. An empty storage leaves the default, .zcode in the home directory.
func registerEnv(storage, home string) func(string) string {
	values := map[string]string{zcodeStorageVariable: storage, "HOME": home}
	return func(name string) string { return values[name] }
}

// registerFixture is a temporary agentcy binary, a ZCode storage directory, and the path
// of the configuration file in it.
type registerFixture struct {
	binary  string
	storage string
	home    string
	config  string
}

func newRegisterFixture(t *testing.T) registerFixture {
	t.Helper()
	home := t.TempDir()
	fixture := registerFixture{home: home, storage: filepath.Join(home, "zcode"), binary: filepath.Join(home, "agentcy")}
	fixture.config = filepath.Join(fixture.storage, "cli", "config.json")
	if err := os.WriteFile(fixture.binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// writeConfig replaces the ZCode configuration of the fixture.
func (fixture registerFixture) writeConfig(t *testing.T, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(fixture.config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.config, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readConfig returns the ZCode configuration of the fixture.
func (fixture registerFixture) readConfig(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// member returns the value at a dotted path of object keys in a JSON document.
func member(t *testing.T, document, path string) wire.Value {
	t.Helper()
	value, err := wire.Parse([]byte(document))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range strings.Split(path, ".") {
		value, _ = value.Get(key)
	}
	return value
}

// Without a configuration, register writes one with the documented entry, private to the
// user, in the default location.
func TestRegisterZcodeWritesAPrivateEntry(t *testing.T) {
	fixture := newRegisterFixture(t)

	message, err := registerZcode(registerEnv("", fixture.home), fixture.binary)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fixture.home, ".zcode", "cli", "config.json")
	want := "{\n  \"mcp\": {\n    \"servers\": {\n      \"agentcy\": {\n        \"type\": \"stdio\",\n" +
		"        \"command\": " + strconv.Quote(fixture.binary) + ",\n        \"args\": []\n      }\n    }\n  }\n}\n"
	if got := readFile(t, path); got != want {
		t.Errorf("the configuration is:\n%s\nwant:\n%s", got, want)
	}
	for file, wantMode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != wantMode {
			t.Errorf("%s has mode %v, want %o: %v", file, info.Mode().Perm(), wantMode, err)
		}
	}
	for _, want := range []string{"Registered agentcy in ZCode: ~/.zcode/cli/config.json", zcodeReconnect} {
		if !strings.Contains(message, want) {
			t.Errorf("message %q lacks %q", message, want)
		}
	}
}

// Registering keeps every other member of the configuration as it was, in its order, and
// the output repeats none of it: another server entry can hold a secret.
func TestRegisterZcodeKeepsEverythingElseOutOfTheOutput(t *testing.T) {
	fixture := newRegisterFixture(t)
	remote := `{"type":"http","url":"https://example.com/mcp","headers":{"Authorization":"Bearer super-secret-token"}}`
	fixture.writeConfig(t, "{\n  \"mcp\": {\n    \"servers\": {\n      \"remote\": "+remote+"\n    }\n  },\n"+
		"  \"plugins\": {\n    \"enabledPlugins\": {\n      \"github@zcode-plugins-official\": true\n    }\n  }\n}\n")

	message, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary)
	if err != nil {
		t.Fatal(err)
	}
	config := fixture.readConfig(t)
	if got := member(t, config, "mcp.servers.remote").Compact(); got != remote {
		t.Errorf("the remote entry became %s", got)
	}
	if got := member(t, config, "plugins.enabledPlugins.github@zcode-plugins-official").Boolean; !got {
		t.Errorf("the plugins were not kept: %s", config)
	}
	if got := member(t, config, "mcp.servers.agentcy.command").StringOf(); got != fixture.binary {
		t.Errorf("the agentcy entry is %s", member(t, config, "mcp.servers.agentcy").Compact())
	}
	if strings.Index(config, `"remote"`) > strings.Index(config, `"agentcy"`) || strings.Index(config, `"mcp"`) > strings.Index(config, `"plugins"`) {
		t.Errorf("the members were reordered:\n%s", config)
	}
	if strings.Contains(message, "super-secret-token") || strings.Contains(message, "example.com") {
		t.Errorf("the message repeats the configuration: %q", message)
	}
}

// A stale entry, such as one that still starts the Python version, is replaced in one
// command, and the output names only the command it started.
func TestRegisterZcodeReplacesAStaleEntry(t *testing.T) {
	fixture := newRegisterFixture(t)
	stale := `{"mcp":{"servers":{"agentcy":{"command":"/old/agentcy/.venv/bin/agentcy","args":["--workspace","/old/agentcy"]}}}}`
	fixture.writeConfig(t, stale)

	message, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary)
	if err != nil {
		t.Fatal(err)
	}
	want := "Replaced the agentcy entry in ZCode that started /old/agentcy/.venv/bin/agentcy: ~/zcode/cli/config.json\n" + zcodeReconnect
	if message != want {
		t.Errorf("message %q, want %q", message, want)
	}
	if entry := member(t, fixture.readConfig(t), "mcp.servers.agentcy").Compact(); entry != zcodeEntry(fixture.binary).Compact() {
		t.Errorf("the entry is %s", entry)
	}
}

// Registering again changes nothing, also when the same entry has its members in another
// order, and says so.
func TestRegisterZcodeChangesNothingForTheSameEntry(t *testing.T) {
	fixture := newRegisterFixture(t)
	for _, entry := range []string{
		`{"type":"stdio","command":"` + fixture.binary + `","args":[]}`,
		`{"args":[],"command":"` + fixture.binary + `","type":"stdio"}`,
	} {
		content := `{"mcp":{"servers":{"agentcy":` + entry + `}}}`
		fixture.writeConfig(t, content)
		message, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary)
		if err != nil {
			t.Fatal(err)
		}
		if want := "ZCode already starts " + fixture.binary + ` as "agentcy" in ~/zcode/cli/config.json.`; message != want {
			t.Errorf("message %q, want %q", message, want)
		}
		if fixture.readConfig(t) != content {
			t.Error("the configuration was rewritten")
		}
	}
}

// An agentcy entry that is not a stdio server, such as an HTTP bridge with its own token, is
// never replaced, and the error repeats none of it.
func TestRegisterZcodeRefusesAnEntryItDidNotWrite(t *testing.T) {
	fixture := newRegisterFixture(t)
	content := `{"mcp":{"servers":{"agentcy":{"type":"http","url":"https://bridge.example.com/mcp","headers":{"Authorization":"Bearer super-secret-token"}}}}}`
	fixture.writeConfig(t, content)

	_, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary)
	if err == nil || !strings.Contains(err.Error(), "over HTTP") || !strings.Contains(err.Error(), fixture.config) {
		t.Errorf("got %v, want a refusal that names the entry and the file", err)
	}
	if strings.Contains(err.Error(), "super-secret-token") {
		t.Errorf("the error repeats the entry: %v", err)
	}
	if fixture.readConfig(t) != content {
		t.Error("the configuration changed")
	}
}

// A configuration that the command cannot edit is reported and left alone: text that is
// not one JSON object, and members where it expects objects.
func TestRegisterZcodeRefusesAConfigurationItCannotEdit(t *testing.T) {
	for name, content := range map[string]string{
		"broken JSON":       "{\"mcp\": \"SECRET\",",
		"not an object":     `["SECRET"]`,
		"mcp is not object": `{"mcp":"SECRET"}`,
		"servers is a list": `{"mcp":{"servers":["SECRET"]}}`,
	} {
		fixture := newRegisterFixture(t)
		fixture.writeConfig(t, content)
		_, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: got %v, want an error without the content", name, err)
		}
		if fixture.readConfig(t) != content {
			t.Errorf("%s: the configuration changed", name)
		}
	}
}

// A configuration behind a symbolic link is edited through the link, also when its target
// does not exist yet. The link is never replaced by a file.
func TestRegisterZcodeEditsThroughASymbolicLink(t *testing.T) {
	for name, existing := range map[string]bool{"existing target": true, "missing target": false} {
		fixture := newRegisterFixture(t)
		elsewhere := filepath.Join(fixture.home, "dotfiles")
		if err := os.MkdirAll(filepath.Join(fixture.storage, "cli"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(elsewhere, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(elsewhere, "config.json")
		if existing {
			fixture.config = target
			fixture.writeConfig(t, `{"plugins":{}}`)
		}
		if err := os.Symlink(target, filepath.Join(fixture.storage, "cli", "config.json")); err != nil {
			t.Fatal(err)
		}

		if _, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		info, err := os.Lstat(filepath.Join(fixture.storage, "cli", "config.json"))
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: the link is no longer a link: %v", name, err)
		}
		content := readFile(t, target)
		if member(t, content, "mcp.servers.agentcy.command").StringOf() != fixture.binary {
			t.Errorf("%s: the target is %s", name, content)
		}
		if existing && member(t, content, "plugins").Kind != wire.Object {
			t.Errorf("%s: the target lost its members: %s", name, content)
		}
	}
}

// When the file cannot be replaced, the old configuration stays as it was.
func TestRegisterZcodeKeepsTheOldFileWhenItCannotWrite(t *testing.T) {
	fixture := newRegisterFixture(t)
	content := `{"mcp":{"servers":{}}}`
	fixture.writeConfig(t, content)
	directory := filepath.Dir(fixture.config)
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })

	if _, err := registerZcode(registerEnv(fixture.storage, fixture.home), fixture.binary); err == nil {
		t.Error("registering wrote into a directory that is not writable")
	}
	if fixture.readConfig(t) != content {
		t.Error("the configuration changed")
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 {
		t.Errorf("a temporary file was left behind: %v %v", entries, err)
	}
}

// Without a storage directory or a home directory there is no place for the configuration.
func TestRegisterZcodeNeedsAStorageDirectory(t *testing.T) {
	fixture := newRegisterFixture(t)
	if _, err := registerZcode(func(string) string { return "" }, fixture.binary); err == nil {
		t.Error("registering found a configuration without ZCODE_STORAGE_DIR and HOME")
	}
}

// The command takes an optional absolute path of an existing file, and without it the path
// of the executable itself. A wrong use is a usage error.
func TestRegisterZcodeBinaryChecksItsArguments(t *testing.T) {
	fixture := newRegisterFixture(t)
	executable := executablePath(t)
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{[]string{"relative/agentcy"}, "not an absolute path"},
		{[]string{filepath.Join(fixture.home, "missing")}, "No agentcy at"},
		{[]string{fixture.home}, "No agentcy at"},
	} {
		if _, err := registerZcodeBinary(test.arguments); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%v: got %v, want an error with %q", test.arguments, err, test.want)
		}
	}
	for _, arguments := range [][]string{{fixture.binary + string(filepath.Separator)}, nil} {
		want := fixture.binary
		if arguments == nil {
			want = executable
		}
		if got, err := registerZcodeBinary(arguments); err != nil || got != want {
			t.Errorf("%v: got %q, %v, want %q", arguments, got, err, want)
		}
	}
}

// `agentcy register-zcode` writes the entry through the command line, with the given path or
// with its own, and a wrong use is a usage error that writes nothing.
func TestRunRegisterZcodeWritesTheEntry(t *testing.T) {
	fixture := newRegisterFixture(t)
	t.Setenv(zcodeStorageVariable, fixture.storage)
	for _, test := range []struct {
		arguments []string
		command   string
	}{
		{[]string{"register-zcode", fixture.binary}, fixture.binary},
		{[]string{"register-zcode"}, executablePath(t)},
	} {
		if status := run(test.arguments); status != 0 {
			t.Fatalf("%v: status %d, want 0", test.arguments, status)
		}
		if got := member(t, fixture.readConfig(t), "mcp.servers.agentcy.command").StringOf(); got != test.command {
			t.Errorf("%v: the entry starts %s, want %s", test.arguments, got, test.command)
		}
	}

	fixture.writeConfig(t, `{"mcp":{"servers":{}}}`)
	for _, arguments := range [][]string{{"register-zcode", "relative"}, {"register-zcode", fixture.binary, "again"}} {
		if status := run(arguments); status != exitUsage {
			t.Errorf("%v: status %d, want %d", arguments, status, exitUsage)
		}
	}
	if status := run([]string{"register-zcode", "--help"}); status != 0 {
		t.Errorf("--help: status %d, want 0", status)
	}
	if fixture.readConfig(t) != `{"mcp":{"servers":{}}}` {
		t.Error("a usage error changed the configuration")
	}
}

// executablePath returns the path of the running test binary.
func executablePath(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
