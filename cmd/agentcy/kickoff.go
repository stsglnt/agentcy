package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// maxBriefFileBytes caps how much of the brief file the command reads. The core enforces
// the real brief limit and answers with its own error.
const maxBriefFileBytes = 64 * 1024

// defaultLeadName is the lead slot name when --lead is not given, as in the terminal UI.
const defaultLeadName = "Lead"

// kickoffUsage is the usage line of `agentcy kickoff`.
const kickoffUsage = "usage: agentcy kickoff --brief-file PATH|- [--workspace DIR] [--lead NAME] " +
	"[--worker NAME[=PLUGIN]]... [--open-invite]"

// operatorCaller sends one operator request. wire.OperatorClient implements it.
type operatorCaller interface {
	Call(ctx context.Context, action string, request any, result any) error
}

// workerSlot is one worker of the team. An empty plugin means a manual slot that an
// existing chat takes with its join prompt.
type workerSlot struct {
	name   string
	plugin string
}

// kickoffOptions holds the parsed arguments of `agentcy kickoff`.
type kickoffOptions struct {
	directory  string
	brief      string
	lead       string
	workers    []workerSlot
	openInvite bool
}

// kickoffCreateRequest is the operator_create request.
type kickoffCreateRequest struct {
	Directory  string   `json:"directory"`
	Brief      string   `json:"brief"`
	Lead       string   `json:"lead"`
	Invitees   []string `json:"invitees"`
	OpenInvite bool     `json:"open_invite,omitempty"`
}

// kickoffLaunchRequest is the operator_launch request.
type kickoffLaunchRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	Plugin       string `json:"plugin"`
}

// kickoffInvitation is one slot's join code and ready join prompt.
type kickoffInvitation struct {
	Participant string `json:"participant"`
	Role        string `json:"role"`
	JoinPrompt  string `json:"join_prompt"`
}

// kickoffCreated is the operator_create result.
type kickoffCreated struct {
	Conversation string              `json:"conversation"`
	Invitations  []kickoffInvitation `json:"invitations"`
	OpenInvite   *struct {
		JoinPrompt string `json:"join_prompt"`
	} `json:"open_invite"`
}

// kickoffPlugins is the operator_plugins result.
type kickoffPlugins struct {
	Plugins []struct {
		Name string `json:"name"`
	} `json:"plugins"`
}

// workerFlags collects repeated --worker values.
type workerFlags []workerSlot

// String returns the flag value for the flag package's help output.
func (workers *workerFlags) String() string { return "" }

// Set parses one NAME or NAME=PLUGIN value.
func (workers *workerFlags) Set(value string) error {
	name, plugin, hasPlugin := strings.Cut(value, "=")
	name, plugin = strings.TrimSpace(name), strings.TrimSpace(plugin)
	if name == "" || (hasPlugin && plugin == "") {
		return fmt.Errorf("worker %q must be NAME or NAME=PLUGIN", value)
	}
	*workers = append(*workers, workerSlot{name: name, plugin: plugin})
	return nil
}

// runKickoff creates a conversation with its team through the operator protocol, launches
// the plugin workers, and prints the join prompts of the manual slots.
func runKickoff(arguments []string) int {
	options, err := parseKickoffArguments(arguments, os.Stdin)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(kickoffUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\nagentcy kickoff: error: %s\n", kickoffUsage, err)
		return exitUsage
	}
	connection, err := connectCore(context.Background())
	if err != nil {
		return fail(fmt.Errorf("Cannot start the bridge core: %v", err))
	}
	connection.Close()
	dataDir, err := coreDataDir()
	if err != nil {
		return fail(err)
	}
	return kickoff(context.Background(), wire.NewOperatorClient(dataDir), options, os.Stdout, os.Stderr)
}

// parseKickoffArguments parses the flags and reads the brief. It returns flag.ErrHelp for
// --help.
func parseKickoffArguments(arguments []string, stdin io.Reader) (kickoffOptions, error) {
	workingDirectory, _ := os.Getwd()
	flags := flag.NewFlagSet("agentcy kickoff", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	workspace := flags.String("workspace", workingDirectory, "checkout the conversation belongs to")
	briefFile := flags.String("brief-file", "", "file that holds the brief, or - for standard input")
	lead := flags.String("lead", defaultLeadName, "name of the lead slot")
	openInvite := flags.Bool("open-invite", false, "also create one reusable join code")
	var workers workerFlags
	flags.Var(&workers, "worker", "worker slot as NAME (paste a join prompt) or NAME=PLUGIN (launch a plugin); repeat it")
	if err := flags.Parse(arguments); err != nil {
		return kickoffOptions{}, err
	}
	if flags.NArg() > 0 {
		return kickoffOptions{}, fmt.Errorf("unrecognized arguments: %v", flags.Args())
	}
	if *briefFile == "" {
		return kickoffOptions{}, errors.New("--brief-file is required")
	}
	if len(workers) == 0 && !*openInvite {
		return kickoffOptions{}, errors.New("add a --worker or set --open-invite")
	}
	brief, err := readBrief(*briefFile, stdin)
	if err != nil {
		return kickoffOptions{}, err
	}
	directory, err := workspaceDirectory(*workspace)
	if err != nil {
		return kickoffOptions{}, err
	}
	return kickoffOptions{
		directory:  directory,
		brief:      brief,
		lead:       strings.TrimSpace(*lead),
		workers:    workers,
		openInvite: *openInvite,
	}, nil
}

// readBrief reads the brief from a file, or from stdin for "-", and trims it.
func readBrief(path string, stdin io.Reader) (string, error) {
	source := stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return "", fmt.Errorf("cannot read the brief: %w", err)
		}
		defer file.Close()
		source = file
	}
	content, err := io.ReadAll(io.LimitReader(source, maxBriefFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("cannot read the brief: %w", err)
	}
	if len(content) > maxBriefFileBytes {
		return "", fmt.Errorf("the brief file exceeds %d bytes", maxBriefFileBytes)
	}
	brief := strings.TrimSpace(string(content))
	if brief == "" {
		return "", errors.New("the brief is empty")
	}
	return brief, nil
}

