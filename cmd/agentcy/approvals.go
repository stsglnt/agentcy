package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witseko/agentcy/internal/approval"
	"github.com/witseko/agentcy/internal/paths"
)

// hookConnectTimeout bounds how long a hook waits for the broker socket. Without a
// running broker the hook prints nothing, and the desktop dialog decides alone.
const hookConnectTimeout = time.Second

// runApprovalHook handles permission requests from Claude Code and
// Codex. It forwards the hook input to the local broker and prints the broker's
// decision for the provider. Every failure prints nothing and exits 0, which leaves the
// request to the desktop dialog; the hook never allows on its own.
func runApprovalHook(arguments []string) int {
	flags := flag.NewFlagSet("approval-hook", flag.ContinueOnError)
	provider := flags.String("provider", "", "claude or codex")
	event := flags.String("event", approval.EventPermission, "permission or post-tool")
	if err := flags.Parse(arguments); err != nil {
		return exitUsage
	}
	host, desktop := hookHost(*provider)
	if !desktop || *event != approval.EventPermission {
		return 0
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, approval.MaxHookInputBytes+1))
	if err != nil || len(input) > approval.MaxHookInputBytes {
		return 0
	}
	dataDir, err := paths.DataDir(os.LookupEnv(paths.HomeVariable))
	if err != nil {
		return 0
	}
	connection, err := dialApprovalSocket(approval.PathsIn(dataDir))
	if err != nil {
		return 0
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(hookHold(dataDir, *provider))); err != nil {
		return 0
	}
	message := approval.HookMessage{Event: *event, Provider: *provider, Host: host, DesktopHost: desktop, Input: input}
	if err := writeJSONLine(connection, message); err != nil {
		return 0
	}
	go exitWhenOrphaned()
	reader := bufio.NewReader(connection)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return 0
	}
	var reply approval.BrokerReply
	if json.Unmarshal(line, &reply) != nil || reply.ID == "" {
		return 0
	}
	if reply.Decision != approval.DecisionAllow && reply.Decision != approval.DecisionDeny {
		return 0
	}
	if _, err := os.Stdout.Write(approval.HookOutput(reply.Decision, reply.Message)); err != nil {
		return 0
	}
	writeJSONLine(connection, map[string]string{"ack": reply.ID})
	return 0
}

// hookHold bounds the client even if the broker stalls before sending a reply.
func hookHold(dataDir, provider string) time.Duration {
	config, err := approval.LoadConfig(approval.PathsIn(dataDir).Config)
	if err != nil {
		return approval.MaxHold
	}
	return config.Hold(provider)
}

// dialApprovalSocket requires the same private directory as the broker and an
// owner-only socket at the expected path.
func dialApprovalSocket(files approval.Paths) (net.Conn, error) {
	if err := paths.CheckPrivateDirectory(files.Dir); err != nil {
		return nil, err
	}
	info, err := os.Lstat(files.Socket)
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Getuid() || info.Mode() != os.ModeSocket|0o600 {
		return nil, errors.New("approval broker socket must belong to you and have mode 0600")
	}
	return net.DialTimeout("unix", files.Socket, hookConnectTimeout)
}

// hookHost describes the provider build from the environment the provider gives its
// hooks, and reports whether the hook runs in a desktop app session.
func hookHost(provider string) (string, bool) {
	if provider == approval.ProviderClaude {
		label := "Claude Code " + claudeCodeVersion(os.Getenv("AI_AGENT"))
		desktopVersion := os.Getenv("CLAUDE_CODE_DESKTOP_APP_VERSION")
		desktop := os.Getenv("CLAUDE_CODE_ENTRYPOINT") == "claude-desktop"
		if desktop {
			label = "Claude Desktop " + desktopVersion + ", " + label
		}
		return label, desktop
	}
	// Codex hooks currently have no verified desktop-only provenance.
	return "", false
}

// claudeCodeVersion reads the version from AI_AGENT, for example
// "claude-code_2-1-335_agent" gives "2.1.335".
func claudeCodeVersion(agent string) string {
	parts := strings.Split(agent, "_")
	if len(parts) < 2 || parts[0] != "claude-code" {
		return "unknown"
	}
	return strings.ReplaceAll(parts[1], "-", ".")
}

// exitWhenOrphaned exits when the provider that started the hook is gone, so a hook
// never outlives its request.
func exitWhenOrphaned() {
	for {
		time.Sleep(time.Second)
		if os.Getppid() == 1 {
			os.Exit(0)
		}
	}
}

// writeJSONLine writes value as one JSON line.
func writeJSONLine(writer io.Writer, value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = writer.Write(append(line, '\n'))
	return err
}

