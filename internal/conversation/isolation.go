package conversation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
)

// isolatedPeerPostError is returned when a non-leader worker addresses another non-leader
// worker in an isolated conversation.
const isolatedPeerPostError = "Isolated conversations share findings through the knowledge base; address a lead or omit recipient"

// Auxiliary tables created lazily on v15 workspace stores so existing databases open
// without a schema version bump.
const (
	createConversationModeTable = `CREATE TABLE IF NOT EXISTS conversation_mode (
	room VARCHAR PRIMARY KEY,
	isolated INTEGER NOT NULL DEFAULT 0
)`
	createMessageSupersedesTable = `CREATE TABLE IF NOT EXISTS message_supersedes (
	message_id INTEGER PRIMARY KEY,
	supersedes_id INTEGER NOT NULL,
	room VARCHAR NOT NULL
)`
	createMessageSupersedesIndex = `CREATE INDEX IF NOT EXISTS message_supersedes_target ON message_supersedes (room, supersedes_id)`
)

// EnsureIsolationTables creates the auxiliary tables used by isolated conversation mode
// and message supersedes compaction if they do not already exist. It keeps PRAGMA
// user_version at 15 so existing v15 stores stay compatible.
func EnsureIsolationTables(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		createConversationModeTable,
		createMessageSupersedesTable,
		createMessageSupersedesIndex,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

const selectTableExists = `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ? LIMIT 1`

// tableExists reports whether an auxiliary table is present in the store.
func tableExists(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	return firstValueSet(ctx, tx, selectTableExists, name)
}

const upsertConversationMode = `INSERT INTO conversation_mode (room, isolated) VALUES (?, ?)
ON CONFLICT(room) DO UPDATE SET isolated = excluded.isolated`

// SetRoomIsolated records whether room runs in isolated task mode. Setting isolated to
// false on a store that has never created the auxiliary tables is a no-op.
func SetRoomIsolated(ctx context.Context, tx *sql.Tx, room string, isolated bool) error {
	if !isolated {
		exists, err := tableExists(ctx, tx, "conversation_mode")
		if err != nil || !exists {
			return err
		}
	} else if err := EnsureIsolationTables(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, upsertConversationMode, room, boolInteger(isolated))
	return err
}

const selectConversationMode = `SELECT isolated FROM conversation_mode WHERE room = ?`

// IsRoomIsolated reports whether room runs in isolated task mode. It returns false when
// the auxiliary table has not been created yet or the room has no row.
func IsRoomIsolated(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	exists, err := tableExists(ctx, tx, "conversation_mode")
	if err != nil || !exists {
		return false, err
	}
	var isolated int64
	err = tx.QueryRowContext(ctx, selectConversationMode, room).Scan(&isolated)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return isolated != 0, nil
}

// IsRoomIsolated reports whether room in workspace runs in isolated task mode without
// creating a missing store.
func (handler *Handler) IsRoomIsolated(ctx context.Context, workspace, room string) (bool, error) {
	if !handler.stores.Exists(workspace) {
		return false, nil
	}
	isolated := false
	_, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		var checkErr error
		isolated, checkErr = IsRoomIsolated(ctx, tx, room)
		return wire.Value{}, checkErr
	})
	return isolated, err
}

const selectRoomHasSupersedes = `SELECT 1 FROM message_supersedes WHERE room = ? LIMIT 1`

// roomHasSupersedes reports whether any message in room has been superseded.
func roomHasSupersedes(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	exists, err := tableExists(ctx, tx, "message_supersedes")
	if err != nil || !exists {
		return false, err
	}
	return firstValueSet(ctx, tx, selectRoomHasSupersedes, room)
}

const selectMessageSupersedes = `SELECT supersedes_id FROM message_supersedes WHERE message_id = ?`

