package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
)

// SchemaVersion is the current workspace store version. Version 19 stores live in
// StoresDirectory, where no older store exists, so the migrations start at version 19.
const SchemaVersion = 21

// The first schema in StoresDirectory, the first schema with context fill, and the first
// schema with checkpoints.
const (
	storesSchemaVersion     = 19
	contextSchemaVersion    = 20
	checkpointSchemaVersion = 21
)

// LedgerSchemaVersion is the only token ledger version this package opens.
const LedgerSchemaVersion = 1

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
