package approval

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Test identities of the Slack installation and the approver.
const (
	testApp     = "A0TESTAPP1"
	testTeam    = "T0TESTTEAM"
	testUser    = "U0APPROVER"
	testChannel = "D0OWNERDM1"
)

// fakeSlack records posted cards and their updates in memory.
type fakeSlack struct {
	mutex      sync.Mutex
	order      []string
	cards      map[string]Card
	updates    int
	failUpdate error
	failPost   error
}

func newFakeSlack() *fakeSlack {
	return &fakeSlack{cards: map[string]Card{}}
}

func (slack *fakeSlack) PostCard(_ context.Context, channel string, card Card) (string, string, error) {
	slack.mutex.Lock()
	defer slack.mutex.Unlock()
	if slack.failPost != nil {
		return "", "", slack.failPost
	}
	ts := fmt.Sprintf("1796470000.%06d", len(slack.order)+1)
	slack.order = append(slack.order, ts)
	slack.cards[ts] = card
	return channel, ts, nil
}

func (slack *fakeSlack) UpdateCard(_ context.Context, _, ts string, card Card) error {
	slack.mutex.Lock()
	defer slack.mutex.Unlock()
	if slack.failUpdate != nil {
		return slack.failUpdate
	}
	slack.cards[ts] = card
	slack.updates++
	return nil
}

// posted returns the timestamps of the posted cards in order.
func (slack *fakeSlack) posted() []string {
	slack.mutex.Lock()
	defer slack.mutex.Unlock()
	return append([]string(nil), slack.order...)
}

// text returns all plain text of the card at ts.
func (slack *fakeSlack) text(ts string) string {
	slack.mutex.Lock()
	defer slack.mutex.Unlock()
	data, _ := json.Marshal(slack.cards[ts].Blocks)
	return string(data)
}

// ref returns the request reference carried by the buttons of the card at ts.
func (slack *fakeSlack) ref(t *testing.T, ts string) string {
	t.Helper()
	slack.mutex.Lock()
	defer slack.mutex.Unlock()
	for _, block := range slack.cards[ts].Blocks {
		fields, _ := block.(map[string]any)
		if fields["type"] != "actions" {
			continue
		}
		elements := fields["elements"].([]any)
		return elements[0].(map[string]any)["value"].(string)
	}
	t.Fatalf("card %s has no buttons", ts)
	return ""
}

// waitFor polls condition until it holds or two seconds pass.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// testRig is a broker with a fake Slack and one enrolled project folder.
type testRig struct {
	t          *testing.T
	broker     *Broker
	store      *Store
	slack      *fakeSlack
	project    string
	ctx        context.Context
	cancel     context.CancelFunc
	disconnect context.CancelFunc
}

