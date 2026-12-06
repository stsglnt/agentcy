package main

// This file implements `agentcy run`, which runs one heavy command under a station grant:
// it asks the core for cores with station_run, waits in the queue, caps the parallelism
// of the command to the grant, and returns the exit code of the command.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// runUsage is the usage line of `agentcy run`.
const runUsage = "usage: agentcy run [--cores N] [--label L] [--wait-timeout D] [--no-nice] -- COMMAND [ARGS]"

// The exit codes of the wrapper itself. Any other code is the code of the command.
const (
	exitWaitTimeout   = 75
	exitRunInternal   = 125
	exitCannotExecute = 126
	exitNotFound      = 127
	// exitSignalBase plus the signal number is the code of a command that a signal ended.
	exitSignalBase = 128
)

// defaultRunNice is the priority of a command that runs without a grant (fail open).
const defaultRunNice = 10

// fallbackLabel names a run whose command name has nothing left after cleaning.
const fallbackLabel = "command"

// The timing of the wrapper.
const (
	waitingReminderInterval = 30 * time.Second
	reattachAttempts        = 5
	reattachPause           = time.Second
)

// runOptions holds the parsed arguments of `agentcy run`.
type runOptions struct {
	// cores is the requested core count, or 0 for the core's default request.
	cores int
	// label names the run, or "" for the base name of the command.
	label string
	// waitTimeout bounds the wait in the queue, or 0 for no limit.
	waitTimeout time.Duration
	noNice      bool
	command     []string
}

// runDependencies are the outside effects of `agentcy run`, replaced in tests.
type runDependencies struct {
	connect     stationConnector
	runChild    func(childSpec) int
	stderr      io.Writer
	environment []string
	// directory is the current folder, or "" when it is unknown.
	directory        string
	cpuCount         int
	reminderInterval time.Duration
	reattachPause    time.Duration
}

// stationConnector opens one connection to the core.
type stationConnector func(ctx context.Context) (io.ReadWriteCloser, error)

// runRun runs `agentcy run` with the real core, process, and terminal.
func runRun(arguments []string) int {
	options, err := parseRunArguments(arguments)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, runUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\nagentcy run: error: %v\n", runUsage, err)
		return exitRunInternal
	}
	directory, err := os.Getwd()
	if err != nil {
		directory = ""
	}
	dependencies := runDependencies{
		connect: func(ctx context.Context) (io.ReadWriteCloser, error) {
			return connectCore(ctx)
		},
		runChild:         startAndWaitChild,
		stderr:           os.Stderr,
		environment:      os.Environ(),
		directory:        directory,
		cpuCount:         runtime.NumCPU(),
		reminderInterval: waitingReminderInterval,
		reattachPause:    reattachPause,
	}
	return runWithStation(options, dependencies)
}

// parseRunArguments reads the flags before "--" and the command after it.
func parseRunArguments(arguments []string) (runOptions, error) {
	separator := -1
	for index, argument := range arguments {
		if argument == "--" {
			separator = index
			break
		}
	}
	if separator < 0 {
		if len(arguments) == 1 && (arguments[0] == "-h" || arguments[0] == "--help") {
			return runOptions{}, flag.ErrHelp
		}
		return runOptions{}, errors.New("missing -- before the command")
	}
	var options runOptions
	flags := flag.NewFlagSet("agentcy run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.IntVar(&options.cores, "cores", 0, "")
	flags.StringVar(&options.label, "label", "", "")
	flags.DurationVar(&options.waitTimeout, "wait-timeout", 0, "")
	flags.BoolVar(&options.noNice, "no-nice", false, "")
	if err := flags.Parse(arguments[:separator]); err != nil {
		return runOptions{}, err
	}
	options.command = arguments[separator+1:]
	return options, checkRunOptions(options, flags)
}

// checkRunOptions checks the parsed values that the flag package accepts.
func checkRunOptions(options runOptions, flags *flag.FlagSet) error {
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments before --: %s", strings.Join(flags.Args(), " "))
	}
	coresSet := false
	flags.Visit(func(set *flag.Flag) { coresSet = coresSet || set.Name == "cores" })
	if coresSet && (options.cores < 1 || options.cores > wire.MaxStationCores) {
		return fmt.Errorf("--cores must be between 1 and %d", wire.MaxStationCores)
	}
	if options.waitTimeout < 0 {
		return errors.New("--wait-timeout must not be negative")
	}
	if len(options.command) == 0 || options.command[0] == "" {
		return errors.New("missing command after --")
	}
	return nil
}

