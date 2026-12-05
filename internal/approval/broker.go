package approval

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"reflect"
	"sync"
	"time"
)

// Timeouts of the hook connection.
const (
	hookReadTimeout = 5 * time.Second
	hookAckTimeout  = 5 * time.Second
	postCardTimeout = 10 * time.Second
)

// Decisions the broker sends to the hook. "none" lets the provider's own dialog decide.
const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
	DecisionNone  = "none"
)

// denyMessage is what the provider tells the model after a Slack denial.
const denyMessage = "The owner denied this command in Slack."

// HookMessage is the one line `agentcy approval-hook` sends to the broker.
type HookMessage struct {
	Event    string `json:"event"`
	Provider string `json:"provider"`
	// Host names the provider build, for example "Claude Desktop 18.35363.2, Claude Code 2.1.335".
	Host string `json:"host"`
	// DesktopHost is true when the hook ran inside a desktop app session.
	DesktopHost bool            `json:"desktop_host"`
	Input       json.RawMessage `json:"input"`
}

// BrokerReply is the broker's answer line to the hook.
type BrokerReply struct {
	Decision string `json:"decision"`
	ID       string `json:"id,omitempty"`
	Message  string `json:"message,omitempty"`
}

// hookAck is the hook's line after it printed a decision for the provider.
type hookAck struct {
	Ack string `json:"ack"`
}

// Notifier posts and updates cards. SlackClient implements it; tests use a fake.
type Notifier interface {
	PostCard(ctx context.Context, channel string, card Card) (string, string, error)
	UpdateCard(ctx context.Context, channel, ts string, card Card) error
}

// Broker holds live approval requests and settles each with the first authorized
// decision. Create it with NewBroker.
type Broker struct {
	store   *Store
	slack   Notifier
	config  Config
	channel string
	machine string
	now     func() time.Time
	policy  BrokerPolicy

	mutex        sync.Mutex
	live         map[string]chan struct{}
	wake         chan struct{}
	receipts     map[string]string
	wait         sync.WaitGroup
	grantMutex   sync.Mutex
	grantChanged bool
}

// BrokerPolicy supplies the current grant and validates a provider hook's provenance.
type BrokerPolicy struct {
	CurrentConfig func() (Config, error)
	SocketContext func() context.Context
	// VerifiedHost must establish the app, build, permission mode, and prompt scope.
	VerifiedHost func(HookMessage) bool
}

// NewBroker returns a broker that posts cards to the owner's DM channel.
func NewBroker(store *Store, slack Notifier, config Config, channel, machine string, now func() time.Time, policy BrokerPolicy) *Broker {
	return &Broker{
		store: store, slack: slack, config: config, channel: channel, machine: machine, now: now, policy: policy,
		live: map[string]chan struct{}{}, wake: make(chan struct{}, 1), receipts: make(map[string]string),
	}
}

// Serve accepts hook connections on listener until ctx ends, then waits for open
// requests to finish. An open request ends as interrupted and its hook falls back to
// the desktop dialog.
func (broker *Broker) Serve(ctx context.Context, listener net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	maintenanceDone := make(chan struct{})
	go func() {
		defer close(maintenanceDone)
		broker.maintain(ctx)
	}()
	defer func() {
		cancel()
		<-maintenanceDone
	}()

	go func() {
		<-ctx.Done()
		listener.Close()
	}()
	for {
		connection, err := listener.Accept()
		if err != nil {
			stopping := ctx.Err() != nil
			cancel()
			broker.wait.Wait()
			if stopping {
				return nil
			}
			return err
		}
		broker.wait.Add(1)
		go func() {
			defer broker.wait.Done()
			defer connection.Close()
			broker.handleHook(ctx, connection)
		}()
	}
}

// handleHook reads one hook message and answers it.
func (broker *Broker) handleHook(ctx context.Context, connection net.Conn) {
	connection.SetReadDeadline(broker.now().Add(hookReadTimeout))
	reader := bufio.NewReaderSize(connection, 64<<10)
	line, err := readLine(reader, MaxHookInputBytes+64<<10)
	if err != nil {
		return
	}
	var message HookMessage
	if err := json.Unmarshal(line, &message); err != nil {
		return
	}
	connection.SetReadDeadline(time.Time{})
	socket := broker.policy.SocketContext
	if socket == nil {
		writeReply(connection, BrokerReply{Decision: DecisionNone})
		return
	}
	socketContext := socket()
	if socketContext == nil || socketContext.Err() != nil {
		writeReply(connection, BrokerReply{Decision: DecisionNone})
		return
	}
	record, ok := broker.newRequest(message)
	if !ok {
		writeReply(connection, BrokerReply{Decision: DecisionNone})
		return
	}

	decided := broker.register(record.ID)
	defer func() {
		broker.unregister(record.ID)
		broker.wakeMaintenance()
	}()
	if err := broker.store.Insert(ctx, record); err != nil {
		log.Printf("approvals: cannot record request: %v", err)
		writeReply(connection, BrokerReply{Decision: DecisionNone})
		return
	}
	if err := broker.publishCard(ctx, socketContext, record); err != nil {
		log.Printf("approvals: request %s not offered in Slack: %v", record.ID, err)
		broker.finish(context.WithoutCancel(ctx), record.ID, StateNotSent)
		writeReply(connection, BrokerReply{Decision: DecisionNone})
		return
	}
	broker.wakeMaintenance()
	broker.settle(ctx, socketContext, connection, reader, record, decided)
}