// workspaceDirectory resolves the checkout path and requires a directory.
func workspaceDirectory(workspace string) (string, error) {
	directory, err := paths.RealPath(workspace, true)
	if err != nil {
		return "", fmt.Errorf("Workspace not found: %s", workspace)
	}
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		return "", fmt.Errorf("Workspace is not a directory: %s", directory)
	}
	return directory, nil
}

// kickoff checks the plugin names, creates the conversation, launches the plugin workers,
// and prints the result. It returns 1 when the create or any launch fails.
func kickoff(ctx context.Context, client operatorCaller, options kickoffOptions, stdout, stderr io.Writer) int {
	if err := checkPlugins(ctx, client, options.workers); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	request := kickoffCreateRequest{
		Directory: options.directory, Brief: options.brief, Lead: options.lead,
		Invitees: []string{}, OpenInvite: options.openInvite,
	}
	for _, worker := range options.workers {
		request.Invitees = append(request.Invitees, worker.name)
	}
	var created kickoffCreated
	if err := client.Call(ctx, "operator_create", request, &created); err != nil {
		fmt.Fprintf(stderr, "Cannot create the conversation: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Created conversation %s.\n", created.Conversation)
	launched := map[string]bool{}
	status := 0
	for _, worker := range options.workers {
		if worker.plugin == "" {
			continue
		}
		launch := kickoffLaunchRequest{
			Directory: options.directory, Conversation: created.Conversation,
			Name: worker.name, Plugin: worker.plugin,
		}
		if err := client.Call(ctx, "operator_launch", launch, &struct{}{}); err != nil {
			fmt.Fprintf(stderr, "Cannot launch %s with %s: %v\n", worker.name, worker.plugin, err)
			status = 1
			continue
		}
		launched[strings.ToLower(worker.name)] = true
		fmt.Fprintf(stdout, "Launched %s with plugin %s.\n", worker.name, worker.plugin)
	}
	printJoinPrompts(stdout, created, launched)
	return status
}

// checkPlugins rejects a plugin name that the core does not list, before anything is
// created.
func checkPlugins(ctx context.Context, client operatorCaller, workers []workerSlot) error {
	needed := false
	for _, worker := range workers {
		needed = needed || worker.plugin != ""
	}
	if !needed {
		return nil
	}
	var listed kickoffPlugins
	if err := client.Call(ctx, "operator_plugins", struct{}{}, &listed); err != nil {
		return fmt.Errorf("Cannot list the plugins: %v", err)
	}
	configured := map[string]bool{}
	names := make([]string, 0, len(listed.Plugins))
	for _, plugin := range listed.Plugins {
		configured[plugin.Name] = true
		names = append(names, plugin.Name)
	}
	for _, worker := range workers {
		if worker.plugin != "" && !configured[worker.plugin] {
			if len(names) == 0 {
				return fmt.Errorf("Plugin %q is not configured. No plugins are configured", worker.plugin)
			}
			return fmt.Errorf("Plugin %q is not configured. Configured plugins: %s",
				worker.plugin, strings.Join(names, ", "))
		}
	}
	return nil
}

// printJoinPrompts prints the join prompt of each slot that a chat must take by hand. A
// launch reissues its slot's code, so launched slots are left out.
func printJoinPrompts(stdout io.Writer, created kickoffCreated, launched map[string]bool) {
	for _, invitation := range created.Invitations {
		if launched[strings.ToLower(invitation.Participant)] {
			continue
		}
		fmt.Fprintf(stdout, "\nJoin prompt for %s (%s):\n%s\n", invitation.Participant, invitation.Role, invitation.JoinPrompt)
	}
	if created.OpenInvite != nil {
		fmt.Fprintf(stdout, "\nOpen invite join prompt:\n%s\n", created.OpenInvite.JoinPrompt)
	}
}
