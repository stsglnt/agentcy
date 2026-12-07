package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
)

// SchemaVersion is the current workspace store version. Version 19 stores live in
// StoresDirectory, where no older store exists, so the migrations start at version 19.
const SchemaVersion = 28

// The first schema in StoresDirectory, the first schema with context fill, the first
// schema with checkpoints, the first schema with concepts, the first schema with concept
// reviews bound to revisions, the first schema with concept source fingerprints, and the
// first schema with per-seat previous chat usage, the first schema with pauses, and the
// first schema with goals.
const (
	storesSchemaVersion          = 19
	contextSchemaVersion         = 20
	checkpointSchemaVersion      = 21
	conceptSchemaVersion         = 22
	reviewRevisionSchemaVersion  = 23
	conceptEvidenceSchemaVersion = 24
	seatUsageSchemaVersion       = 25
	pauseSchemaVersion           = 26
	goalSchemaVersion            = 27
)

// LedgerSchemaVersion is the current token ledger version. Version 1 is the ledger that
// the former Python core created; upgradeLedger migrates it forward.
const LedgerSchemaVersion = 2

// firstLedgerSchemaVersion is the version of ledgerSchema, the oldest ledger this package opens.
const firstLedgerSchemaVersion = 1

// LedgerFilename is the name of the user-level token ledger inside the data directory.
const LedgerFilename = "token_ledger.sqlite3"

// StoresDirectory is the subdirectory of the data directory that holds the workspace
// stores. Stores of older versions in the data directory itself are never read.
const StoresDirectory = "stores"

// storeSuffix ends the file name of every workspace store.
const storeSuffix = ".sqlite3"

// workspaceSchema is the DDL of a new store at storesSchemaVersion; upgradeWorkspace
// brings it to SchemaVersion. The full-text index makes its own shadow tables, and
// SQLite makes the indexes behind UNIQUE and PRIMARY KEY constraints.
//
//go:embed schema.sql
var workspaceSchema string

// ledgerSchema is the DDL of the token ledger, dumped from a store that the former
// Python core created at commit 17eb9ce.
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

// upgradeWorkspace runs the migrations after the workspace's recorded version.
func upgradeWorkspace(ctx context.Context, tx *sql.Tx, current int) error {
	if current < contextSchemaVersion {
		if _, err := tx.ExecContext(ctx, version20Changes); err != nil {
			return err
		}
	}
	if current < checkpointSchemaVersion {
		if _, err := tx.ExecContext(ctx, version21Changes); err != nil {
			return err
		}
	}
	if current < conceptSchemaVersion {
		if _, err := tx.ExecContext(ctx, version22Changes); err != nil {
			return err
		}
	}
	if current < reviewRevisionSchemaVersion {
		if _, err := tx.ExecContext(ctx, version23Changes); err != nil {
			return err
		}
	}
	if current < conceptEvidenceSchemaVersion {
		if _, err := tx.ExecContext(ctx, version24Changes); err != nil {
			return err
		}
	}
	if current < seatUsageSchemaVersion {
		if _, err := tx.ExecContext(ctx, version25Changes); err != nil {
			return err
		}
	}
	if current < pauseSchemaVersion {
		if _, err := tx.ExecContext(ctx, version26Changes); err != nil {
			return err
		}
	}
	if current < goalSchemaVersion {
		if _, err := tx.ExecContext(ctx, version27Changes); err != nil {
			return err
		}
	}
	if current < SchemaVersion {
		_, err := tx.ExecContext(ctx, version28Changes)
		return err
	}
	return nil
}

// Version 20 keeps each participant's context window fill: the tokens in its context at
// the latest report, the window size it reported (NULL when unknown), and the time of
// that report. The latest report wins, so a compaction lowers the fill. A reinvite clears
// all three, since the new session starts empty.
const version20Changes = `ALTER TABLE participant ADD COLUMN context_tokens INTEGER;
ALTER TABLE participant ADD COLUMN context_window INTEGER;
ALTER TABLE participant ADD COLUMN context_updated INTEGER;`

// Version 21 keeps each participant's checkpoint: the ID of its latest note posted with
// checkpoint=true, NULL when it has none. A reinvite and a relaunch keep it, so the next
// chat of the slot can continue from it.
const version21Changes = `ALTER TABLE participant ADD COLUMN checkpoint INTEGER;`

