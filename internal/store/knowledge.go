package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"path/filepath"
)

// KnowledgeFilename is the name of the user-level cross-repo knowledge base inside the
// data directory.
const KnowledgeFilename = "knowledge.sqlite3"

// KnowledgeSchemaVersion is the current knowledge base schema version.
const KnowledgeSchemaVersion = 2

// knowledgeSchema is the initial cross-repo knowledge base schema.
//
//go:embed knowledge.sql
var knowledgeSchema string

// knowledgeV2 adds a change cursor and separates checkout-specific state.
//
//go:embed knowledge_v2.sql
var knowledgeV2 string

// migrateKnowledgeToV2 upgrades the initial schema in the open transaction. Version 1 is
// the only earlier version, so the current version is not needed.
func migrateKnowledgeToV2(ctx context.Context, tx *sql.Tx, _ int) error {
	_, err := tx.ExecContext(ctx, knowledgeV2)
	return err
}

// ErrUnsupportedKnowledgeVersion is returned when an existing knowledge store has a
// unsupported PRAGMA user_version.
var ErrUnsupportedKnowledgeVersion = errors.New("Unsupported knowledge database version")

// OpenKnowledge returns the user-level cross-repo knowledge base store, creating it at
// KnowledgeSchemaVersion when it is missing or empty and upgrading version 1 stores.
func (registry *Registry) OpenKnowledge(ctx context.Context) (*Store, error) {
	path := filepath.Join(registry.dataDir, KnowledgeFilename)
	return registry.cachedOpenSpec(ctx, path, schemaSpec{
		version:     KnowledgeSchemaVersion,
		ddl:         knowledgeSchema,
		unsupported: ErrUnsupportedKnowledgeVersion,
		upgrade:     migrateKnowledgeToV2,
		oldest:      1,
	})
}
