package main

// This file runs the granted child command on a locked OS thread, sets its scheduling
// priority, forwards termination signals, and maps its exit status to the wrapper's code.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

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