// Version 22 keeps the curated concepts of a conversation for its Open Knowledge Format
// export. A concept is one document at a bundle path, unique per conversation. author and
// author_model record the last writer and its model at write time, because a relaunch can
// change participant.model. generated is the OKF generated.at time: it changes only when
// the type, title, description or body changes, so a human verification stays current
// across a tags, status or sources edit. tags is a JSON array of strings. A source cites
// either a message or a file resource with an optional excerpt and commit, the evidence
// shape of knowledge proposals. Verifications are append-only history; the consumer
// decides which are current.
const version22Changes = `CREATE TABLE concept (
	id INTEGER NOT NULL,
	room VARCHAR NOT NULL,
	path VARCHAR NOT NULL,
	type VARCHAR NOT NULL,
	title VARCHAR NOT NULL,
	description VARCHAR,
	body VARCHAR NOT NULL,
	tags VARCHAR,
	status VARCHAR NOT NULL DEFAULT 'draft',
	superseded_by INTEGER,
	author INTEGER NOT NULL,
	author_model VARCHAR,
	generated INTEGER NOT NULL,
	updated INTEGER NOT NULL,
	PRIMARY KEY (id),
	UNIQUE (room, path),
	FOREIGN KEY(room) REFERENCES conversation (id),
	FOREIGN KEY(author) REFERENCES participant (id),
	FOREIGN KEY(superseded_by) REFERENCES concept (id),
	CONSTRAINT concept_status CHECK (status IN ('draft', 'stable', 'deprecated'))
);
CREATE TABLE concept_source (
	concept INTEGER NOT NULL,
	source_id VARCHAR NOT NULL,
	message INTEGER,
	resource VARCHAR,
	excerpt VARCHAR,
	"commit" VARCHAR,
	PRIMARY KEY (concept, source_id),
	FOREIGN KEY(concept) REFERENCES concept (id),
	FOREIGN KEY(message) REFERENCES message (id),
	CONSTRAINT concept_source_target CHECK ((message IS NULL) != (resource IS NULL))
);
CREATE TABLE concept_verification (
	concept INTEGER NOT NULL,
	verifier INTEGER NOT NULL,
	at INTEGER NOT NULL,
	PRIMARY KEY (concept, verifier, at),
	FOREIGN KEY(concept) REFERENCES concept (id),
	FOREIGN KEY(verifier) REFERENCES participant (id)
);`

// Version 23 stores close and recovery state explicitly and binds reviews to text revisions.
// Revision zero preserves legacy review history without assigning ambiguous reviews to text.
const version23Changes = `ALTER TABLE conversation ADD COLUMN closed_at INTEGER;
ALTER TABLE conversation ADD COLUMN close_summary INTEGER REFERENCES message(id);
ALTER TABLE participant ADD COLUMN catch_up_through INTEGER NOT NULL DEFAULT 0;
ALTER TABLE message ADD COLUMN is_checkpoint INTEGER;
ALTER TABLE concept ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
CREATE TABLE concept_review (
	concept INTEGER NOT NULL REFERENCES concept(id),
	verifier INTEGER NOT NULL REFERENCES participant(id),
	at INTEGER NOT NULL,
	revision INTEGER NOT NULL,
	PRIMARY KEY (concept, verifier, revision, at)
);
INSERT INTO concept_review (concept, verifier, at, revision)
SELECT concept, verifier, at, 0 FROM concept_verification;
DROP TABLE concept_verification;`

// Version 24 keeps a fingerprint of each checked file source of a concept: the cited line
// range, the SHA-256 of those lines, and the file size and modification time at the
// check. The columns are NULL for a message source and for a file source the core did not
// check. concept_fts indexes the concept text for search_concepts; its triggers keep it in
// step with concept, and the rebuild fills it for the concepts that already exist.
const version24Changes = `ALTER TABLE concept_source ADD COLUMN start_line INTEGER;
ALTER TABLE concept_source ADD COLUMN end_line INTEGER;
ALTER TABLE concept_source ADD COLUMN lines_sha256 VARCHAR;
ALTER TABLE concept_source ADD COLUMN file_size INTEGER;
ALTER TABLE concept_source ADD COLUMN file_modified INTEGER;
CREATE VIRTUAL TABLE concept_fts USING fts5(title, description, tags, body, content='concept', content_rowid='id');
CREATE TRIGGER concept_fts_insert AFTER INSERT ON concept BEGIN
	INSERT INTO concept_fts (rowid, title, description, tags, body) VALUES (new.id, new.title, new.description, new.tags, new.body);
END;
CREATE TRIGGER concept_fts_update AFTER UPDATE OF title, description, tags, body ON concept BEGIN
	INSERT INTO concept_fts (concept_fts, rowid, title, description, tags, body) VALUES ('delete', old.id, old.title, old.description, old.tags, old.body);
	INSERT INTO concept_fts (rowid, title, description, tags, body) VALUES (new.id, new.title, new.description, new.tags, new.body);
END;
CREATE TRIGGER concept_fts_delete AFTER DELETE ON concept BEGIN
	INSERT INTO concept_fts (concept_fts, rowid, title, description, tags, body) VALUES ('delete', old.id, old.title, old.description, old.tags, old.body);
END;
INSERT INTO concept_fts (concept_fts) VALUES ('rebuild');`