// newRig returns a rig whose providers hold requests for hold.
func newRig(t *testing.T, hold time.Duration) *testRig {
	t.Helper()
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	store, err := OpenStore(ctx, filepath.Join(t.TempDir(), DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}

	seconds := int(hold / time.Second)
	config := Config{
		Enabled:  true,
		Slack:    SlackIdentity{AppID: testApp, TeamID: testTeam, ApproverUserID: testUser},
		Projects: []string{project},
		Providers: map[string]ProviderSettings{
			ProviderClaude: {Enabled: true, HoldSeconds: seconds},
			ProviderCodex:  {Enabled: true, HoldSeconds: seconds},
		},
	}
	slack := newFakeSlack()
	socket, disconnect := context.WithCancel(ctx)
	broker := NewBroker(store, slack, config, testChannel, "test-mac", time.Now, BrokerPolicy{
		CurrentConfig: func() (Config, error) { return config, nil },
		SocketContext: func() context.Context { return socket },
		VerifiedHost:  func(HookMessage) bool { return true },
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		broker.maintain(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done; store.Close() })
	return &testRig{disconnect: disconnect, t: t, broker: broker, store: store, slack: slack, project: project, ctx: ctx, cancel: cancel}
}

// testHook plays one provider hook process connected to the broker.
type testHook struct {
	connection net.Conn
	replies    chan BrokerReply
	finished   chan struct{}
}

// hookInputJSON returns a PermissionRequest hook input for a Bash command.
func hookInputJSON(event, session, cwd, command string) json.RawMessage {
	input, _ := json.Marshal(map[string]any{
		"session_id": session, "turn_id": "turn-1", "cwd": cwd, "hook_event_name": event,
		"permission_mode": "default", "tool_name": "Bash",
		"tool_input": map[string]any{"command": command, "description": "harmless"},
	})
	return input
}

// startHook connects a hook for provider and sends its permission request. When ack is
// true the hook acknowledges a decision the way `agentcy approval-hook` does.
func (rig *testRig) startHook(provider, session, command string, ack bool) *testHook {
	return rig.startHookMessage(HookMessage{
		Event: EventPermission, Provider: provider, Host: "test host", DesktopHost: true,
		Input: hookInputJSON("PermissionRequest", session, rig.project, command),
	}, ack)
}

// startHookMessage connects a hook that sends message.
func (rig *testRig) startHookMessage(message HookMessage, ack bool) *testHook {
	client, server := net.Pipe()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		rig.broker.handleHook(rig.ctx, server)
		server.Close()
	}()
	hook := &testHook{connection: client, replies: make(chan BrokerReply, 1), finished: finished}
	line, _ := json.Marshal(message)
	go func() {
		client.Write(append(line, '\n'))
		reader := bufio.NewReader(client)
		data, err := reader.ReadBytes('\n')
		if err != nil {
			close(hook.replies)
			return
		}
		var reply BrokerReply
		json.Unmarshal(data, &reply)
		if ack && (reply.Decision == DecisionAllow || reply.Decision == DecisionDeny) {
			client.Write([]byte(`{"ack":"` + reply.ID + `"}` + "\n"))
		}
		hook.replies <- reply
	}()
	return hook
}

// reply waits for the hook's decision.
func (hook *testHook) reply(t *testing.T) BrokerReply {
	t.Helper()
	select {
	case reply, open := <-hook.replies:
		if !open {
			t.Fatal("hook connection closed without a reply")
		}
		return reply
	case <-time.After(3 * time.Second):
		t.Fatal("hook got no reply")
	}
	return BrokerReply{}
}

// pending reports whether the hook is still waiting.
func (hook *testHook) pending() bool {
	select {
	case <-hook.replies:
		return false
	default:
		return true
	}
}

// waitDone waits until the broker finished with the hook connection.
func (hook *testHook) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-hook.finished:
	case <-time.After(3 * time.Second):
		t.Fatal("broker kept the hook connection open")
	}
}

// card waits for the nth card (counting from 1) and returns its timestamp.
func (rig *testRig) card(n int) string {
	rig.t.Helper()
	waitFor(rig.t, fmt.Sprintf("card %d", n), func() bool {
		posted := rig.slack.posted()
		return len(posted) >= n && strings.Contains(rig.slack.text(posted[n-1]), ActionAllowOnce)
	})
	return rig.slack.posted()[n-1]
}

// click sends a button press on the card at ts with the given identity.
func (rig *testRig) clickAs(app, team, user, channel, ts, action, value string) error {
	payload, _ := json.Marshal(map[string]any{
		"type": "block_actions", "api_app_id": app,
		"team":      map[string]any{"id": team},
		"user":      map[string]any{"id": user, "name": "owner"},
		"container": map[string]any{"type": "message", "channel_id": channel, "message_ts": ts},
		"actions":   []any{map[string]any{"action_id": action, "value": value, "type": "button"}},
	})
	return rig.broker.HandleInteractive(rig.ctx, payload)
}

// click presses a button on the card at ts as the approver.
func (rig *testRig) click(ts, action string) {
	if err := rig.clickAs(testApp, testTeam, testUser, testChannel, ts, action, rig.slack.ref(rig.t, ts)); err != nil {
		rig.t.Fatal(err)
	}
}

// record returns the request shown by the card at ts.
func (rig *testRig) record(ts string) Record {
	rig.t.Helper()
	records, err := rig.store.Recent(context.Background(), 100)
	if err != nil {
		rig.t.Fatal(err)
	}
	for _, record := range records {
		if record.SlackTS == ts {
			return record
		}
	}
	rig.t.Fatalf("no request for card %s", ts)
	return Record{}
}

// waitCardText waits until the card at ts contains text.
func (rig *testRig) waitCardText(ts, text string) {
	rig.t.Helper()
	waitFor(rig.t, "card text "+text, func() bool { return strings.Contains(rig.slack.text(ts), text) })
}
