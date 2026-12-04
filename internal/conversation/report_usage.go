package conversation

import (
	"context"
	"database/sql"

	"github.com/witseko/agentcy/internal/tokens"
	"github.com/witseko/agentcy/internal/wire"
)

// recordReportedUsage validates the member, records its exact cumulative token usage
// inside the write transaction of scope's store (buffering the ledger sync for
// post-commit), and announces rate-limit windows that crossed an alert threshold. A
// report that carries context_tokens also replaces the member's context fill.
func recordReportedUsage(ctx context.Context, scope writeScope, member *participant, request *wire.ReportUsage) error {
	if member.Retired {
		return reject(retiredError)
	}
	if !member.Open {
		return reject(conversationClosed)
	}
	snapshot, err := tokens.RecordExact(ctx, scope.tx, member.Room, member.ID, tokens.ExactUsage{
		InputTokens: request.InputTokens, OutputTokens: request.OutputTokens,
		CacheReadTokens: request.CacheReadTokens, CacheCreationTokens: request.CacheCreationTokens,
		Source: tokens.SourceReported, Session: usageSession(member, request.Session), Model: request.Model,
	}, scope.now)
	if err != nil {
		return err
	}
	if request.ContextTokens > 0 {
		if err := tokens.RecordContext(ctx, scope.tx, member.ID, request.ContextTokens, request.ContextWindow, scope.now); err != nil {
			return err
		}
	}
	if err := announceLimitWindows(ctx, scope.tx, member, request, scope.now); err != nil {
		return err
	}
	return scope.book.sync(ctx, scope.workspace, snapshot)
}

// usageSession names the usage session a report belongs to. A caller-supplied name gets
// the "agent:" prefix so it cannot collide with the core's own keys. Without one, the key
// comes from the member's token hash, which changes on every join, so a reinvited agent
// that restarts its count from zero adds to the slot instead of replacing it.
func usageSession(member *participant, session *string) string {
	if session != nil {
		return "agent:" + *session
	}
	hash := member.TokenHash.String
	if len(hash) > 16 {
		hash = hash[:16]
	}
	return "join:" + hash
}

// reportUsageSummary builds the report_usage response from a committed status snapshot
// (so the user-level token ledger already reflects the newly synced report).
func reportUsageSummary(ctx context.Context, tx *sql.Tx, book *usageBook, member *participant, now int64) (wire.Value, error) {
	current, err := status(ctx, tx, book, member, now)
	if err != nil {
		return wire.Value{}, err
	}
	result := singleField("participant", wire.TextValue(member.Label))
	if current.own != nil && current.own.usage != nil {
		result.Set("usage", current.own.usage.Value())
	}
	if current.balance != nil {
		result.Set("token_balance", current.balance.Value())
	}
	return result, nil
}
