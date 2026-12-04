package conversation

// This file runs one per-store list or search in every store and merges the results, for
// the requests that set all and so cover every project folder on the computer.

import (
	"context"
	"database/sql"
	"slices"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
)

// storeRead is one read-only query of a single store.
type storeRead func(ctx context.Context, tx *sql.Tx) (wire.Value, error)

// operatorAcrossStores answers an operator list or search that sets all. Search ranks are
// not comparable between stores, so each store returns its newest hits and the merged
// hits are ordered by time like list entries.
func (handler *Handler) operatorAcrossStores(ctx context.Context, request wire.OperatorRequest) (core.Outcome, error) {
	switch typed := request.(type) {
	case *wire.OperatorList:
		entries := handler.collect(ctx, "conversations", func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			return listConversations(ctx, tx, typed.Archived)
		})
		return core.Outcome{Result: singleField("conversations", wire.ListValue(newestFirst(entries, listLimit)))}, nil
	case *wire.OperatorSearch:
		// Compile the query once, and reject a query without words before any store runs it.
		expression, err := matchExpression(typed.Query)
		if err != nil {
			return core.Outcome{}, err
		}
		hits := handler.collect(ctx, "hits", func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			return searchConversations(ctx, tx, selectNewestMatches, expression)
		})
		return core.Outcome{Result: singleField("hits", wire.ListValue(newestFirst(hits, searchLimit)))}, nil
	}
	return core.Outcome{}, errUnknownOperation
}

// listClosedAcrossStores lists the newest closed conversations of every store.
func (handler *Handler) listClosedAcrossStores(ctx context.Context, archived *bool) core.Outcome {
	entries := handler.collect(ctx, "conversations", func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return listClosed(ctx, tx, archived)
	})
	return core.Outcome{Result: singleField("conversations", wire.ListValue(newestFirst(entries, listLimit)))}
}

// collect runs read in every existing store and returns the items of the list field that
// each result holds. A store that fails to open or to answer is skipped and logged, so one
// broken store does not hide the others.
func (handler *Handler) collect(ctx context.Context, field string, read storeRead) []wire.Value {
	keys, err := handler.stores.WorkspaceKeys()
	if err != nil {
		handler.logger.Printf("list across stores could not list the stores: %v", err)
		return nil
	}
	var items []wire.Value
	for _, key := range keys {
		result, err := handler.readResult(ctx, key, read)
		if err != nil {
			handler.logger.Printf("list across stores skipped store %s: %v", key, err)
			continue
		}
		list, _ := result.Get(field)
		items = append(items, list.Items...)
	}
	return items
}

// newestFirst sorts entries by their "created" time, newest first and entries without a
// time last, and keeps at most limit of them. Entries with the same time keep their order.
func newestFirst(entries []wire.Value, limit int) []wire.Value {
	slices.SortStableFunc(entries, func(left, right wire.Value) int {
		leftTime, leftKnown := createdTime(left)
		rightTime, rightKnown := createdTime(right)
		switch {
		case leftKnown != rightKnown:
			if leftKnown {
				return -1
			}
			return 1
		case leftTime > rightTime:
			return -1
		case leftTime < rightTime:
			return 1
		}
		return 0
	})
	return entries[:min(len(entries), limit)]
}

// createdTime returns the "created" time of a list entry or search hit, and whether it
// has one.
func createdTime(entry wire.Value) (int64, bool) {
	created, _ := entry.Get("created")
	return created.IntOf()
}
