package main

// This file implements `agentcy run`, which runs one heavy command under a station grant:
// it asks the core for cores with station_run, waits in the queue, caps the parallelism
// of the command to the grant, and returns the exit code of the command.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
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

// The texts of the station_run reply lines (see internal/core/station.go).
const (
	stationReplyQueued   = "queued"
	stationReplyGranted  = "granted"
	stationTooManyRuns   = "Too many station runs"
	maxStationReplyBytes = 64 * 1024
)

// defaultRunNice is the priority of a command that runs without a grant (fail open).
const defaultRunNice = 10

// maxRunNice is the largest nice value a grant may carry.
const maxRunNice = 19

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

// childSpec is the command to start after the grant.
type childSpec struct {
	// program is the resolved path of the command.
	program string
	// arguments are the command line, the name as typed first.
	arguments   []string
	environment []string
	// nice is the priority to set before the start, 0 to keep the current one.
	nice int
}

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
	grant := acquireGrant(dependencies, request, waitDeadline(options.waitTimeout))
	if grant.outcome == outcomeTimedOut {
		fmt.Fprintf(dependencies.stderr, "agentcy run: the station is busy, stopped waiting after %s; "+
			"retry in the background or tell the lead\n", options.waitTimeout)
		return exitWaitTimeout
	}
	cores, nice := grant.cores, grant.nice
	stopHolding := func() {}
	if grant.outcome == outcomeGranted {
		stopHolding = holdGrant(dependencies, request, grant)
	} else {
		cores, nice = fallbackCores(dependencies.cpuCount), defaultRunNice
		fmt.Fprintf(dependencies.stderr, "agentcy run: %s, running with %d cores\n", grant.failure, cores)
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

// waitDeadline returns a channel that fires after timeout, or nil (never) for 0.
func waitDeadline(timeout time.Duration) <-chan time.Time {
	if timeout <= 0 {
		return nil
	}
	return time.After(timeout)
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
		return cleanLabel(options.label)
	}
	return cleanLabel(filepath.Base(options.command[0]))
}

// cleanLabel fits text to the wire rule of a label: no control or format characters, NFKC
// form, 1 to 64 code points. A text with nothing left becomes fallbackLabel.
func cleanLabel(text string) string {
	visible := strings.Map(func(character rune) rune {
		if isHiddenRune(character) {
			return -1
		}
		return character
	}, text)
	label := strings.TrimSpace(norm.NFKC.String(visible))
	if runes := []rune(label); len(runes) > wire.MaxLabelLength {
		label = strings.TrimSpace(string(runes[:wire.MaxLabelLength]))
	}
	if normalized, problem := wire.NormalizeLabel(label); problem == nil {
		return normalized
	}
	return fallbackLabel
}

