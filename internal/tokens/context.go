package tokens

import (
	"context"
	"database/sql"
)

// updateParticipantContext stores the latest context fill of a slot. A NULL window means
// the member reported none.
const updateParticipantContext = `UPDATE participant SET context_tokens = ?, context_window = ?, context_updated = ? WHERE id = ?`

// RecordContext stores a slot's context window fill at its latest report, replacing the
// previous value, so a compaction lowers it. contextWindow is 0 when the member reported
// no window size.
func RecordContext(ctx context.Context, tx *sql.Tx, slot, contextTokens, contextWindow, now int64) error {
	var window sql.NullInt64
	if contextWindow > 0 {
		window = sql.NullInt64{Int64: contextWindow, Valid: true}
	}
	_, err := tx.ExecContext(ctx, updateParticipantContext, contextTokens, window, now, slot)
	return err
}

// minReportedContextWindow is the smallest reported window size taken as real; a smaller
// one counts as not reported, like the lower bound of context_window in tokens.json.
const minReportedContextWindow = 1_000

// ContextPercent returns how full a context window is, in whole percent from 0 to 100,
// and whether that is known. A fill above a reported window counts as 100. Without a
// reported window it uses fallbackWindow, and a fill above that proves the fallback
// wrong (a Claude Code chat with the 1M window), so the percent is unknown.
func ContextPercent(contextTokens, contextWindow, fallbackWindow int64) (int64, bool) {
	if contextTokens < 0 {
		return 0, false
	}
	if contextWindow >= minReportedContextWindow {
		return min(100, contextTokens*100/contextWindow), true
	}
	if fallbackWindow <= 0 || contextTokens > fallbackWindow {
		return 0, false
	}
	return contextTokens * 100 / fallbackWindow, true
}
