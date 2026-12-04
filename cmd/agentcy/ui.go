package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/witseko/agentcy/internal/paths"
)

// The terminal UI program and its messages, from the former Python core's tools/cli.py.
const (
	tuiProgram  = "agentcy-tui"
	tuiVariable = "AGENTCY_TUI"
	tuiMissing  = "The terminal UI is not installed. Run 'make setup' in the agentcy clone, " +
		"or set AGENTCY_TUI to the absolute path of a built agentcy-tui binary."
)

// tuiExecutable finds the UI binary from AGENTCY_TUI, beside this program (the clone's
// bin/, where `make setup` installs both), or on the absolute PATH entries.
func tuiExecutable() (string, error) {
	if configured := os.Getenv(tuiVariable); configured != "" {
		if !filepath.IsAbs(configured) || !paths.IsExecutableFile(configured) {
			return "", errors.New("AGENTCY_TUI must be the absolute path of an executable file")
		}
		return configured, nil
	}
	if exe := ownExecutable(); exe != "" {
		if candidate := filepath.Join(filepath.Dir(exe), tuiProgram); paths.IsExecutableFile(candidate) {
			return candidate, nil
		}
	}
	pathValue, pathSet := os.LookupEnv("PATH")
	if found := paths.FindOnPath(tuiProgram, pathValue, pathSet); found != "" {
		return found, nil
	}
	return "", errors.New(tuiMissing)
}

// runUI makes sure the core runs, then replaces this process with the terminal UI for the current folder.
func runUI(arguments []string) int {
	if passesWorkspaceFlag(arguments) {
		fmt.Fprintf(os.Stderr, "agentcy ui: %s\n", workspaceFlagRemoved)
		return exitUsage
	}
	flags := flag.NewFlagSet("agentcy ui", flag.ContinueOnError)
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "agentcy ui: unrecognized arguments: %v\n", flags.Args())
		return exitUsage
	}
	executable, err := tuiExecutable()
	if err != nil {
		return fail(err)
	}
	connection, err := connectCore(context.Background())
	if err != nil {
		return fail(fmt.Errorf("Cannot start the bridge core: %v", err))
	}
	connection.Close()
	// The binary comes from AGENTCY_TUI or a fixed location, and receives no arguments
	// with no shell and an explicit environment. It inherits the working directory.
	err = syscall.Exec(executable, []string{executable}, os.Environ())
	return fail(err)
}