// isHiddenRune reports the characters that a label must not contain: control, format,
// private use, line and paragraph separators, and unassigned code points.
func isHiddenRune(character rune) bool {
	if unicode.In(character, unicode.Cc, unicode.Cf, unicode.Co, unicode.Zl, unicode.Zp) {
		return true
	}
	return !unicode.In(character, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs)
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

// grantOutcome is how the wait for a grant ended.
type grantOutcome int

const (
	outcomeGranted grantOutcome = iota
	outcomeTimedOut
	// outcomeRetry is a malformed or unknown reply, or a connection that closed while
	// queued: the wrapper connects once more.
	outcomeRetry
	// outcomeFailOpen runs the command without a grant.
	outcomeFailOpen
)

// grantResult is the end of the wait for a grant.
type grantResult struct {
	outcome grantOutcome
	cores   int
	nice    int
	// failure says why the run has no grant, for the fail open warning.
	failure string
	// connection and replies belong to a granted run and stay open while it runs.
	connection io.Closer
	replies    <-chan []byte
	stopReader chan struct{}
}

// acquireGrant asks the core for a grant, connecting once more after a reply that the
// wrapper cannot use. It returns outcomeGranted, outcomeTimedOut, or outcomeFailOpen.
func acquireGrant(dependencies runDependencies, request wire.StationRun, deadline <-chan time.Time) grantResult {
	failure := "station not reachable"
	for range 2 {
		connection, err := dependencies.connect(context.Background())
		if err != nil {
			return grantResult{outcome: outcomeFailOpen, failure: "station not reachable"}
		}
		result := requestGrant(connection, request, deadline, dependencies)
		if result.outcome != outcomeRetry {
			return result
		}
		failure = result.failure
	}
	return grantResult{outcome: outcomeFailOpen, failure: failure}
}

// requestGrant sends request on connection and waits for the grant. The connection is
// closed unless the run is granted.
func requestGrant(connection io.ReadWriteCloser, request wire.StationRun, deadline <-chan time.Time, dependencies runDependencies) grantResult {
	if err := wire.WriteLine(connection, []byte(wire.Encode(&request).Compact())); err != nil {
		connection.Close()
		return grantResult{outcome: outcomeRetry, failure: "station connection failed"}
	}
	stopReader := make(chan struct{})
	replies := readReplies(connection, stopReader)
	waiter := grantWaiter{stderr: dependencies.stderr, reminderInterval: dependencies.reminderInterval, requested: request.Cores}
	result := waiter.await(replies, deadline)
	if result.outcome != outcomeGranted {
		close(stopReader)
		connection.Close()
		return result
	}
	result.connection, result.replies, result.stopReader = connection, replies, stopReader
	return result
}

// readReplies sends each reply line of reader to the returned channel and closes it when
// the connection ends. It stops early when stop is closed.
func readReplies(reader io.Reader, stop <-chan struct{}) <-chan []byte {
	replies := make(chan []byte)
	// One buffered reader for all lines: wire.ReadLine reuses it instead of dropping
	// bytes that it read past the first line.
	buffered := bufio.NewReader(reader)
	go func() {
		defer close(replies)
		for {
			line, err := wire.ReadLine(buffered, maxStationReplyBytes)
			if err != nil {
				return
			}
			select {
			case replies <- line:
			case <-stop:
				return
			}
		}
	}()
	return replies
}

// stationReply is one decoded station_run reply line.
type stationReply struct {
	state    string
	position int64
	reason   string
	budget   int64
	granted  int64
	cores    int64
	nice     int64
	// failure is the core's error text, or "" for a result.
	failure string
}

// parseStationReply decodes {"result": {...}} or {"error": "..."}.
func parseStationReply(line []byte) (stationReply, error) {
	response, err := wire.Parse(line)
	if err != nil || response.Kind != wire.Object {
		return stationReply{}, wire.ErrInvalidResponse
	}
	if failure, found := response.Get("error"); found {
		return stationReply{failure: failure.StringOf()}, nil
	}
	result, found := response.Get("result")
	if !found || result.Kind != wire.Object {
		return stationReply{}, wire.ErrInvalidResponse
	}
	reply := stationReply{}
	if state, found := result.Get("state"); found {
		reply.state = state.StringOf()
	}
	if reason, found := result.Get("reason"); found {
		reply.reason = reason.StringOf()
	}
	reply.position = intMember(result, "position")
	reply.budget = intMember(result, "budget")
	reply.granted = intMember(result, "granted")
	reply.cores = intMember(result, "cores")
	reply.nice = intMember(result, "nice")
	return reply, nil
}

// intMember returns the integer member key of object, or 0.
func intMember(object wire.Value, key string) int64 {
	member, found := object.Get(key)
	if !found {
		return 0
	}
	number, _ := member.IntOf()
	return number
}

// grantWaiter prints the waiting line while a run waits for its grant.
type grantWaiter struct {
	stderr           io.Writer
	reminderInterval time.Duration
	// requested is the requested core count, or nil for the default request.
	requested *int64
}

// await reads reply lines until the grant, a reply that ends the wait, or the deadline.
func (waiter grantWaiter) await(replies <-chan []byte, deadline <-chan time.Time) grantResult {
	reminder := time.NewTicker(waiter.reminderInterval)
	defer reminder.Stop()
	var queued *stationReply
	for {
		select {
		case line, open := <-replies:
			if !open {
				return grantResult{outcome: outcomeRetry, failure: "station connection closed"}
			}
			reply, err := parseStationReply(line)
			if err != nil {
				return grantResult{outcome: outcomeRetry, failure: "station sent an unreadable reply"}
			}
			if reply.failure != "" || reply.state != stationReplyQueued {
				return replyOutcome(reply)
			}
			queued = &reply
			fmt.Fprintln(waiter.stderr, waitingLine(waiter.requested, reply))
			reminder.Reset(waiter.reminderInterval)
		case <-reminder.C:
			if queued != nil {
				fmt.Fprintln(waiter.stderr, waitingLine(waiter.requested, *queued))
			}
		case <-deadline:
			return grantResult{outcome: outcomeTimedOut}
		}
	}
}

// replyOutcome maps a reply that ends the wait: a grant, an error, or an unknown state.
func replyOutcome(reply stationReply) grantResult {
	switch {
	case reply.failure == stationTooManyRuns:
		return grantResult{outcome: outcomeFailOpen, failure: "station has too many runs"}
	case strings.HasPrefix(reply.failure, wire.InvalidArguments):
		return grantResult{outcome: outcomeFailOpen, failure: "station refused the request"}
	case reply.failure != "":
		return grantResult{outcome: outcomeRetry, failure: "station failed"}
	case reply.state == stationReplyGranted && reply.cores >= 1 && reply.cores <= wire.MaxStationCores &&
		reply.nice >= 0 && reply.nice <= maxRunNice:
		return grantResult{outcome: outcomeGranted, cores: int(reply.cores), nice: int(reply.nice)}
	default:
		return grantResult{outcome: outcomeRetry, failure: "station sent an unreadable reply"}
	}
}

// waitingLine is the line the wrapper prints to stderr while it waits, for example
// "agentcy run: waiting for 6 cores, position 2, 12 of 12 in use (reason: cores)". The
// number is the reply's cores, the request after the core's default and clamp. A reply
// from an older core has no cores: then a run with --cores shows its request clamped to
// the budget, and a run without it waits for "cores" without a number.
func waitingLine(requested *int64, reply stationReply) string {
	count := reply.cores
	if count <= 0 && requested != nil {
		count = *requested
		if reply.budget > 0 {
			// The core clamps a request to at most the budget.
			count = min(count, reply.budget)
		}
	}
	wanted := "cores"
	switch {
	case count == 1:
		wanted = "1 core"
	case count > 1:
		wanted = fmt.Sprintf("%d cores", count)
	}
	return fmt.Sprintf("agentcy run: waiting for %s, position %d, %d of %d in use (reason: %s)",
		wanted, reply.position, reply.granted, reply.budget, cleanCell(reply.reason))
}

// holdGrant keeps the grant's connection open while the command runs. When the core
// closes it, for example because the core stopped, it connects again with reattach set
// so the new core counts the run. The returned function closes the connection and
// waits until the holder has stopped.
func holdGrant(dependencies runDependencies, request wire.StationRun, grant grantResult) func() {
	ctx, cancel := context.WithCancel(context.Background())
	reattach := request
	cores := int64(grant.cores)
	reattach.Cores, reattach.Reattach = &cores, true
	holder := grantHolder{connect: dependencies.connect, request: reattach, pause: dependencies.reattachPause}
	done := make(chan struct{})
	go func() {
		defer close(done)
		holder.hold(ctx, grant.connection, grant.replies, grant.stopReader)
	}()
	return func() {
		cancel()
		<-done
	}
}

// grantHolder holds a grant and reattaches it after the connection closes.
type grantHolder struct {
	connect stationConnector
	request wire.StationRun
	pause   time.Duration
}

// hold waits until ctx ends, reconnecting each time the connection closes. It gives up
// when every reconnect attempt fails: the command keeps running without a grant.
func (holder grantHolder) hold(ctx context.Context, connection io.Closer, replies <-chan []byte, stopReader chan struct{}) {
	for {
		if !waitForClose(ctx, replies) {
			close(stopReader)
			connection.Close()
			return
		}
		close(stopReader)
		connection.Close()
		var opened io.ReadWriteCloser
		opened, replies, stopReader = holder.reconnect(ctx)
		if opened == nil {
			return
		}
		connection = opened
	}
}

// waitForClose drains replies until the connection closes (true) or ctx ends (false).
func waitForClose(ctx context.Context, replies <-chan []byte) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case _, open := <-replies:
			if !open {
				return true
			}
		}
	}
}

