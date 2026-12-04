package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
)

// SchemaVersion is the current workspace store version.
const SchemaVersion = 20

// The embedded Python schema, the first isolated conversation schema, the first schema
// that records broadcast audiences, the first schema with per-session usage, and the
// first schema with context fill.
const (
	pythonSchemaVersion       = 15
	isolatedSchemaVersion     = 16
	audienceSchemaVersion     = 17
	sessionUsageSchemaVersion = 18
	contextSchemaVersion      = 19
)

// LedgerSchemaVersion is the only token ledger version this package opens.
const LedgerSchemaVersion = 1

// LedgerFilename is the name of the user-level token ledger inside the data directory.
const LedgerFilename = "token_ledger.sqlite3"

// storeSuffix ends the file name of every workspace store.
const storeSuffix = ".sqlite3"

// workspaceSchema is the DDL of a store that the Python core created at version 15,
// dumped at commit 17eb9ce, the last commit with the Python core. The full-text index
// makes its own shadow tables, and SQLite makes the indexes behind UNIQUE and PRIMARY
// KEY constraints. A new store replays it and then migrates to SchemaVersion, so new and
// migrated stores have the same schema.
//
//go:embed schema.sql
var workspaceSchema string

// ledgerSchema is the DDL of the token ledger, dumped the same way.
//
//go:embed ledger.sql
var ledgerSchema string

// The errors for a database written by a schema this package does not know. The texts
// are the ones Python raises.
var (
	ErrUnsupportedVersion       = errors.New("Unsupported bridge database version")
	ErrUnsupportedLedgerVersion = errors.New("Unsupported token ledger database version")
)

// ErrInvalidWorkspaceKey is returned for a key that is not 64 lowercase hex characters,
// so that a key can never name a file outside the data directory.
var ErrInvalidWorkspaceKey = errors.New("invalid workspace key")

// version16Columns adds isolated task mode to conversations and the supersedes target to
// messages.
const version16Columns = `ALTER TABLE conversation ADD COLUMN isolated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE message ADD COLUMN supersedes INTEGER REFERENCES message (id);
CREATE INDEX message_room_supersedes ON message (room, supersedes) WHERE supersedes IS NOT NULL;`

// Unreleased builds kept isolated mode and supersedes targets in two side tables of a
// version 15 store. Version 16 copies their rows into the new columns and drops them.
const (
	copyConversationMode = `UPDATE conversation SET isolated = 1
WHERE id IN (SELECT room FROM conversation_mode WHERE isolated != 0)`
	copyMessageSupersedes = `UPDATE message SET supersedes = (
	SELECT supersedes_id FROM message_supersedes WHERE message_supersedes.message_id = message.id)
WHERE id IN (SELECT message_id FROM message_supersedes)`
	selectTableExists = `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`
)

// migrateToVersion16 brings a version 15 workspace store to version 16 inside tx.
func migrateToVersion16(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, version16Columns); err != nil {
		return err
	}
	if err := moveSideTable(ctx, tx, "conversation_mode", copyConversationMode); err != nil {
		return err
	}
	return moveSideTable(ctx, tx, "message_supersedes", copyMessageSupersedes)
}

// moveSideTable runs copyRows and drops table, when the store has that table.
func moveSideTable(ctx context.Context, tx *sql.Tx, table, copyRows string) error {
	var count int
	if err := tx.QueryRowContext(ctx, selectTableExists, table).Scan(&count); err != nil || count == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, copyRows); err != nil {
		return err
	}
	// table is one of two constant names, never caller input.
	_, err := tx.ExecContext(ctx, "DROP TABLE "+table)
	return err
}

