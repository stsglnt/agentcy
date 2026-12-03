package conversation

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

// usageRows reads the session_usage rows of the harness conversation as
// "session input/output/cache_read/cache_creation" lines.
func (h *cacheHarness) usageRows() []string {
	h.t.Helper()
	opened, err := h.shared.Stores.Open(h.ctx, h.workspace)
	if err != nil {
		h.t.Fatal(err)
	}
	var rows []string
	err = opened.Read(h.ctx, func(tx *sql.Tx) error {
		cursor, err := tx.QueryContext(h.ctx, `SELECT session, input_tokens, output_tokens, cache_read_tokens,
			cache_creation_tokens FROM session_usage ORDER BY session`)
		if err != nil {
			return err
		}
		defer cursor.Close()
		for cursor.Next() {
			var session string
			var input, output, cacheRead, cacheCreation int64
			if err := cursor.Scan(&session, &input, &output, &cacheRead, &cacheCreation); err != nil {
				return err
			}
			rows = append(rows, session+" "+wire.IntValue(input).Compact()+"/"+wire.IntValue(output).Compact()+
				"/"+wire.IntValue(cacheRead).Compact()+"/"+wire.IntValue(cacheCreation).Compact())
		}
		return cursor.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

// A report without a session is stored under the join key, and the cache fields are kept.
func TestReportUsageStoresCacheFieldsUnderTheJoinSession(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	token := h.tokens["Worker"]
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: token, InputTokens: 10, OutputTokens: 5,
		CacheReadTokens: 200, CacheCreationTokens: 30})
	rows := h.usageRows()
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "join:") || !strings.HasSuffix(rows[0], " 10/5/200/30") {
		t.Fatalf("rows = %v", rows)
	}
	if key := strings.Fields(rows[0])[0]; len(key) != len("join:")+16 {
		t.Fatalf("join key %q does not hold 16 hash characters", key)
	}
	// A lower report in the same session keeps the highest counts.
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: token, InputTokens: 4, OutputTokens: 9})
	if rows := h.usageRows(); len(rows) != 1 || !strings.HasSuffix(rows[0], " 10/9/200/30") {
		t.Fatalf("rows after a lower report = %v", rows)
	}
}

// A report from a reinvited and rejoined member adds to the slot instead of replacing it.
func TestReportUsageAfterReinviteAddsToTheSlot(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 100, OutputTokens: 50})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: text(joined, "token"), InputTokens: 7, OutputTokens: 3})
	rows := h.usageRows()
	if len(rows) != 2 {
		t.Fatalf("rows = %v", rows)
	}
	joined7 := strings.HasSuffix(rows[0], " 7/3/0/0") || strings.HasSuffix(rows[1], " 7/3/0/0")
	joined100 := strings.HasSuffix(rows[0], " 100/50/0/0") || strings.HasSuffix(rows[1], " 100/50/0/0")
	if !joined7 || !joined100 {
		t.Fatalf("rows = %v", rows)
	}
}

// A caller-supplied session is stored under the "agent:" prefix, apart from join keys.
func TestReportUsageStoresASuppliedSessionUnderTheAgentPrefix(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	session := "join:0123456789abcdef"
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 1, OutputTokens: 2, Session: &session})
	rows := h.usageRows()
	if len(rows) != 1 || rows[0] != "agent:join:0123456789abcdef 1/2/0/0" {
		t.Fatalf("rows = %v", rows)
	}
}
