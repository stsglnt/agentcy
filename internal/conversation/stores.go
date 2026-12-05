package conversation

// This file answers operator_stores: one summary per store, so the human can trace each
// database file back to its project folder.

import (
	"cmp"
	"context"
	"database/sql"
	"os"
	"slices"

	"github.com/witseko/agentcy/internal/wire"
)

// selectStoreSummary reads a store's number of conversations and its last activity.
// Message IDs grow with time, so the newest message is the one with the highest ID.
const selectStoreSummary = `SELECT (SELECT count(*) FROM conversation), ` +
	`(SELECT max(activity) FROM (SELECT (SELECT message.created FROM message ORDER BY message.id DESC LIMIT 1) AS activity ` +
	`UNION ALL SELECT max(conversation.created) FROM conversation))`

// selectStoreDirectories reads a store's recorded project folders, the folder of the
// newest conversation first.
const selectStoreDirectories = `SELECT conversation.directory FROM conversation WHERE conversation.directory IS NOT NULL ` +
	`GROUP BY conversation.directory ORDER BY max(coalesce(conversation.created, -1)) DESC, max(conversation.rowid) DESC`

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
			if err := tx.QueryRowContext(ctx, selectStoreSummary).Scan(&summary.conversations, &summary.lastActivity); err != nil {
				return wire.Value{}, err
			}
			directory, err := storeDirectory(ctx, tx)
			summary.directory = directory
			return wire.Value{}, err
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

// storeDirectory returns the newest recorded project folder of a store that still exists,
// so a removed worktree does not hide the store. When none exists it returns the newest
// folder, and null when the store records none.
func storeDirectory(ctx context.Context, tx *sql.Tx) (sql.NullString, error) {
	rows, err := tx.QueryContext(ctx, selectStoreDirectories)
	if err != nil {
		return sql.NullString{}, err
	}
	defer rows.Close()
	var newest sql.NullString
	for rows.Next() {
		var directory string
		if err := rows.Scan(&directory); err != nil {
			return sql.NullString{}, err
		}
		if !newest.Valid {
			newest = sql.NullString{String: directory, Valid: true}
		}
		if info, statErr := os.Stat(directory); statErr == nil && info.IsDir() {
			return sql.NullString{String: directory, Valid: true}, nil
		}
	}
	return newest, rows.Err()
}
