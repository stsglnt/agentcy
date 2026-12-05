package conversation

import (
	"context"
	"database/sql"
	"os"

	"github.com/witseko/agentcy/internal/evidence"
	"github.com/witseko/agentcy/internal/wire"
)

// This file checks the file sources of concepts against the repository of the
// conversation's project folder: when a lead writes a concept, and again whenever a
// reader asks whether the cited lines are still there.

// sourceCheck is the stored check of one file source: the cited file and line range, and
// the fingerprint of those lines when the concept was written.
type sourceCheck struct {
	path        string
	startLine   int
	endLine     int
	fingerprint evidence.Fingerprint
}

// evidenceRoot returns the repository root that the file sources of room are relative
// to: the repository of the conversation's project folder. found is false when the
// conversation has no folder, the folder is gone, or it now belongs to another store; its
// sources then stay unchecked.
func (handler *Handler) evidenceRoot(ctx context.Context, tx *sql.Tx, workspace, room string) (string, bool, error) {
	stored, err := storedDirectory(ctx, tx, room)
	if err != nil || !stored.Valid {
		return "", false, err
	}
	info, err := os.Stat(stored.String)
	if err != nil || !info.IsDir() {
		return "", false, nil
	}
	key, err := handler.workspaceKeys.Key(stored.String)
	if err != nil || key != workspace {
		return "", false, nil
	}
	return evidence.RepositoryRoot(stored.String), true, nil
}

// checkConceptSources checks every file source that cites a line range and quotes an
// excerpt, and returns the checks by source ID. It refuses the write when a quote does
// not match its lines or a path leaves the repository. Other sources stay unchecked.
func (handler *Handler) checkConceptSources(ctx context.Context, tx *sql.Tx, workspace, room string, sources []wire.ConceptSource) (map[string]sourceCheck, error) {
	checks := map[string]sourceCheck{}
	root, found, err := handler.evidenceRoot(ctx, tx, workspace, room)
	if err != nil || !found {
		return checks, err
	}
	for _, source := range sources {
		if source.Resource == nil || source.Excerpt == nil {
			continue
		}
		path, startLine, endLine, hasRange := evidence.ParseResource(*source.Resource)
		if !hasRange {
			continue
		}
		fingerprint, err := evidence.Check(root, evidence.Citation{Path: path, StartLine: startLine, EndLine: endLine, Excerpt: *source.Excerpt})
		if err != nil {
			return nil, rejectf("Source %s: %s", source.ID, err.Error())
		}
		checks[source.ID] = sourceCheck{path: path, startLine: startLine, endLine: endLine, fingerprint: fingerprint}
	}
	return checks, nil
}

// staleSources returns the IDs of the checked sources of concept whose cited lines no
// longer match, in source order. A concept whose sources cannot be checked has none.
func (handler *Handler) staleSources(ctx context.Context, tx *sql.Tx, workspace string, concept *storedConcept) ([]string, error) {
	stale := []string{}
	if len(concept.checks) == 0 {
		return stale, nil
	}
	root, found, err := handler.evidenceRoot(ctx, tx, workspace, concept.room)
	if err != nil || !found {
		return stale, err
	}
	for _, source := range concept.sources {
		check, checked := concept.checks[source.ID]
		if !checked {
			continue
		}
		if _, fresh := evidence.Fresh(root, check.path, check.startLine, check.endLine, check.fingerprint); !fresh {
			stale = append(stale, source.ID)
		}
	}
	return stale, nil
}

const selectRoomSourceChecks = `SELECT concept.path, concept_source.source_id, concept_source.resource, concept_source.start_line, concept_source.end_line,
	concept_source.lines_sha256, concept_source.file_size, concept_source.file_modified
FROM concept_source JOIN concept ON concept.id = concept_source.concept
WHERE concept.room = ? AND concept_source.lines_sha256 IS NOT NULL
ORDER BY concept.path, concept_source.rowid`

// roomStaleSources returns, by concept path, the IDs of the checked sources whose cited
// lines no longer match, for every concept of room that has one.
func (handler *Handler) roomStaleSources(ctx context.Context, tx *sql.Tx, workspace, room string) (map[string][]string, error) {
	stale := map[string][]string{}
	root, found, err := handler.evidenceRoot(ctx, tx, workspace, room)
	if err != nil || !found {
		return stale, err
	}
	rows, err := tx.QueryContext(ctx, selectRoomSourceChecks, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var conceptPath, sourceID, resource string
		var check sourceCheck
		if err := rows.Scan(&conceptPath, &sourceID, &resource, &check.startLine, &check.endLine,
			&check.fingerprint.LinesSHA256, &check.fingerprint.FileSize, &check.fingerprint.FileModified); err != nil {
			return nil, err
		}
		check.path, _, _, _ = evidence.ParseResource(resource)
		if _, fresh := evidence.Fresh(root, check.path, check.startLine, check.endLine, check.fingerprint); !fresh {
			stale[conceptPath] = append(stale[conceptPath], sourceID)
		}
	}
	return stale, rows.Err()
}
