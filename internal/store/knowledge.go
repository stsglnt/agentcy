package store

import (
	"context"
	_ "embed"
	"errors"
	"path/filepath"
)

// KnowledgeFilename is the name of the user-level cross-repo knowledge base inside the
// data directory.
const KnowledgeFilename = "knowledge.sqlite3"

// KnowledgeSchemaVersion is the only knowledge base schema version this package opens.
const KnowledgeSchemaVersion = 1

// knowledgeSchema is the DDL of the cross-repo knowledge base store at
// KnowledgeSchemaVersion.
//
//go:embed knowledge.sql
var knowledgeSchema string

// ErrUnsupportedKnowledgeVersion is returned when an existing knowledge store has a
// PRAGMA user_version other than KnowledgeSchemaVersion.
var ErrUnsupportedKnowledgeVersion = errors.New("Unsupported knowledge database version")

// OpenKnowledge returns the user-level cross-repo knowledge base store, creating it at
// KnowledgeSchemaVersion when it is missing or empty. Later calls return the same *Store.
func (registry *Registry) OpenKnowledge(ctx context.Context) (*Store, error) {
	path := filepath.Join(registry.dataDir, KnowledgeFilename)
	return registry.cachedOpen(ctx, path, KnowledgeSchemaVersion, knowledgeSchema, ErrUnsupportedKnowledgeVersion)
}