// messageSupersedesTarget returns the message ID that messageID supersedes, if any.
func messageSupersedesTarget(ctx context.Context, tx *sql.Tx, messageID int64) (sql.NullInt64, error) {
	exists, err := tableExists(ctx, tx, "message_supersedes")
	if err != nil || !exists {
		return sql.NullInt64{}, err
	}
	return firstInteger(ctx, tx, selectMessageSupersedes, messageID)
}

const insertMessageSupersedes = `INSERT INTO message_supersedes (message_id, supersedes_id, room) VALUES (?, ?, ?)`

// recordSupersedes persists that messageID supersedes supersedesID in room.
func recordSupersedes(ctx context.Context, tx *sql.Tx, room string, messageID, supersedesID int64) error {
	if err := EnsureIsolationTables(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, insertMessageSupersedes, messageID, supersedesID, room)
	return err
}

const selectSupersedesAuthor = `SELECT message.author FROM message WHERE message.room = ? AND message.id = ?`

// validateSupersedes checks that an optional supersedes target exists in the member's
// room and was authored by the same member.
func validateSupersedes(ctx context.Context, tx *sql.Tx, member *participant, supersedes *int64) (sql.NullInt64, error) {
	if supersedes == nil {
		return sql.NullInt64{}, nil
	}
	if *supersedes <= 0 {
		return sql.NullInt64{}, reject("Supersedes target must be a positive message ID")
	}
	var author int64
	err := tx.QueryRowContext(ctx, selectSupersedesAuthor, member.Room, *supersedes).Scan(&author)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, reject("Unknown supersedes target in this conversation")
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
	if author != member.ID {
		return sql.NullInt64{}, reject("You can only supersede your own messages")
	}
	return sql.NullInt64{Int64: *supersedes, Valid: true}, nil
}

// validateIsolatedPost rejects worker-to-worker addressed posts in isolated rooms so
// workers share findings through the knowledge base rather than peer chat.
func validateIsolatedPost(ctx context.Context, tx *sql.Tx, member *participant, recipient sql.NullInt64) error {
	if canManage(member.Role) || !recipient.Valid {
		return nil
	}
	var role int64
	var retired bool
	err := tx.QueryRowContext(ctx, selectRecipientRole, recipient.Int64).Scan(&role, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if role == roleWorker {
		return reject(isolatedPeerPostError)
	}
	return nil
}

// readScope holds the isolation and supersedes compaction flags for one read query.
type readScope struct {
	isolated       bool
	omitSuperseded bool
}

// loadReadScope resolves the visibility and compaction flags for a read of room.
func loadReadScope(ctx context.Context, tx *sql.Tx, room string, after int64) (readScope, error) {
	isolated, err := IsRoomIsolated(ctx, tx, room)
	if err != nil {
		return readScope{}, err
	}
	omitSuperseded := false
	if after > 0 || isolated {
		omitSuperseded, err = roomHasSupersedes(ctx, tx, room)
		if err != nil {
			return readScope{}, err
		}
	}
	return readScope{isolated: isolated, omitSuperseded: omitSuperseded}, nil
}

// maxManagers bounds the fixed-size manager ID array stored in readerFilter. A room holds
// at most maxParticipants (17) non-human slots plus the human.
const maxManagers = maxParticipants + 2

const selectRoomManagers = `SELECT participant.id FROM participant
WHERE participant.room = ? AND participant.role IN (?, ?, ?)
ORDER BY participant.id`

// roomManagerIDs loads the sorted IDs of all leaders and the human in room.
func roomManagerIDs(ctx context.Context, tx *sql.Tx, room string) ([maxManagers]int64, error) {
	var ids [maxManagers]int64
	rows, err := tx.QueryContext(ctx, selectRoomManagers, room, roleLead, roleCoLead, roleHuman)
	if err != nil {
		return ids, err
	}
	defer rows.Close()
	index := 0
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return ids, err
		}
		if index < len(ids) {
			ids[index] = id
			index++
		}
	}
	return ids, rows.Err()
}

