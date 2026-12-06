package main

// This file implements `agentcy register-zcode`, which writes the server entry of Z.ai ZCode
// into its user configuration. ZCode has no command that registers an MCP server, and its
// configuration takes absolute paths only, so an entry stops working when the agentcy clone
// moves or the Python version is replaced. Registering again repairs it.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/witseko/agentcy/internal/wire"
)

// registerZcodeUsage is the usage line of `agentcy register-zcode`.
const registerZcodeUsage = "usage: agentcy register-zcode [AGENTCY]"

// zcodeStorageVariable names the directory that holds the command-line state of ZCode.
const zcodeStorageVariable = "ZCODE_STORAGE_DIR"

// zcodeConfig is the ZCode user configuration file inside its storage directory.
const zcodeConfig = "cli/config.json"

// zcodeServerName is the name of the server entry, the same as in the other hosts.
const zcodeServerName = "agentcy"

// zcodeDirectoryMode keeps the configuration directory private to the user, because the
// file in it may hold the secrets of other server entries.
const zcodeDirectoryMode = 0o700

// maxZcodeConfigBytes caps how much of the configuration file the command reads.
const maxZcodeConfigBytes = 1 << 20

// zcodeOutcome is what registering changed in the ZCode configuration.
type zcodeOutcome int

// The outcomes of a registration.
const (
	zcodeAdded zcodeOutcome = iota
	zcodeReplaced
	zcodeUnchanged
)

// runRegisterZcode registers agentcy in Z.ai ZCode. ZCode is the only host without a
// command of its own; Claude Code and Codex register with their `mcp add`. Without AGENTCY,
// the path of this executable is registered.
func runRegisterZcode(arguments []string) int {
	if len(arguments) == 1 && (arguments[0] == "-h" || arguments[0] == "--help") {
		fmt.Println(registerZcodeUsage)
		return 0
	}
	if len(arguments) > 1 {
		fmt.Fprintf(os.Stderr, "%s\nagentcy register-zcode: error: unrecognized arguments: %s\n", registerZcodeUsage, strings.Join(arguments[1:], " "))
		return exitUsage
	}
	binary, err := registerZcodeBinary(arguments)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\nagentcy register-zcode: error: %s\n", registerZcodeUsage, err)
		return exitUsage
	}
	message, err := registerZcode(os.Getenv, binary)
	if err != nil {
		return fail(err)
	}
	if _, err := fmt.Fprintln(os.Stdout, message); err != nil {
		return fail(err)
	}
	return 0
}

// registerZcodeBinary returns the agentcy to register: the absolute path of an existing
// file, or without an argument the path of this executable.
func registerZcodeBinary(arguments []string) (string, error) {
	binary := ""
	if len(arguments) == 1 {
		if !filepath.IsAbs(arguments[0]) {
			return "", fmt.Errorf("%q is not an absolute path", arguments[0])
		}
		binary = filepath.Clean(arguments[0])
	} else {
		executable, err := os.Executable()
		if err != nil {
			return "", err
		}
		binary = executable
	}
	info, err := os.Stat(binary)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("No agentcy at %q: run make setup first", binary)
	}
	return binary, nil
}

// registerZcode puts the server entry of this agentcy into the ZCode configuration and
// returns the lines to print. lookupEnv reads the environment.
func registerZcode(lookupEnv func(string) string, binary string) (string, error) {
	path, err := zcodeConfigPath(lookupEnv)
	if err != nil {
		return "", err
	}
	config, err := readZcodeConfig(path)
	if err != nil {
		return "", err
	}
	outcome, replaced, err := setZcodeServer(config, binary, path)
	if err != nil {
		return "", err
	}
	shown := shownPath(path, lookupEnv("HOME"))
	if outcome == zcodeUnchanged {
		return fmt.Sprintf("ZCode already starts %s as %q in %s.", binary, zcodeServerName, shown), nil
	}
	if err := writeZcodeConfig(path, config); err != nil {
		return "", err
	}
	if outcome == zcodeReplaced && replaced != "" {
		return fmt.Sprintf("Replaced the %s entry in ZCode that started %s: %s\n%s",
			zcodeServerName, replaced, shown, zcodeReconnect), nil
	}
	return fmt.Sprintf("Registered %s in ZCode: %s\n%s", zcodeServerName, shown, zcodeReconnect), nil
}

// zcodeReconnect tells that ZCode reads the configuration when a session starts.
const zcodeReconnect = "Open a new ZCode session to connect."

// zcodeConfigPath returns the path of the ZCode user configuration file, creating its
// directory when ZCode has not written one yet. A symbolic link is resolved, so that a
// configuration kept elsewhere, for example in a dotfiles repository, is edited there and
// the link stays in place.
func zcodeConfigPath(lookupEnv func(string) string) (string, error) {
	storage, home := lookupEnv(zcodeStorageVariable), lookupEnv("HOME")
	if storage == "" && home == "" {
		return "", errors.New("Cannot find the ZCode configuration: neither ZCODE_STORAGE_DIR nor HOME is set")
	}
	if storage == "" {
		storage = filepath.Join(home, ".zcode")
	}
	directory := filepath.Join(storage, filepath.Dir(zcodeConfig))
	if err := os.MkdirAll(directory, zcodeDirectoryMode); err != nil {
		return "", fmt.Errorf("Cannot create the ZCode configuration directory: %w", err)
	}
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", fmt.Errorf("Cannot find the ZCode configuration directory: %w", err)
	}
	return resolveConfigLink(filepath.Join(directory, filepath.Base(zcodeConfig)), directory)
}

