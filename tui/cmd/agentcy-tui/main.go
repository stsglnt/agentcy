// Command agentcy-tui is the human's terminal UI for agentcy. It talks to the
// running core over the operator protocol on the core's Unix socket. Start it with
// `agentcy ui`, which makes sure the core runs and then starts this program.
package main

import (
	"flag"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
)

// version is the release version. The Makefile sets it at build time with -ldflags.
var version = "dev"

// main parses the flags, then runs the UI until the user quits.
func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("agentcy-tui", version)
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "agentcy-tui:", err)
		os.Exit(1)
	}
}

// run resolves the current folder, which is the project folder, and the bridge data
// directory, and runs the program.
func run() error {
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		return fmt.Errorf("folder %s is not a directory", directory)
	}
	home, err := bridgeHome()
	if err != nil {
		return err
	}
	ui := newModel(NewClient(home), directory)
	ui.dataDir = home
	ui.viewer = systemViewer()
	ui.remote = remoteSession()
	ui.teams = newTeamStore(home)
	// Opened from a folder without chats, such as the home or data directory, the UI starts
	// on the workplace list so the human can reach any project's chats without a cd.
	ui.workplaces.openWhenEmpty = true
	_, err = tea.NewProgram(ui).Run()
	return err
}
