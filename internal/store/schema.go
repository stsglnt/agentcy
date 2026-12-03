package store

import (
	_ "embed"
	"errors"
)

// SchemaVersion is the only workspace store version this package opens. Version 19
// stores live in StoresDirectory, where no older store exists, so there are no migrations.
const SchemaVersion = 19

// LedgerSchemaVersion is the only token ledger version this package opens.
const LedgerSchemaVersion = 1

// LedgerFilename is the name of the user-level token ledger inside the data directory.
const LedgerFilename = "token_ledger.sqlite3"

// StoresDirectory is the subdirectory of the data directory that holds the workspace
// stores. Stores of older versions in the data directory itself are never read.
const StoresDirectory = "stores"

// storeSuffix ends the file name of every workspace store.
const storeSuffix = ".sqlite3"

// workspaceSchema is the DDL of a new store at SchemaVersion. The full-text index makes
// its own shadow tables, and SQLite makes the indexes behind UNIQUE and PRIMARY KEY
// constraints.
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
