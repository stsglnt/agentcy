package conversation

import (
	"context"
	"database/sql"
	"errors"
)

// isolatedPeerPostError is returned when a non-leader worker addresses another non-leader
// worker in an isolated conversation.
const isolatedPeerPostError = "Isolated conversations share findings through the knowledge base; address a lead or omit recipient"

const selectRoomIsolated = `SELECT 1 FROM conversation WHERE conversation.id = ? AND conversation.isolated != 0`

// IsRoomIsolated reports whether room runs in isolated task mode.
func IsRoomIsolated(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	return firstValueSet(ctx, tx, selectRoomIsolated, room)
}

const selectRoomHasSupersedes = `SELECT 1 FROM message WHERE message.room = ? AND message.supersedes IS NOT NULL LIMIT 1`

// roomHasSupersedes reports whether any message in room supersedes another.
func roomHasSupersedes(ctx context.Context, tx *sql.Tx, room string) (bool, error) {
	return firstValueSet(ctx, tx, selectRoomHasSupersedes, room)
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
