package conversation

import (
	"context"
	"database/sql"
	"testing"

	"github.com/witseko/agentcy/internal/fresh"
	"github.com/witseko/agentcy/internal/tokens"
	"github.com/witseko/agentcy/internal/wire"
)

// TestRelaunchedRunUsageAddsToEarlierRun checks that each run counts as its own usage
// session, so a relaunched assignment adds to the slot instead of replacing its total.
func TestRelaunchedRunUsageAddsToEarlierRun(t *testing.T) {
	f := newFixture(t)
	created := f.createRoom(wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, startUnix)
	room := text(created, "conversation")
	var slot int64
	f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return wire.Value{}, tx.QueryRowContext(ctx, `SELECT id FROM participant WHERE label = 'Worker'`).Scan(&slot)
	})
	count := func(value int64) *int64 { return &value }
	record := func(runID string, result fresh.RunResult) {
		f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			run := fresh.Run{ID: runID, Slot: slot, Room: room, State: fresh.StateRunning}
			_, err := recordRunState(ctx, writeScope{tx: tx, book: f.book, workspace: testWorkspace, now: startUnix}, run, fresh.StateRunning, result)
			return wire.Value{}, err
		})
	}
	record("first-run", fresh.RunResult{InputTokens: count(100), OutputTokens: count(10), CacheReadTokens: count(1000)})
	record("first-run", fresh.RunResult{InputTokens: count(50), OutputTokens: count(5)})
	record("second-run", fresh.RunResult{InputTokens: count(7), OutputTokens: count(3), CacheCreationTokens: count(20)})
	// A result without both input and output counts records nothing.
	record("third-run", fresh.RunResult{InputTokens: count(99999)})

	var snapshot *tokens.SlotSnapshot
	f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		var err error
		snapshot, err = tokens.ReadSlotSnapshot(ctx, tx, slot)
		return wire.Value{}, err
	})
	if snapshot == nil || snapshot.InputTokens != 107 || snapshot.OutputTokens != 13 {
		t.Fatalf("snapshot %+v, want input 107 and output 13", snapshot)
	}
	var cacheRead, cacheCreation int64
	f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return wire.Value{}, tx.QueryRowContext(ctx,
			`SELECT sum(cache_read_tokens), sum(cache_creation_tokens) FROM session_usage WHERE slot = ?`, slot).Scan(&cacheRead, &cacheCreation)
	})
	if cacheRead != 1000 || cacheCreation != 20 {
		t.Errorf("cache read %d creation %d, want 1000 and 20", cacheRead, cacheCreation)
	}
}