// newRequest builds an offer for a verified and enrolled hook.
func (broker *Broker) newRequest(message HookMessage) (Record, bool) {
	hold := broker.config.Hold(message.Provider)
	if hold == 0 || !message.DesktopHost || message.Event != EventPermission ||
		broker.policy.VerifiedHost == nil || !broker.policy.VerifiedHost(message) || !broker.currentGrant() {
		return Record{}, false
	}
	action, err := ParseAction(message.Provider, EventPermission, message.Input)
	if err != nil {
		log.Printf("approvals: %s request stays in the app", message.Provider)
		return Record{}, false
	}
	project := broker.config.ProjectFor(action.Cwd)
	if project == "" || !visiblePath(project) {
		return Record{}, false
	}
	now := broker.now()
	return Record{
		ID: randomHex(16), Ref: randomRef(), Action: action, Project: project, Host: message.Host,
		ActionDigest: action.Digest(), CreatedAt: now, DeadlineAt: now.Add(hold), State: StatePending,
	}, true
}

// publishCard posts an inert placeholder. Only maintenance can publish buttons,
// after SQLite records the message binding and the broker registers the hook.
func (broker *Broker) publishCard(ctx, socketContext context.Context, record Record) error {
	postContext, cancel := context.WithDeadline(ctx, minTime(record.DeadlineAt, broker.now().Add(postCardTimeout)))
	defer cancel()
	stop := context.AfterFunc(socketContext, cancel)
	defer stop()
	channel, ts, err := broker.slack.PostCard(postContext, broker.channel, waitingCard())
	if err != nil {
		return err
	}
	if channel != broker.channel || ts == "" {
		return errors.New("Slack did not return the expected message binding")
	}
	return broker.store.SetCard(postContext, record.ID, channel, ts)
}

// settle waits for a decision, closure, expiry, or loss of the broker or Slack connection.
func (broker *Broker) settle(ctx, socketContext context.Context, connection net.Conn, reader *bufio.Reader, record Record, decided <-chan struct{}) {
	lines := readHookAck(reader)
	deadline := time.NewTimer(record.DeadlineAt.Sub(broker.now()))
	defer deadline.Stop()
	background := context.WithoutCancel(ctx)
	state := StateInterrupted
	select {
	case <-decided:
		if ctx.Err() == nil && socketContext.Err() == nil && broker.now().Before(record.DeadlineAt) {
			broker.deliver(background, connection, lines, record)
			return
		}
	case <-lines:
		broker.finish(background, record.ID, StateResolvedAtHost)
		return
	case <-deadline.C:
		state = StateExpired
	case <-ctx.Done():
	case <-socketContext.Done():
	}
	broker.finish(background, record.ID, state)
	writeReply(connection, BrokerReply{Decision: DecisionNone})
}

// finish closes a pending request or records that a concurrent claim was never sent.
func (broker *Broker) finish(ctx context.Context, id, state string) {
	ended, err := broker.store.End(ctx, id, state)
	if err != nil {
		log.Printf("approvals: request %s could not close: %v", id, err)
		return
	}
	if !ended {
		broker.recordDelivery(ctx, id, DeliveryNotDelivered)
	}
}

// deliver returns a decision to its hook before the request deadline.
func (broker *Broker) deliver(ctx context.Context, connection net.Conn, lines <-chan []byte, request Record) {
	record, err := broker.store.Get(ctx, request.ID)
	if err != nil {
		log.Printf("approvals: request %s could not read decision: %v", request.ID, err)
		return
	}
	reply := BrokerReply{Decision: DecisionNone, ID: record.ID}
	switch record.State {
	case StateAllowed:
		reply.Decision = DecisionAllow
	case StateDenied:
		reply.Decision, reply.Message = DecisionDeny, denyMessage
	default:
		writeReply(connection, reply)
		return
	}
	if !broker.recordDelivery(ctx, record.ID, DeliverySent) {
		broker.recordDelivery(ctx, record.ID, DeliveryNotDelivered)
		writeReply(connection, BrokerReply{Decision: DecisionNone})
		return
	}
	if !broker.now().Before(request.DeadlineAt) {
		broker.recordDelivery(ctx, record.ID, DeliveryNotDelivered)
		return
	}
	if err := writeReplyBefore(connection, reply, minTime(request.DeadlineAt, broker.now().Add(hookAckTimeout))); err != nil {
		broker.recordDelivery(ctx, record.ID, DeliveryNotDelivered)
		return
	}
	delivery := DeliveryUnknown
	select {
	case line := <-lines:
		var ack hookAck
		if json.Unmarshal(line, &ack) == nil && ack.Ack == record.ID {
			delivery = DeliveryDelivered
		}
	case <-time.After(hookAckTimeout):
	}
	broker.recordDelivery(ctx, record.ID, delivery)
}

