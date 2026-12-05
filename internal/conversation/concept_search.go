package conversation

// This file serves search_concepts: a search of the curated concepts of closed
// conversations, in the caller's store or in every store, so a later chat in any
// repository can find what an earlier team concluded.

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/export"
	"github.com/witseko/agentcy/internal/wire"
)

// The concept_fts column that the excerpt of a hit comes from: the body.
const conceptBodyColumn = 3

const selectConceptMatches = `SELECT concept.room, conversation.directory, concept.path, concept.type, concept.title, concept.status, concept.updated,
	EXISTS (SELECT 1 FROM concept_review AS review WHERE review.concept = concept.id AND review.revision = concept.revision),
	snippet(concept_fts, ?, '', '', '…', ?)
FROM concept_fts JOIN concept ON concept.id = concept_fts.rowid JOIN conversation ON conversation.id = concept.room
WHERE concept_fts MATCH ? AND conversation.open = 0
ORDER BY concept_fts.rank LIMIT ?`

// searchConcepts finds the words of the query in the concepts of closed conversations.
// Within one store the best matches come first. With All set, each store returns its best
// matches and the merged hits are ordered newest first, because ranks of different stores
// are not comparable. A store that fails is skipped and logged.
func (handler *Handler) searchConcepts(ctx context.Context, request *wire.SearchConcepts) (core.Outcome, error) {
	expression, err := matchExpression(request.Query)
	if err != nil {
		return core.Outcome{}, err
	}
	keys := []string{request.Workspace}
	if request.All {
		if keys, err = handler.stores.WorkspaceKeys(); err != nil {
			return core.Outcome{}, err
		}
	}
	hits := []wire.Value{}
	for _, key := range keys {
		if !handler.stores.Exists(key) {
			continue
		}
		result, err := handler.readResult(ctx, key, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			found, err := handler.conceptMatches(ctx, tx, key, expression)
			return wire.ListValue(found), err
		})
		if err != nil && request.All {
			handler.logger.Printf("concept search skipped store %s: %v", key, err)
			continue
		}
		if err != nil {
			return core.Outcome{}, err
		}
		hits = append(hits, result.Items...)
	}
	if request.All {
		slices.SortStableFunc(hits, func(left, right wire.Value) int {
			return cmp.Compare(updatedTime(right), updatedTime(left))
		})
		hits = hits[:min(len(hits), searchLimit)]
	}
	return core.Outcome{Result: singleField("concepts", wire.ListValue(hits))}, nil
}

// conceptMatches returns the best concept matches of one store, each with its stale
// state.
func (handler *Handler) conceptMatches(ctx context.Context, tx *sql.Tx, workspace, expression string) ([]wire.Value, error) {
	rows, err := tx.QueryContext(ctx, selectConceptMatches, conceptBodyColumn, snippetTokens, expression, searchLimit)
	if err != nil {
		return nil, err
	}
	hits := []wire.Value{}
	rooms := []string{}
	for rows.Next() {
		var room, path, kind, title, status, excerpt string
		var directory sql.NullString
		var updated int64
		var verified bool
		if err := rows.Scan(&room, &directory, &path, &kind, &title, &status, &updated, &verified, &excerpt); err != nil {
			rows.Close()
			return nil, err
		}
		hit := wire.NewObject()
		hit.Set("conversation", wire.TextValue(room))
		hit.Set("directory", nullableText(directory))
		hit.Set("path", wire.TextValue(path))
		hit.Set("type", wire.TextValue(kind))
		hit.Set("title", wire.TextValue(title))
		hit.Set("status", wire.TextValue(status))
		hit.Set("trust", wire.TextValue(export.Trust(verified)))
		setStale(hit, nil)
		hit.Set("updated", wire.IntValue(updated))
		hit.Set("excerpt", wire.TextValue(excerpt))
		hits = append(hits, hit)
		rooms = append(rooms, room)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The stale check reads the repository, so it runs once per conversation after the
	// rows are closed.
	staleByRoom := map[string]map[string][]string{}
	for index, hit := range hits {
		room := rooms[index]
		if _, loaded := staleByRoom[room]; !loaded {
			if staleByRoom[room], err = handler.roomStaleSources(ctx, tx, workspace, room); err != nil {
				return nil, err
			}
		}
		path, _ := hit.Get("path")
		setStale(hit, staleByRoom[room][path.StringOf()])
	}
	return hits, nil
}

// updatedTime returns the "updated" time of a concept hit.
func updatedTime(hit wire.Value) int64 {
	updated, _ := hit.Get("updated")
	value, _ := updated.IntOf()
	return value
}
