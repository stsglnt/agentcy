package conversation

import (
	"context"
	"database/sql"

	"github.com/witseko/agentcy/internal/core"
)

// readerFilter is the wake rule of one waiting read (port plan fix L3). It answers from
// an added message alone the question that reading the page again would answer: does
// the message make the page ready? It mirrors the SQL of a read: the message must be
// unread for the reader (unreadFilter) and wake it (wakeColumn). A close, a retirement
// or a released round are structural writes, which wake every reader without asking.
type readerFilter struct {
	member   int64
	leader   bool
	isolated bool
	after    int64
	// managers is an array, not a slice, because the hub compares filters with != and a
	// slice would make that comparison panic.
	managers [maxManagers]int64
}

// readerFilter must stay comparable (see managers).
var _ = readerFilter{} == readerFilter{}

// newReaderFilter returns the filter of a member reading a non-isolated room after a
// cursor.
func newReaderFilter(member *participant, after int64) readerFilter {
	return readerFilter{member: member.ID, leader: isLeader(member.Role), after: after}
}

// readerFilterFor returns the wake filter of a member reading after a cursor, loading
// the room's leader/human IDs when the room runs in isolated mode.
func readerFilterFor(ctx context.Context, tx *sql.Tx, member *participant, after int64) (readerFilter, error) {
	isolated, err := IsRoomIsolated(ctx, tx, member.Room)
	if err != nil {
		return readerFilter{}, err
	}
	filter := readerFilter{
		member:   member.ID,
		leader:   isLeader(member.Role),
		isolated: isolated,
		after:    after,
	}
	if isolated && !filter.leader {
		filter.managers, err = roomManagerIDs(ctx, tx, member.Room)
		if err != nil {
			return readerFilter{}, err
		}
	}
	return filter, nil
}

// Wakes reports whether message is unread for the reader and wakes it.
func (filter readerFilter) Wakes(message core.Message) bool {
	return filter.unread(message) && filter.wakes(message)
}

// unread mirrors unreadFilter: from cursor zero everything, after it only other
// members' messages plus events and released proposals.
func (filter readerFilter) unread(message core.Message) bool {
	if message.ID <= filter.after {
		return false
	}
	return filter.after == 0 || message.Author != filter.member ||
		message.Kind == eventKind || message.Kind == kindProposal
}

// wakes mirrors wakeColumn: a lead or co-lead wakes for every message; in isolated mode
// a worker wakes only for messages addressed to it or unaddressed leader/human tasks and
// events; otherwise a worker wakes for addressed messages and unaddressed non-blocker,
// non-event messages.
func (filter readerFilter) wakes(message core.Message) bool {
	if filter.leader {
		return true
	}
	if filter.isolated {
		return filter.isolatedWakes(message)
	}
	if message.HasRecipient {
		return message.Recipient == filter.member
	}
	return message.Kind != kindBlocker && message.Kind != eventKind
}

// isolatedWakes mirrors isolatedWake for a non-leader worker in an isolated room.
func (filter readerFilter) isolatedWakes(message core.Message) bool {
	if message.HasRecipient {
		return message.Recipient == filter.member
	}
	return filter.isManager(message.Author) && (message.Kind == kindTask || message.Kind == eventKind)
}

// isManager reports whether author is a leader or human recorded on this filter.
func (filter readerFilter) isManager(author int64) bool {
	if author == 0 {
		return false
	}
	for _, id := range filter.managers {
		if id == 0 {
			return false
		}
		if id == author {
			return true
		}
	}
	return false
}

const selectAddedMessages = `SELECT message.id, message.author, message.recipient, message.kind 
FROM message 
WHERE message.room = ? AND message.id > ? ORDER BY message.id`

// addedMessages returns the messages of a room after message ID after, which inside a
// write transaction are the messages that the transaction added.
func addedMessages(ctx context.Context, tx *sql.Tx, room string, after int64) ([]core.Message, error) {
	rows, err := tx.QueryContext(ctx, selectAddedMessages, room, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []core.Message
	for rows.Next() {
		var message core.Message
		var recipient sql.NullInt64
		var kind sql.NullString
		if err := rows.Scan(&message.ID, &message.Author, &recipient, &kind); err != nil {
			return nil, err
		}
		message.Recipient, message.HasRecipient = recipient.Int64, recipient.Valid
		message.Kind = kind.String
		messages = append(messages, message)
	}
	return messages, rows.Err()
}
