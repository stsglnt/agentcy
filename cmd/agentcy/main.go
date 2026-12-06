// Command agentcy is the per-chat MCP shim of the agentcy bridge, the core daemon, the
// fresh worker, the launcher of the terminal UI, the team kickoff command, the conversation
// reader, the conversation export, the store list, the station run wrapper and the station
// load view, the Cursor registration and hooks, the Claude Code hook and its registration,
// the Codex hook and its registration, the command that registers the server in Z.ai
// ZCode, and the Slack approval hook and broker. It accepts the flags of the
// Python command (the former Python core's tools/cli.py) so existing host registrations
// keep working.
package main

import (
	"fmt"
	"os"
	"syscall"
)

// version is the agentcy release, set at build time with -ldflags "-X main.version=...".
var version = "0.0.0-dev"

// exitUsage is argparse's exit code for a usage error.
const exitUsage = 2

// main dispatches to the subcommand and exits with its status.
func main() {
	os.Exit(run(os.Args[1:]))
}

// run dispatches on the first argument and returns the exit status.
func run(arguments []string) int {
	// Files and sockets this process creates are private to the user.
	syscall.Umask(0o077)
	if len(arguments) > 0 {
		switch arguments[0] {
		case "ui":
			return runUI(arguments[1:])
		case "show":
			return runShow(arguments[1:])
		case "export":
			return runExport(arguments[1:])
		case "kickoff":
			return runKickoff(arguments[1:])
		case "stores":
			return runStores(arguments[1:])
		case "run":
			return runRun(arguments[1:])
		case "station":
			return runStation(arguments[1:])
		case "fresh-worker":
			return runFreshWorker(arguments[1:])
		case "core":
			return runCore(arguments[1:])
		case "cursor-hook":
			return runCursorHook(arguments[1:])
		case "register-cursor":
			return runRegisterCursor(arguments[1:])
		case "register-zcode":
			return runRegisterZcode(arguments[1:])
		case "approval-hook":
			return runApprovalHook(arguments[1:])
		case "approvals":
			return runApprovals(arguments[1:])
		case "claude-hook":
			return runClaudeHook(arguments[1:])
		case "register-claude-hook":
			return runRegisterClaudeHook(arguments[1:])
		case "codex-hook":
			return runCodexHook(arguments[1:])
		case "register-codex-hook":
			return runRegisterCodexHook(arguments[1:])
		}
	}
	return runShim(arguments)
}

// fail prints an error the way the Python command does and returns status 1.
func fail(err error) int {
	fmt.Fprintln(os.Stderr, err)
	return 1
}