// reconnect sends the reattach request on a new connection, trying reattachAttempts times
// with a pause before each. It returns a nil connection when every attempt fails or ctx
// ends.
func (holder grantHolder) reconnect(ctx context.Context) (io.ReadWriteCloser, <-chan []byte, chan struct{}) {
	line := []byte(wire.Encode(&holder.request).Compact())
	for range reattachAttempts {
		select {
		case <-ctx.Done():
			return nil, nil, nil
		case <-time.After(holder.pause):
		}
		connection, err := holder.connect(ctx)
		if err != nil {
			continue
		}
		if err := wire.WriteLine(connection, line); err != nil {
			connection.Close()
			continue
		}
		stopReader := make(chan struct{})
		return connection, readReplies(connection, stopReader), stopReader
	}
	return nil, nil, nil
}

// startAndWaitChild starts the command, forwards SIGTERM, SIGINT, SIGHUP, and SIGQUIT to
// it, and returns its exit code. It runs on one locked OS thread: on Linux the priority
// and the parent death signal belong to the thread that starts the child. The thread is
// never unlocked, so it ends with the goroutine and its priority goes with it.
func startAndWaitChild(spec childSpec) int {
	code := make(chan int, 1)
	go func() {
		runtime.LockOSThread()
		code <- runChildOnThisThread(spec)
	}()
	return <-code
}