// recordDelivery logs a receipt only after SQLite records it.
func (broker *Broker) recordDelivery(ctx context.Context, id, delivery string) bool {
	if err := broker.store.SetDelivery(ctx, id, delivery); err != nil {
		log.Printf("approvals: request %s could not record delivery: %v", id, err)
		if delivery != DeliverySent {
			broker.mutex.Lock()
			broker.receipts[id] = delivery
			broker.mutex.Unlock()
		}
		return false
	}
	return true
}

// HandleInteractive returns an error when Slack should leave the envelope unacknowledged.
func (broker *Broker) HandleInteractive(ctx context.Context, payload json.RawMessage) error {
	click, err := ParseClick(payload)
	if err != nil {
		return nil
	}
	state, ok := map[string]string{
		ActionAllowOnce: StateAllowed, ActionDeny: StateDenied, ActionAnswerInApp: StateReleased,
	}[click.ActionID]
	if !ok || !broker.matchIdentity(click) {
		return nil
	}
	record, err := broker.store.GetByRef(ctx, click.Value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read approval for click: %w", err)
	}
	if click.ChannelID != broker.channel || click.ChannelID != record.SlackChannel || click.MessageTS != record.SlackTS {
		return nil
	}
	decided := broker.liveDecision(record.ID)
	if decided == nil || !broker.currentGrant() || broker.config.ProjectFor(record.Action.Cwd) != record.Project {
		return nil
	}
	won, err := broker.store.Claim(ctx, record.ID, state, Clicker{click.AppID, click.TeamID, click.UserID}, broker.now())
	if err != nil {
		return fmt.Errorf("persist approval decision: %w", err)
	}
	if won {
		close(decided)
		broker.wakeMaintenance()
	}
	return nil
}

// matchIdentity verifies the Slack app, workspace, and approver.
func (broker *Broker) matchIdentity(click Click) bool {
	slack := broker.config.Slack
	return click.AppID == slack.AppID && click.TeamID == slack.TeamID && click.UserID == slack.ApproverUserID
}

// liveDecision returns the decision signal for a registered hook.
func (broker *Broker) liveDecision(id string) chan struct{} {
	broker.mutex.Lock()
	defer broker.mutex.Unlock()
	return broker.live[id]
}

// currentGrant invalidates this broker's grants when the configuration changes.
func (broker *Broker) currentGrant() bool {
	broker.grantMutex.Lock()
	defer broker.grantMutex.Unlock()
	if broker.grantChanged || broker.policy.CurrentConfig == nil {
		return false
	}
	config, err := broker.policy.CurrentConfig()
	broker.grantChanged = err != nil || !reflect.DeepEqual(config, broker.config)
	return !broker.grantChanged
}

// register marks a request as waiting in this process and returns the channel that a
// winning Slack decision closes.
func (broker *Broker) register(id string) chan struct{} {
	decided := make(chan struct{})
	broker.mutex.Lock()
	broker.live[id] = decided
	broker.mutex.Unlock()
	return decided
}

// unregister forgets a request that stopped waiting.
func (broker *Broker) unregister(id string) {
	broker.mutex.Lock()
	delete(broker.live, id)
	broker.mutex.Unlock()
}

// readLine reads one newline-terminated line of at most limit bytes.
func readLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > limit {
			return nil, errors.New("line too long")
		}
		if !isPrefix {
			return line, nil
		}
	}
}

// readHookAck reads the optional acknowledgement. EOF signals that the hook closed.
func readHookAck(reader *bufio.Reader) <-chan []byte {
	lines := make(chan []byte, 1)
	go func() {
		defer close(lines)
		if line, err := readLine(reader, 4<<10); err == nil {
			lines <- line
		}
	}()
	return lines
}

// writeReply writes a reply with a short default deadline.
func writeReply(connection net.Conn, reply BrokerReply) error {
	return writeReplyBefore(connection, reply, time.Now().Add(hookAckTimeout))
}

// writeReplyBefore bounds the complete reply by deadline.
func writeReplyBefore(connection net.Conn, reply BrokerReply, deadline time.Time) error {
	line, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	if err := connection.SetWriteDeadline(deadline); err != nil {
		return err
	}
	_, err = connection.Write(append(line, '\n'))
	return err
}

// minTime returns the earlier of two deadlines.
func minTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

// randomHex returns n random bytes as hex.
func randomHex(n int) string {
	buffer := make([]byte, n)
	rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

// randomRef returns the opaque, unguessable reference that a card's buttons carry.
func randomRef() string {
	buffer := make([]byte, 24)
	rand.Read(buffer)
	return base64.RawURLEncoding.EncodeToString(buffer)
}
