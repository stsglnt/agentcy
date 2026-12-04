package core

import (
	"context"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// Handler applies the conversation rules. The daemon validates each request line, checks
// the operator key, frames the reply, and runs waiting reads; the Handler does everything
// that touches a store. internal/conversation implements it.
//
// Contract for every method:
//
//   - The daemon calls methods from many goroutines at once, one per connection. The
//     Handler serialises its own store access (plan fix L9: one write mutex per store).
//   - now is the request time from Options.Now. Use it instead of reading the clock, so
//     tests can fix it.
//   - ctx ends when the daemon shuts down. Long store work may stop early.
//   - A returned *Rejection reaches the client as {"error": message}, like a ValueError in
//     the Python core. Any other error, and any panic, reaches the client as
//     "Core operation failed" and is logged without its text, so an error may hold paths
//     or SQL but never a token, code, key, or message body.
//   - Results are wire.Value objects, so field order is kept exactly as written.
//   - No method may hold a store connection or transaction after it returns. Waiting reads
//     call ReadPage again after each wake instead.
type Handler interface {
	// Member applies one validated member request and returns its result and the rooms to
	// wake. It is never called for a read with WaitSeconds above zero or for a listen: the
	// daemon runs those through OpenWait, ReadPage, and RecordDelivery or FinishListen.
	//
	// Port of Core.apply in core.py: after a committed write, Notify names the room of the
	// authenticated member, or of the joined conversation for "join". For "create",
	// validate the project folder with CheckCheckout before storing it.
	Member(ctx context.Context, request wire.Request, now time.Time) (Outcome, error)

	// Operator applies one validated operator request whose key the daemon has already
	// accepted. Port of Core.operate in core.py after its key check: resolve the checkout
	// with paths.WorkspaceKeyCache, list or search nothing for a checkout without a store,
	// and after a committed write of one of NOTIFYING_OPERATOR_ACTIONS name the request's
	// conversation in Notify.
	Operator(ctx context.Context, request wire.OperatorRequest, now time.Time) (Outcome, error)

	// OpenWait authenticates the token of a waiting read and returns the participant's
	// room and the sealed round deadline. The room names the store that holds the token;
	// the daemon passes it to ReadPage, RecordDelivery and FinishListen for the same wait.
	// It starts no transaction that outlives the call. Port of the first transaction of
	// wait_for_read in concurrency.py.
	OpenWait(ctx context.Context, request *wire.Read, now time.Time) (WaitStart, error)

	// ReadPage refreshes the participant and loads one page in the store of room, the room
	// that OpenWait returned, without recording token usage. The page is the result that the read returns, with the keys the daemon looks
	// at: "messages" (a list), and optionally "closed", "retired", "wake", "more", and
	// "round_deadline" (Unix seconds or null). Once a round deadline has passed, the page
	// must no longer carry it (repository.refresh_participant releases the round), or the
	// wait polls without sleeping until its own deadline, as in Python.
	// Port of read_page in concurrency.py.
	ReadPage(ctx context.Context, room Room, request *wire.Read, now time.Time) (WaitPage, error)

	// RecordDelivery records the estimated input tokens of a page that a waiting read
	// delivers, in the store of the room that OpenWait returned. The daemon calls it once per waiting read, only for a ready page with at
	// least one message. Port of _record_delivered_usage in concurrency.py.
	RecordDelivery(ctx context.Context, room Room, request *wire.Read, page wire.Value, now time.Time) error

	// FinishListen ends a listen request after its waiting read: it records the delivery
	// of page when deliver is true, as RecordDelivery does, and returns the caller's
	// status, as a status request does, in the store of the room that OpenWait returned.
	FinishListen(ctx context.Context, room Room, request *wire.Read, page wire.Value, deliver bool, now time.Time) (wire.Value, error)

	// OpenSession authenticates a shim session stream and returns its room and member ID.
	OpenSession(ctx context.Context, request *wire.Session, now time.Time) (WaitStart, error)

	// ResolveMemberPing authorizes a member ping and returns the target member's persisted
	// metadata before the daemon probes live hub state outside any transaction.
	ResolveMemberPing(ctx context.Context, request *wire.Ping, now time.Time) (PingTarget, error)

	// ResolveOperatorPing authorizes an operator ping and returns the target member's
	// persisted metadata before the daemon probes live hub state outside any transaction.
	ResolveOperatorPing(ctx context.Context, request *wire.OperatorPing, now time.Time) (PingTarget, error)

	// HasActiveWork reports whether any workspace store has an open conversation or a
	// pending assignment, stores of earlier processes included. The daemon exits after an
	// idle interval when it reports false. Port of Core.handle_timeout in core.py.
	HasActiveWork(ctx context.Context, now time.Time) (bool, error)
}

// Room names one conversation of one workspace. Waiting reads wait on it, and writes
// wake it.
type Room struct {
	Workspace    string
	Conversation string
}

// Outcome is the successful answer to one request.
type Outcome struct {
	// Result is sent as {"result": Result}. It is usually an object.
	Result wire.Value
	// Notify lists the rooms whose waiting reads all wake. The daemon wakes them after the
	// method returns, which must be after the write committed, and before it replies.
	Notify []Room
	// Added lists rooms whose only change that a waiting read can see is the messages
	// listed (port plan fix L3). Only the waiting reads that one of the messages concerns
	// wake. A write that might have changed anything else in a room names it in Notify.
	Added []AddedMessages
	// RevokeSessions closes open shim session streams after a reinvite, retire, relaunch,
	// or close commits. MemberID == 0 closes every session stream in Room.
	RevokeSessions []SessionTarget
}

// SessionTarget identifies one member's session streams in Room, or every stream in Room
// when MemberID is zero.
type SessionTarget struct {
	Room     Room
	MemberID int64
}

// AddedMessages is every message that one committed write added to a room.
type AddedMessages struct {
	Room     Room
	Messages []Message
}

// Message is what a waiting read needs to know about an added message to decide whether
// it must read its page again.
type Message struct {
	ID           int64
	Author       int64
	Recipient    int64
	HasRecipient bool
	// IsolatedBroadcast is a stored audience flag for a pool task or lifecycle event.
	IsolatedBroadcast bool
	// Kind is "" for a message without a kind.
	Kind string
}

// WakeFilter decides whether an added message makes a waiting read's page ready. It must
// give exactly the answer that reading the page again would give, and must be a
// comparable value that is safe to call from any goroutine.
type WakeFilter interface {
	Wakes(message Message) bool
}

// WaitPage is one page of a waiting read, its typed readiness metadata, and the filter
// for the reader as it read it.
type WaitPage struct {
	Page wire.Value
	// Filter is nil when every added message must wake the read.
	Filter        WakeFilter
	Ready         bool
	HasMessages   bool
	EndsSettle    bool
	RoundDeadline *int64
}

// WaitStart is what a waiting read or session stream needs before it joins the hub.
type WaitStart struct {
	Room     Room
	MemberID int64
	// RoundDeadline is the sealed round deadline in Unix seconds, or nil without one. The
	// wait wakes at this time even without a write, so the round can be released.
	RoundDeadline *int64
}

// PingTarget describes one member resolved from the store for an out-of-band ping.
type PingTarget struct {
	Room        Room
	MemberID    int64
	Label       string
	State       string
	LaunchState *string
	IdleSeconds *int64
}

// RoomPresence reports which member IDs of one room currently hold a waiting read or an
// open shim session stream in the daemon.
type RoomPresence struct {
	listening map[int64]bool
	connected map[int64]bool
}

// Listening reports whether memberID currently holds an active waiting read in the room.
func (presence RoomPresence) Listening(memberID int64) bool {
	return presence.listening[memberID]
}

// Connected reports whether memberID currently holds an open shim session or waiting read.
func (presence RoomPresence) Connected(memberID int64) bool {
	return presence.connected[memberID] || presence.listening[memberID]
}

// presenceSource looks up the live presence of one room.
type presenceSource interface {
	presence(room Room) RoomPresence
}

type presenceContextKey struct{}

// withPresence attaches a live presence source to ctx.
func withPresence(ctx context.Context, source presenceSource) context.Context {
	return context.WithValue(ctx, presenceContextKey{}, source)
}

// PresenceFromContext returns the live presence of room when ctx runs inside the daemon,
// or an empty RoomPresence in standalone store tests.
func PresenceFromContext(ctx context.Context, room Room) RoomPresence {
	source, ok := ctx.Value(presenceContextKey{}).(presenceSource)
	if !ok || source == nil {
		return RoomPresence{}
	}
	return source.presence(room)
}

// Rejection is a refusal whose message the client may see, such as
// "Invalid participant token". The message must not hold a secret.
type Rejection struct {
	Message string
}

// Error returns the message.
func (rejection *Rejection) Error() string { return rejection.Message }

// Reject returns a *Rejection with message.
func Reject(message string) error {
	return &Rejection{Message: message}
}