// resolveConfigLink follows a symbolic link at path to the file it names. A link whose
// target does not exist yet gives the target, so that the link is edited through and never
// replaced by a file.
func resolveConfigLink(path, directory string) (string, error) {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target, nil
	}
	link, err := os.Readlink(path)
	if err != nil {
		return path, nil
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(directory, link)
	}
	return filepath.Clean(link), nil
}

// readZcodeConfig returns the ZCode configuration object at path (see readConfigObject).
func readZcodeConfig(path string) (wire.Value, error) {
	return readConfigObject(path, "ZCode configuration")
}

// readConfigObject returns the JSON object at path, or an empty object when the file does
// not exist or is empty. A file that is not one JSON object is reported and left alone,
// and none of its content is repeated. label names the file in errors.
func readConfigObject(path, label string) (wire.Value, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return wire.NewObject(), nil
	}
	if err != nil {
		return wire.Value{}, fmt.Errorf("Cannot read the %s: %w", label, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxZcodeConfigBytes+1))
	if len(data) == 0 {
		return wire.NewObject(), nil
	}
	if err != nil || len(data) > maxZcodeConfigBytes {
		return wire.Value{}, fmt.Errorf("Cannot read the %s %s", label, path)
	}
	config, err := wire.Parse(data)
	if err != nil || config.Kind != wire.Object {
		return wire.Value{}, fmt.Errorf("The %s %s is not one JSON object; edit it by hand", label, path)
	}
	return config, nil
}

// setZcodeServer puts the server entry into config, in place, and reports what changed.
// The second result is the command of the entry that was replaced. An entry that is not a
// stdio server, such as an HTTP bridge with its own token, is never replaced.
func setZcodeServer(config wire.Value, binary, path string) (zcodeOutcome, string, error) {
	servers, err := zcodeServers(config, path)
	if err != nil {
		return 0, "", err
	}
	entry := zcodeEntry(binary)
	previous, found := servers.Get(zcodeServerName)
	if found && previous.Kind == wire.Object && previous.Has("url") {
		return 0, "", fmt.Errorf("ZCode already connects to %s over HTTP in %s; edit that entry by hand", zcodeServerName, path)
	}
	if found && sameZcodeEntry(previous, entry) {
		return zcodeUnchanged, "", nil
	}
	servers.Set(zcodeServerName, entry)
	if !found {
		return zcodeAdded, "", nil
	}
	command, _ := previous.Get("command")
	return zcodeReplaced, command.StringOf(), nil
}

// zcodeServers returns the mcp.servers object of the configuration, created in place when
// either object is missing.
func zcodeServers(config wire.Value, path string) (wire.Value, error) {
	mcp, _ := config.Get("mcp")
	servers, _ := mcp.Get("servers")
	if (config.Has("mcp") && mcp.Kind != wire.Object) || (mcp.Has("servers") && servers.Kind != wire.Object) {
		return wire.Value{}, fmt.Errorf("The ZCode configuration %s has no mcp.servers object; edit it by hand", path)
	}
	if !config.Has("mcp") {
		mcp = wire.NewObject()
		config.Set("mcp", mcp)
	}
	if !mcp.Has("servers") {
		servers = wire.NewObject()
		mcp.Set("servers", servers)
	}
	return servers, nil
}

// zcodeEntry returns the server entry in the form ZCode documents: a stdio server with the
// absolute path of agentcy and no arguments. ZCode drops a server whose entry has a key it
// does not know.
func zcodeEntry(binary string) wire.Value {
	entry := wire.NewObject()
	entry.Set("type", wire.TextValue("stdio"))
	entry.Set("command", wire.TextValue(binary))
	entry.Set("args", wire.ListValue(nil))
	return entry
}

// sameZcodeEntry reports whether an existing entry has exactly the members of entry,
// whatever their order.
func sameZcodeEntry(existing, entry wire.Value) bool {
	if existing.Kind != wire.Object || existing.Len() != entry.Len() {
		return false
	}
	for _, key := range entry.Keys() {
		member, _ := entry.Get(key)
		other, found := existing.Get(key)
		if !found || other.Compact() != member.Compact() {
			return false
		}
	}
	return true
}

// writeZcodeConfig replaces the file at path with config, private to the user (see
// replaceConfigFile).
func writeZcodeConfig(path string, config wire.Value) error {
	return replaceConfigFile(path, config, 0o600, "ZCode configuration")
}

// replaceConfigFile replaces the file at path with config, indented, with mode. The new
// file is written beside it and renamed over it, so a failure leaves the old file as it
// was. label names the file in errors.
func replaceConfigFile(path string, config wire.Value, mode fs.FileMode, label string) error {
	// CreateTemp gives the new file mode 0600.
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("Cannot write the %s: %w", label, err)
	}
	defer os.Remove(temporary.Name())
	_, writeErr := temporary.WriteString(config.Indented() + "\n")
	modeErr := temporary.Chmod(mode)
	syncErr := temporary.Sync()
	closeErr := temporary.Close()
	if err := errors.Join(writeErr, modeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("Cannot write the %s: %w", label, err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("Cannot write the %s: %w", label, err)
	}
	return nil
}

// shownPath prints a path with the home directory as "~", like `agentcy stores`. A home
// directory that is itself a symbolic link counts too, because the path is resolved.
func shownPath(path, home string) string {
	if shown := storeFolder(&path, home); shown != path {
		return shown
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		return storeFolder(&path, resolved)
	}
	return path
}
