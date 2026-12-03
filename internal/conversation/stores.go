package conversation

// This file answers operator_stores: one summary per store, so the human can trace each
// database file back to its project folder.

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/witseko/agentcy/internal/wire"
)

// selectStoreSummary reads a store's newest recorded project folder, its number of
// conversations, and its last activity. Message IDs grow with time, so the newest message
// is the one with the highest ID.
const selectStoreSummary = `SELECT (SELECT conversation.directory FROM conversation WHERE conversation.directory IS NOT NULL ` +
	`ORDER BY conversation.created IS NULL, conversation.created DESC, conversation.rowid DESC LIMIT 1), ` +
	`(SELECT count(*) FROM conversation), ` +
	`(SELECT max(activity) FROM (SELECT (SELECT message.created FROM message ORDER BY message.id DESC LIMIT 1) AS activity ` +
	`UNION ALL SELECT max(conversation.created) FROM conversation))`

// storeSummary is one store as operator_stores reports it.
type storeSummary struct {
	key           string
	directory     sql.NullString
	conversations int64
	lastActivity  sql.NullInt64
}

// listStores summarizes every store, the most recently active first. A store that fails to
// open or to answer is skipped and logged.
func (handler *Handler) listStores(ctx context.Context) (wire.Value, error) {
	keys, err := handler.stores.WorkspaceKeys()
	if err != nil {
		return wire.Value{}, err
	}
	summaries := make([]storeSummary, 0, len(keys))
	for _, key := range keys {
		summary := storeSummary{key: key}
		_, err := handler.readResult(ctx, key, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			scanErr := tx.QueryRowContext(ctx, selectStoreSummary).Scan(&summary.directory, &summary.conversations, &summary.lastActivity)
			return wire.Value{}, scanErr
		})
		if err != nil {
			handler.logger.Printf("store list skipped store %s: %v", key, err)
			continue
		}
		summaries = append(summaries, summary)
	}
	slices.SortStableFunc(summaries, func(left, right storeSummary) int {
		if left.lastActivity.Valid != right.lastActivity.Valid {
			if left.lastActivity.Valid {
				return -1
			}
			return 1
		}
		return cmp.Compare(right.lastActivity.Int64, left.lastActivity.Int64)
	})
	stores := make([]wire.Value, 0, len(summaries))
	for _, summary := range summaries {
		entry := wire.NewObject()
		entry.Set("key", wire.TextValue(summary.key))
		entry.Set("directory", nullableText(summary.directory))
		entry.Set("conversations", wire.IntValue(summary.conversations))
		entry.Set("last_activity", nullableInt(summary.lastActivity))
		stores = append(stores, entry)
	}
	return singleField("stores", wire.ListValue(stores)), nil
}