// runChildOnThisThread sets the priority, starts the command, and waits for it. It starts
// no new process group, because hosts stop a command by its group or its process tree and
// a new group would let the command escape.
func runChildOnThisThread(spec childSpec) int {
	if spec.nice > 0 {
		// A failure only leaves the command at the current priority.
		_ = unix.Setpriority(unix.PRIO_PROCESS, 0, spec.nice)
	}
	command := exec.Command(spec.program)
	command.Args = spec.arguments
	command.Env = spec.environment
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.SysProcAttr = childProcessAttributes()
	// Catch the signals before the start, so none of them ends the wrapper alone.
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	if err := command.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "agentcy run: cannot execute %s: %v\n", cleanCell(spec.arguments[0]), err)
		return startErrorCode(err)
	}
	finished := make(chan struct{})
	go forwardSignals(signals, command.Process, finished)
	err := command.Wait()
	close(finished)
	var exitError *exec.ExitError
	if err != nil && !errors.As(err, &exitError) {
		fmt.Fprintf(os.Stderr, "agentcy run: waiting for the command failed: %v\n", err)
		return exitRunInternal
	}
	return exitCodeOf(processExit(command.ProcessState))
}

// forwardSignals sends each caught signal to process until finished is closed.
func forwardSignals(signals <-chan os.Signal, process *os.Process, finished <-chan struct{}) {
	for {
		select {
		case caught := <-signals:
			_ = process.Signal(caught)
		case <-finished:
			return
		}
	}
}

// childExit is how a command ended.
type childExit struct {
	code int
	// signal is the signal that ended the command, or 0 when it exited.
	signal syscall.Signal
}

// processExit reads how a waited-for process ended.
func processExit(state *os.ProcessState) childExit {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return childExit{signal: status.Signal()}
	}
	return childExit{code: state.ExitCode()}
}

// exitCodeOf maps how a command ended to the wrapper's exit code: its own code, or 128
// plus the signal number when a signal ended it.
func exitCodeOf(exit childExit) int {
	if exit.signal != 0 {
		return exitSignalBase + int(exit.signal)
	}
	return exit.code
}

// startErrorCode maps a failed start to 127 when the program is gone and 126 when it
// exists but cannot run.
func startErrorCode(err error) int {
	if errors.Is(err, fs.ErrNotExist) {
		return exitNotFound
	}
	return exitCannotExecute
}
