package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/approval"
	"github.com/witseko/agentcy/internal/paths"
)

// cardSlack hands the first actionable card to the test.
type cardSlack struct {
	posted chan approval.Card
}

func (slack *cardSlack) PostCard(_ context.Context, channel string, _ approval.Card) (string, string, error) {
	return channel, "1796470000.000001", nil
}

func (slack *cardSlack) UpdateCard(_ context.Context, _, _ string, card approval.Card) error {
	select {
	case slack.posted <- card:
	default:
	}
	return nil
}

// shortHome returns a private AGENTCY_HOME short enough for a Unix socket path.
func shortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "agentcy-hook-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv(paths.HomeVariable, home)
	return home
}

// runHookWithInput runs the hook with input on stdin and returns its status and stdout.
func runHookWithInput(t *testing.T, input string, arguments ...string) (chan int, chan string) {
	t.Helper()
	stdinReader, stdinWriter, _ := os.Pipe()
	stdoutReader, stdoutWriter, _ := os.Pipe()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinReader, stdoutWriter
	t.Cleanup(func() { os.Stdin, os.Stdout = oldStdin, oldStdout })
	stdinWriter.WriteString(input)
	stdinWriter.Close()
	status := make(chan int, 1)
	output := make(chan string, 1)
	go func() {
		status <- runApprovalHook(arguments)
		stdoutWriter.Close()
	}()
	go func() {
		data, _ := io.ReadAll(stdoutReader)
		output <- string(data)
	}()
	return status, output
}

func TestApprovalHookPrintsTheSlackDecisionForClaudeDesktop(t *testing.T) {
	home := shortHome(t)
	dataDir, err := paths.DataDir(home, true)
	if err != nil {
		t.Fatal(err)
	}
	files := approval.PathsIn(dataDir)
	paths.PrivateDirectory(files.Dir)
	project, _ := filepath.EvalSymlinks(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := approval.OpenStore(ctx, files.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	config := approval.Config{
		Enabled:   true,
		Slack:     approval.SlackIdentity{AppID: "A0TESTAPP1", TeamID: "T0TESTTEAM", ApproverUserID: "U0APPROVER"},
		Projects:  []string{project},
		Providers: map[string]approval.ProviderSettings{approval.ProviderClaude: {Enabled: true}},
	}
	slack := &cardSlack{posted: make(chan approval.Card, 1)}
	broker := approval.NewBroker(store, slack, config, "D0OWNERDM1", "test-mac", time.Now, approval.BrokerPolicy{
		CurrentConfig: func() (approval.Config, error) { return config, nil },
		SocketContext: func() context.Context { return ctx },
		VerifiedHost: func(message approval.HookMessage) bool {
			return message.Provider == approval.ProviderClaude
		},
	})
	listener, err := net.Listen("unix", files.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(files.Socket, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		broker.Serve(ctx, listener)
	}()
	defer func() { cancel(); <-done }()

	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
	t.Setenv("CLAUDE_CODE_DESKTOP_APP_VERSION", "18.35363.2")
	t.Setenv("AI_AGENT", "claude-code_2-1-335_agent")
	input, _ := json.Marshal(map[string]any{
		"session_id": "9934e190", "cwd": project, "hook_event_name": "PermissionRequest",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "touch marker.txt"},
	})
	status, output := runHookWithInput(t, string(input), "--provider", "claude")

	var card approval.Card
	select {
	case card = <-slack.posted:
	case <-time.After(3 * time.Second):
		t.Fatal("no card was posted")
	}
	blocks, _ := json.Marshal(card.Blocks)
	if !strings.Contains(string(blocks), "Claude Desktop 18.35363.2, Claude Code 2.1.335") {
		t.Fatalf("card does not name the desktop build: %s", blocks)
	}
	var ref string
	for _, block := range card.Blocks {
		if fields := block.(map[string]any); fields["type"] == "actions" {
			ref = fields["elements"].([]any)[0].(map[string]any)["value"].(string)
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"type": "block_actions", "api_app_id": "A0TESTAPP1", "team": map[string]any{"id": "T0TESTTEAM"},
		"user":      map[string]any{"id": "U0APPROVER"},
		"container": map[string]any{"channel_id": "D0OWNERDM1", "message_ts": "1796470000.000001"},
		"actions":   []any{map[string]any{"action_id": approval.ActionAllowOnce, "value": ref}},
	})
	if err := broker.HandleInteractive(ctx, payload); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-status:
		if code != 0 {
			t.Fatalf("hook exit %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hook did not answer")
	}
	if got := <-output; got != string(approval.HookOutput("allow", "")) {
		t.Fatalf("hook printed %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	records, _ := store.Recent(context.Background(), 1)
	if len(records) != 1 || records[0].Delivery != approval.DeliveryDelivered {
		t.Fatalf("records %+v, want one delivered decision", records)
	}
}

func TestApprovalHookWithoutABrokerLeavesTheDialogAlone(t *testing.T) {
	shortHome(t)
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
	status, output := runHookWithInput(t, `{"tool_name":"Bash"}`, "--provider", "claude")
	if code := <-status; code != 0 {
		t.Fatalf("hook exit %d", code)
	}
	if got := <-output; got != "" {
		t.Fatalf("hook printed %q without a broker", got)
	}
}

func TestClaudeCodeVersionFromAIAgent(t *testing.T) {
	cases := map[string]string{"claude-code_2-1-335_agent": "2.1.335", "": "unknown", "other_1_x": "unknown"}
	for agent, want := range cases {
		if got := claudeCodeVersion(agent); got != want {
			t.Errorf("%q gave %q, want %q", agent, got, want)
		}
	}
}

func TestApprovalHookRejectsUnverifiedCodexOrigin(t *testing.T) {
	if host, desktop := hookHost(approval.ProviderCodex); desktop || host != "" {
		t.Fatalf("Codex was identified as a desktop host: %q", host)
	}
}

func TestApprovalSocketRequiresPrivateDirectory(t *testing.T) {
	files := approval.PathsIn(shortHome(t))
	directory := t.TempDir()
	if err := os.Symlink(directory, files.Dir); err != nil {
		t.Fatal(err)
	}
	connection, err := dialApprovalSocket(files)
	if err != paths.ErrDataDirUnsafe {
		if connection != nil {
			connection.Close()
		}
		t.Fatalf("redirected approval directory returned %v", err)
	}
}

func TestApprovalHookFallsBackWhenConnectedBrokerStalls(t *testing.T) {
	home := shortHome(t)
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
	dataDir, err := paths.DataDir(home, true)
	if err != nil {
		t.Fatal(err)
	}
	files := approval.PathsIn(dataDir)
	if err := paths.PrivateDirectory(files.Dir); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(approval.Config{
		Enabled:  true,
		Projects: []string{dataDir},
		Slack:    approval.SlackIdentity{AppID: "A0TESTAPP1", TeamID: "T0TESTTEAM", ApproverUserID: "U0APPROVER"},
		Providers: map[string]approval.ProviderSettings{
			approval.ProviderClaude: {Enabled: true, HoldSeconds: 10},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Config, config, 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", files.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(files.Socket, 0o600); err != nil {
		t.Fatal(err)
	}
	status, output := runHookWithInput(t, `{"tool_name":"Bash"}`, "--provider", "claude")
	if err := listener.(*net.UnixListener).SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	connection, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	select {
	case code := <-status:
		if code != 0 || <-output != "" {
			t.Fatalf("stalled broker did not fall back, hook exit %d", code)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("stalled broker exceeded the configured ten-second hold")
	}
}