// Version 25 keeps the token counts of the earlier chats of a seat. A reinvite copies the
// slot's counters into these columns, so the seat shows only the usage of its current
// chat, while the conversation total and the user-level ledger keep the full counts.
const version25Changes = `ALTER TABLE participant_usage ADD COLUMN previous_estimated_input INTEGER DEFAULT 0 NOT NULL;
ALTER TABLE participant_usage ADD COLUMN previous_estimated_output INTEGER DEFAULT 0 NOT NULL;
ALTER TABLE participant_usage ADD COLUMN previous_input_tokens INTEGER DEFAULT 0 NOT NULL;
ALTER TABLE participant_usage ADD COLUMN previous_output_tokens INTEGER DEFAULT 0 NOT NULL;
ALTER TABLE participant_usage ADD COLUMN previous_cache_read_tokens INTEGER DEFAULT 0 NOT NULL;
ALTER TABLE participant_usage ADD COLUMN previous_cache_creation_tokens INTEGER DEFAULT 0 NOT NULL;`

// Version 26 lets a conversation pause. paused_at is the time of the current pause, NULL
// while the conversation runs. conversation_pause keeps each finished pause, so a task's
// due time can leave out the time its conversation was paused. assignment.paused marks a
// fresh run that a pause stopped, so the resume can relaunch it.
const version26Changes = `ALTER TABLE conversation ADD COLUMN paused_at INTEGER;
ALTER TABLE assignment ADD COLUMN paused INTEGER DEFAULT 0 NOT NULL;
CREATE TABLE conversation_pause (
	id INTEGER NOT NULL,
	room VARCHAR NOT NULL,
	started INTEGER NOT NULL,
	ended INTEGER NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(room) REFERENCES conversation (id)
);
CREATE INDEX conversation_pause_room ON conversation_pause (room, started);`

// Version 27 keeps the current goal of a conversation: one row per slot, and slot NULL is
// the team goal. SQLite treats NULLs as distinct in a UNIQUE constraint, so a unique index
// on coalesce(slot, 0) keeps one team goal per conversation (no participant has ID 0).
// message is the latest goal message of the row, so a note can reply to it. A goal stays
// with its slot through a reinvite and a relaunch, because the row names the slot.
const version27Changes = `CREATE TABLE goal (
	room VARCHAR NOT NULL,
	slot INTEGER,
	body VARCHAR NOT NULL,
	state VARCHAR NOT NULL DEFAULT 'active',
	author INTEGER NOT NULL,
	message INTEGER NOT NULL,
	updated INTEGER NOT NULL,
	FOREIGN KEY(room) REFERENCES conversation (id),
	FOREIGN KEY(slot) REFERENCES participant (id),
	FOREIGN KEY(author) REFERENCES participant (id),
	FOREIGN KEY(message) REFERENCES message (id),
	CONSTRAINT goal_state CHECK (state IN ('active', 'met', 'dropped'))
);
CREATE UNIQUE INDEX goal_room_slot ON goal (room, coalesce(slot, 0));`

// Version 28 keeps the files that participants share. blob is the server-generated file
// name in the files directory; name is the display name the uploader gave and never
// reaches a path. message is NULL until a post attaches the file, and a file attaches to
// at most one message. removed is the time the core deleted the blob, NULL while it may
// exist. A file is expired when removed is set or when it is older than the maximum age.
const version28Changes = `CREATE TABLE shared_file (
	id INTEGER NOT NULL,
	room VARCHAR NOT NULL,
	uploader INTEGER NOT NULL,
	message INTEGER,
	name VARCHAR NOT NULL,
	media_type VARCHAR NOT NULL,
	size INTEGER NOT NULL,
	blob VARCHAR NOT NULL,
	created INTEGER NOT NULL,
	removed INTEGER,
	PRIMARY KEY (id),
	UNIQUE (blob),
	FOREIGN KEY(room) REFERENCES conversation (id),
	FOREIGN KEY(uploader) REFERENCES participant (id),
	FOREIGN KEY(message) REFERENCES message (id)
);
CREATE INDEX shared_file_message ON shared_file (message) WHERE message IS NOT NULL;
CREATE INDEX shared_file_room ON shared_file (room, removed);`

// upgradeLedger migrates a version 1 ledger to LedgerSchemaVersion.
func upgradeLedger(ctx context.Context, tx *sql.Tx, current int) error {
	if current < LedgerSchemaVersion {
		_, err := tx.ExecContext(ctx, ledgerVersion2Changes)
		return err
	}
	return nil
}

// Ledger version 2 keeps one row per model of a slot, so the spend of a slot whose chats
// ran different models stays with each model. SQLite cannot change a primary key in
// place, so the table is copied.
const ledgerVersion2Changes = `CREATE TABLE model_usage_v2 (
	workspace VARCHAR NOT NULL,
	room VARCHAR NOT NULL,
	slot INTEGER NOT NULL,
	model VARCHAR NOT NULL,
	input_tokens INTEGER NOT NULL,
	output_tokens INTEGER NOT NULL,
	total_tokens INTEGER NOT NULL,
	source VARCHAR NOT NULL,
	updated INTEGER NOT NULL,
	PRIMARY KEY (workspace, room, slot, model)
);
INSERT INTO model_usage_v2 SELECT workspace, room, slot, model, input_tokens, output_tokens, total_tokens, source, updated FROM model_usage;
DROP TABLE model_usage;
ALTER TABLE model_usage_v2 RENAME TO model_usage;
CREATE INDEX model_usage_model_updated ON model_usage (model, updated);`