// optionalPositiveInt returns a pointer to value when positive, or nil when zero.
func optionalPositiveInt(value int64) *int64 {
	if value <= 0 {
		return nil
	}
	return &value
}

// CreateRoom creates a conversation with an explicit isolated-mode flag. It is the
// integration hook for wire.Create when isolated mode is enabled.
func (handler *Handler) CreateRoom(ctx context.Context, request *wire.Create, isolated bool, now time.Time) (core.Outcome, error) {
	result, err := handler.writeResult(ctx, request.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return createRoom(ctx, tx, request, isolated, now.Unix())
	})
	return core.Outcome{Result: result}, err
}

// OperatorCreateRoom creates an operator-initiated conversation with an explicit
// isolated-mode flag.
func (handler *Handler) OperatorCreateRoom(ctx context.Context, request *wire.OperatorCreate, isolated bool, now time.Time) (core.Outcome, error) {
	workspace, err := handler.checkoutWorkspace(request.Directory)
	if err != nil {
		return core.Outcome{}, err
	}
	result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return operatorCreateRoom(ctx, tx, workspace, request, isolated, now.Unix())
	})
	return core.Outcome{Result: result}, err
}

// PostWithSupersedes posts a participant message with an optional supersedes target
// message ID (0 means none). It preserves the same targeted wake and fresh-run wake
// behavior as Handler.Member for wire.Post.
func (handler *Handler) PostWithSupersedes(ctx context.Context, request *wire.Post, supersedes int64, now time.Time) (core.Outcome, error) {
	if supersedes < 0 {
		return core.Outcome{}, reject("Supersedes target must be a positive message ID")
	}
	outcome, err := handler.postSubmission(ctx, request, optionalPositiveInt(supersedes), now.Unix())
	if err == nil {
		for _, room := range outcome.Notify {
			handler.wakeFreshRuns(room.Workspace)
		}
		for _, added := range outcome.Added {
			handler.wakeFreshRuns(added.Room.Workspace)
		}
	}
	return outcome, err
}

// postSubmission applies a wire.Post with an optional supersedes target in one write
// transaction and computes its targeted or structural wake outcome.
func (handler *Handler) postSubmission(ctx context.Context, request *wire.Post, supersedes *int64, now int64) (core.Outcome, error) {
	var room string
	var added []core.Message
	targeted := request.Kind != kindProposal
	result, err := handler.writeResult(ctx, request.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		res, outRoom, outAdded, outTargeted, txErr := handler.postSubmissionInTx(ctx, tx, request, supersedes, now)
		room, added, targeted = outRoom, outAdded, outTargeted
		return res, txErr
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return claimOutcome(request.Workspace, room, result, added, !targeted), nil
}

// postSubmissionInTx executes one post with optional supersedes inside tx and returns the
// room, added messages, and whether targeted wakes apply.
func (handler *Handler) postSubmissionInTx(ctx context.Context, tx *sql.Tx, request *wire.Post, supersedes *int64, now int64) (wire.Value, string, []core.Message, bool, error) {
	member, released, err := refreshParticipantReleasing(ctx, tx, request.Token, true, now)
	if err != nil {
		return wire.Value{}, "", nil, false, err
	}
	targeted := request.Kind != kindProposal && !released
	var lastMessage int64
	if targeted {
		if lastMessage, err = lastRoomMessage(ctx, tx, member.Room); err != nil {
			return wire.Value{}, "", nil, false, err
		}
	}
	scope := writeScope{tx: tx, book: handler.book, workspace: request.Workspace, now: now}
	res, err := postInRound(ctx, scope, member, submissionRequest{
		submissionID: request.SubmissionID, body: request.Body, kind: request.Kind,
		to: request.To, replyTo: request.ReplyTo, dueMinutes: request.DueMinutes,
		supersedes: supersedes,
	})
	if err != nil || !targeted {
		return res, member.Room, nil, targeted, err
	}
	added, err := addedMessages(ctx, tx, member.Room, lastMessage)
	return res, member.Room, added, targeted, err
}
