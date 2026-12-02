package conversation

import (
	"context"
	"database/sql"
	"errors"
)

// Compact only valid replacements. An older core could store invalid links.
const (
	replaceableKinds    = `('note', 'question', 'finding')`
	notSupersededFilter = ` AND NOT EXISTS (
		SELECT 1 FROM message AS superseding
		WHERE superseding.room = message.room AND superseding.supersedes = message.id
		  AND superseding.author = message.author AND superseding.recipient IS message.recipient
		  AND coalesce(superseding.kind, 'note') IN ` + replaceableKinds + `
		  AND coalesce(message.kind, 'note') IN ` + replaceableKinds + `)`
	selectSupersedesTarget = `SELECT author, recipient, coalesce(kind, 'note') IN ` + replaceableKinds + `
		FROM message WHERE room = ? AND id = ?`
)

// validateSupersedes checks that a replacement is a prose message and preserves the
// original author's audience.
func validateSupersedes(ctx context.Context, tx *sql.Tx, member *participant, content postContent, supersedes *int64) (sql.NullInt64, error) {
	if supersedes == nil {
		return sql.NullInt64{}, nil
	}
	if *supersedes <= 0 {
		return sql.NullInt64{}, reject("Supersedes target must be a positive message ID")
	}
	var (
		author      int64
		recipient   sql.NullInt64
		replaceable bool
	)
	err := tx.QueryRowContext(ctx, selectSupersedesTarget, member.Room, *supersedes).Scan(&author, &recipient, &replaceable)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, reject("Unknown supersedes target in this conversation")
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
	if author != member.ID {
		return sql.NullInt64{}, reject("You can only supersede your own messages")
	}
	if !replaceable || !isReplaceableKind(content.kind.String) {
		return sql.NullInt64{}, reject("Only notes, questions, and findings can replace one another")
	}
	if recipient != content.recipient {
		return sql.NullInt64{}, reject("A replacement must keep the original recipient")
	}
	return sql.NullInt64{Int64: *supersedes, Valid: true}, nil
}

// isReplaceableKind reports whether a post can replace another prose message.
func isReplaceableKind(kind string) bool {
	switch kind {
	case "", "note", "question", "finding":
		return true
	}
	return false
}