// runApprovals dispatches `agentcy approvals serve|check|status`.
func runApprovals(arguments []string) int {
	if len(arguments) == 0 {
		fmt.Fprintln(os.Stderr, "usage: agentcy approvals serve|check|status")
		return exitUsage
	}
	dataDir, err := paths.DataDir(os.LookupEnv(paths.HomeVariable))
	if err != nil {
		return fail(err)
	}
	files := approval.PathsIn(dataDir)
	if err := paths.PrivateDirectory(files.Dir); err != nil {
		return fail(err)
	}
	switch arguments[0] {
	case "serve":
		return serveApprovals(files)
	case "check":
		return checkApprovals(files)
	case "status":
		return approvalStatus(files)
	}
	fmt.Fprintln(os.Stderr, "usage: agentcy approvals serve|check|status")
	return exitUsage
}

// connectSlack loads the configuration and tokens, verifies that the bot token belongs
// to the configured installation, and opens the approver's DM.
func connectSlack(ctx context.Context, files approval.Paths) (approval.Config, *approval.SlackClient, string, error) {
	config, err := approval.LoadConfig(files.Config)
	if err != nil {
		return approval.Config{}, nil, "", err
	}
	tokens, err := approval.LoadTokens(files.Tokens)
	if err != nil {
		return approval.Config{}, nil, "", err
	}
	slack := approval.NewSlackClient(tokens)
	if err := slack.VerifyInstallation(ctx, config.Slack); err != nil {
		return approval.Config{}, nil, "", err
	}
	if err := slack.CheckSocketMode(ctx, config.Slack.AppID); err != nil {
		return approval.Config{}, nil, "", err
	}
	channel, err := slack.OpenDM(ctx, config.Slack.ApproverUserID)
	if err != nil {
		return approval.Config{}, nil, "", err
	}
	return config, slack, channel, nil
}

// machineName returns the configured machine name or the host name.
func machineName(config approval.Config) string {
	if config.Machine != "" {
		return config.Machine
	}
	name, err := os.Hostname()
	if err != nil {
		return "this machine"
	}
	return name
}

// serveApprovals runs the broker in the foreground until SIGINT or SIGTERM.
func serveApprovals(files approval.Paths) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	lock, err := os.OpenFile(files.Lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fail(errors.New("an approval broker is already running"))
	}
	config, slack, channel, err := connectSlack(ctx, files)
	if err != nil {
		return fail(err)
	}
	store, err := approval.OpenStore(ctx, files.Database)
	if err != nil {
		return fail(err)
	}
	defer store.Close()
	broker := approval.NewBroker(store, slack, config, channel, machineName(config), time.Now, approval.BrokerPolicy{
		CurrentConfig: func() (approval.Config, error) { return approval.LoadConfig(files.Config) },
		SocketContext: slack.SocketContext,
		// Neither desktop has completed the live acceptance required to set VerifiedHost.
	})
	os.Remove(files.Socket)
	listener, err := net.Listen("unix", files.Socket)
	if err != nil {
		return fail(err)
	}
	defer os.Remove(files.Socket)
	if err := os.Chmod(files.Socket, 0o600); err != nil {
		return fail(err)
	}
	log.Printf("approvals: broker ready for %d project(s); socket %s", len(config.Projects), files.Socket)
	go slack.RunSocketMode(ctx, config.Slack.AppID, broker.HandleInteractive)
	if err := broker.Serve(ctx, listener); err != nil {
		return fail(err)
	}
	return 0
}

// checkApprovals verifies the setup and sends one test DM to the approver.
func checkApprovals(files approval.Paths) int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	config, slack, channel, err := connectSlack(ctx, files)
	if err != nil {
		return fail(err)
	}
	text := "agentcy approvals test from " + machineName(config) + ". If you see this, Slack approvals can reach you."
	card := approval.Card{Text: text, Blocks: []any{map[string]any{"type": "section", "text": map[string]any{"type": "plain_text", "text": text}}}}
	if _, _, err := slack.PostCard(ctx, channel, card); err != nil {
		return fail(err)
	}
	fmt.Printf("Sent a test DM to Slack user %s in workspace %s.\nEnrolled projects:\n", config.Slack.ApproverUserID, config.Slack.TeamID)
	for _, project := range config.Projects {
		fmt.Println("  " + project)
	}
	fmt.Println("Commands from these folders will be shown in full in that DM.")
	return 0
}

// approvalStatus prints the newest requests and how each ended.
func approvalStatus(files approval.Paths) int {
	ctx := context.Background()
	store, err := approval.OpenStore(ctx, files.Database)
	if err != nil {
		return fail(err)
	}
	defer store.Close()
	records, err := store.Recent(ctx, 20)
	if err != nil {
		return fail(err)
	}
	for _, record := range records {
		fmt.Printf("%s  %s  %-6s  session %s  %-16s delivery=%-13s %q\n",
			record.CreatedAt.Format(time.DateTime), record.ID[:8], record.Action.Provider,
			record.Action.SessionID[:min(8, len(record.Action.SessionID))], record.State, record.Delivery,
			record.Action.Command)
	}
	return 0
}