// runWithStation resolves the command, waits for a grant or fails open, runs the command,
// and returns its exit code or a wrapper exit code.
func runWithStation(options runOptions, dependencies runDependencies) int {
	pathValue, pathSet := lookupEntry(dependencies.environment, "PATH")
	program, found := resolveProgram(options.command[0], pathValue, pathSet)
	if !found {
		fmt.Fprintf(dependencies.stderr, "agentcy run: cannot find %s\n", cleanCell(options.command[0]))
		return exitNotFound
	}
	request := stationRequest(options, dependencies.directory)
	deadline, stopDeadline := waitDeadline(options.waitTimeout)
	defer stopDeadline()
	grant := acquireGrant(dependencies, request, deadline)
	if grant.outcome == outcomeTimedOut {
		fmt.Fprintf(dependencies.stderr, "agentcy run: the station is busy, stopped waiting after %s; "+
			"retry in the background or tell the lead\n", options.waitTimeout)
		return exitWaitTimeout
	}
	cores, nice := grant.cores, grant.nice
	stopHolding := func() {}
	if grant.outcome == outcomeGranted {
		stopHolding = holdGrant(dependencies, request, grant.cores, grant.connection)
	} else {
		cores, nice = fallbackCores(dependencies.cpuCount), defaultRunNice
		fmt.Fprintf(dependencies.stderr, "agentcy run: %s, running with %s\n", grant.failure, coreCount(cores))
	}
	defer stopHolding()
	if options.noNice {
		nice = 0
	}
	return dependencies.runChild(buildChildSpec(program, options.command, cores, nice, dependencies.environment))
}

// resolveProgram finds a bare command name on PATH. A name with a slash is used as given
// when it exists. It reports false when the command cannot be found.
func resolveProgram(name, pathValue string, pathSet bool) (string, bool) {
	if !strings.Contains(name, "/") {
		program := paths.FindOnPath(name, pathValue, pathSet)
		return program, program != ""
	}
	if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	return name, true
}

// buildChildSpec caps the environment and replaces {cores} in the arguments.
func buildChildSpec(program string, command []string, cores, nice int, environment []string) childSpec {
	arguments := append([]string{command[0]}, substituteCores(command[1:], cores)...)
	return childSpec{program: program, arguments: arguments, environment: capEnvironment(environment, cores), nice: nice}
}

// fallbackCores is the cap of a run that has no grant: a quarter of the CPUs, at least 1.
func fallbackCores(cpuCount int) int {
	return max(1, cpuCount/4)
}

// waitDeadline returns a channel that fires after timeout and a stop function, or nil
// (never) for 0.
func waitDeadline(timeout time.Duration) (<-chan time.Time, func()) {
	if timeout <= 0 {
		return nil, func() {}
	}
	timer := time.NewTimer(timeout)
	return timer.C, func() { timer.Stop() }
}

// stationRequest builds the station_run request of a run.
func stationRequest(options runOptions, directory string) wire.StationRun {
	request := wire.StationRun{Label: runLabel(options), Directory: runDirectory(directory)}
	if options.cores > 0 {
		cores := int64(options.cores)
		request.Cores = &cores
	}
	return request
}

// runLabel returns the cleaned label of a run: --label, else the base name of the command.
func runLabel(options runOptions) string {
	if options.label != "" {
		return wire.SanitizeLabel(options.label, fallbackLabel)
	}
	return wire.SanitizeLabel(filepath.Base(options.command[0]), fallbackLabel)
}

// runDirectory returns directory when it fits the wire rule of a station folder, else "/".
func runDirectory(directory string) string {
	if !strings.HasPrefix(directory, "/") || len(directory) > wire.MaxDirectoryLength || !utf8.ValidString(directory) {
		return "/"
	}
	for _, character := range directory {
		if character < 0x20 || character == 0x7f {
			return "/"
		}
	}
	return directory
}