// upgradeWorkspace runs the migrations after the workspace's recorded version.
func upgradeWorkspace(ctx context.Context, tx *sql.Tx, current int) error {
	if current < isolatedSchemaVersion {
		if err := migrateToVersion16(ctx, tx); err != nil {
			return err
		}
	}
	if current < audienceSchemaVersion {
		if _, err := tx.ExecContext(ctx, version17Changes); err != nil {
			return err
		}
	}
	if current < sessionUsageSchemaVersion {
		if _, err := tx.ExecContext(ctx, version18Changes); err != nil {
			return err
		}
	}
	if current < contextSchemaVersion {
		if _, err := tx.ExecContext(ctx, version19Changes); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, version20Changes)
	return err
}

// Version 16 did not store the audience of lifecycle events. Use the best available
// author role for those events. An unaddressed task was always a pool broadcast.
const version17Changes = `ALTER TABLE message ADD COLUMN isolated_broadcast INTEGER NOT NULL DEFAULT 0;
ALTER TABLE submission ADD COLUMN claim_selector INTEGER;
UPDATE message SET isolated_broadcast = 1
WHERE recipient IS NULL
  AND room IN (SELECT id FROM conversation WHERE isolated != 0)
  AND (kind = 'task' OR (kind = 'event' AND author IN (
	SELECT id FROM participant WHERE role IN (1, 2, 3)
  )));`

// Version 18 keeps exact token usage per provider session, so that a reinvite or relaunch
// adds to a slot instead of replacing its total. The exact counts that participant_usage
// held move into the session key that the slot's live session keeps reporting under, so
// the per-session maximum continues the old total instead of adding to it: "run:" and the
// assignment id for a plugin report, "join:" and the first 16 characters of the token hash
// for a member report, and 'legacy' when neither is known. The reported columns of
// participant_usage stay but are no longer read.
const version18Changes = `CREATE TABLE session_usage (
	slot INTEGER NOT NULL,
	session VARCHAR NOT NULL,
	room VARCHAR NOT NULL,
	input_tokens INTEGER NOT NULL,
	output_tokens INTEGER NOT NULL,
	cache_read_tokens INTEGER DEFAULT 0 NOT NULL,
	cache_creation_tokens INTEGER DEFAULT 0 NOT NULL,
	source VARCHAR NOT NULL,
	updated INTEGER NOT NULL,
	PRIMARY KEY (slot, session),
	FOREIGN KEY(slot) REFERENCES participant (id),
	FOREIGN KEY(room) REFERENCES conversation (id)
);
CREATE INDEX session_usage_room ON session_usage (room);
INSERT INTO session_usage (slot, session, room, input_tokens, output_tokens,
	cache_read_tokens, cache_creation_tokens, source, updated)
SELECT participant_usage.slot,
	COALESCE(
		(SELECT 'run:' || assignment.id FROM assignment
			WHERE assignment.slot = participant_usage.slot AND participant_usage.source = 'plugin'),
		(SELECT 'join:' || substr(participant.token_hash, 1, 16) FROM participant
			WHERE participant.id = participant_usage.slot AND participant.token_hash IS NOT NULL),
		'legacy'),
	participant_usage.room, reported_input, reported_output, 0, 0, participant_usage.source, participant_usage.updated
FROM participant_usage
WHERE reported_input IS NOT NULL AND reported_output IS NOT NULL;`

// Version 19 keeps each participant's context window fill: the tokens in its context at
// the latest report, the window size it reported (NULL when unknown), and the time of
// that report. The latest report wins, so a compaction lowers the fill. A reinvite clears
// all three, since the new session starts empty.
const version19Changes = `ALTER TABLE participant ADD COLUMN context_tokens INTEGER;
ALTER TABLE participant ADD COLUMN context_window INTEGER;
ALTER TABLE participant ADD COLUMN context_updated INTEGER;`

// Version 20 keeps each participant's checkpoint: the ID of its latest note posted with
// checkpoint=true, NULL when it has none. A reinvite and a relaunch keep it, so the next
// chat of the slot can continue from it.
const version20Changes = `ALTER TABLE participant ADD COLUMN checkpoint INTEGER;`
