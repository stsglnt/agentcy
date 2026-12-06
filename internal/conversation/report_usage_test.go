package conversation

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/tokens"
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

// A reinvite starts the seat's usage from zero, while the conversation total keeps what
// the earlier chat spent and adds what the new chat reports.
func TestReinviteResetsSeatUsageButKeepsTheConversationTotal(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 100, OutputTokens: 50})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if tokens := field(status, "members", "Worker", "usage", "conversation_tokens").Compact(); tokens != "0" {
		t.Fatalf("seat conversation_tokens after the reinvite = %s, want 0", tokens)
	}
	if total := field(status, "token_usage", "total_tokens").Compact(); total != "150" {
		t.Fatalf("conversation total_tokens after the reinvite = %s, want 150", total)
	}
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: text(joined, "token"), InputTokens: 7, OutputTokens: 3})
	status = h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if tokens := field(status, "members", "Worker", "usage", "conversation_tokens").Compact(); tokens != "10" {
		t.Fatalf("seat conversation_tokens after the new report = %s, want 10", tokens)
	}
	if total := field(status, "token_usage", "total_tokens").Compact(); total != "160" {
		t.Fatalf("conversation total_tokens after the new report = %s, want 160", total)
	}
}

// A reinvite without a model drops the seat's old model, and the new chat's first report
// that names a model binds the seat to it.
func TestReinviteReplacesTheSeatModel(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	oldModel, newModel := "zai/glm-5", "gpt-6"
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 10, OutputTokens: 5, Model: &oldModel})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if model, found := field(status, "members", "Worker", "usage").Get("model"); found && model.Text != "" {
		t.Fatalf("model %s survived the reinvite", model.Compact())
	}
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: text(joined, "token"), InputTokens: 1, OutputTokens: 1, Model: &newModel})
	status = h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if model := field(status, "members", "Worker", "usage", "model").Compact(); model != `"gpt-6"` {
		t.Fatalf("seat model after the new report = %s, want \"gpt-6\"", model)
	}
}

// After a reinvite onto another model, the ledger keeps the earlier chat's spend under
// the earlier model and counts only the new chat's spend under the new model.
func TestReinviteKeepsTheLedgerSpendOfTheEarlierModel(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	oldModel, newModel := "zai/glm-5", "gpt-6"
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 100, OutputTokens: 50, Model: &oldModel})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: text(joined, "token"), InputTokens: 7, OutputTokens: 3, Model: &newModel})
	ledger, err := h.shared.Stores.OpenLedger(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	spend, err := tokens.ModelSpend(h.ctx, ledger, []string{oldModel, newModel}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{oldModel: 150, newModel: 10}; !reflect.DeepEqual(spend, want) {
		t.Fatalf("ledger spend = %v, want %v", spend, want)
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

// contextPercent reads members.<name>.usage.context_percent from a status, and false when
// it is absent.
func contextPercent(status wire.Value, name string) (int64, bool) {
	percent, found := field(status, "members", name, "usage").Get("context_percent")
	if !found {
		return 0, false
	}
	return percent.IntOf()
}

// A report with context_tokens sets the member's context fill, the latest report wins,
// and a report without it keeps the stored fill. Every member status, the operator's
// status included, shows it as usage.context_percent.
func TestReportUsageStoresTheLatestContextFill(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	token := h.tokens["Worker"]
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if _, found := contextPercent(status, "Worker"); found {
		t.Fatalf("context_percent before any report: %s", status.Compact())
	}
	reported := h.member(&wire.ReportUsage{Workspace: h.workspace, Token: token, InputTokens: 10, OutputTokens: 5, ContextTokens: 120_000})
	if percent, _ := field(reported, "usage").Get("context_percent"); percent.Compact() != "60" {
		t.Fatalf("report_usage result: %s", reported.Compact())
	}
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: token, InputTokens: 20, OutputTokens: 9, ContextTokens: 40_000, ContextWindow: 400_000})
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: token, InputTokens: 30, OutputTokens: 9})
	for _, viewer := range []string{"Lead", "Worker"} {
		status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens[viewer]})
		if percent, found := contextPercent(status, "Worker"); !found || percent != 10 {
			t.Errorf("%s sees context_percent %d (found %v), want 10", viewer, percent, found)
		}
	}
	show := h.operator(h.handler, &wire.OperatorShow{ConversationHeader: h.conversationHeader(), Tail: true})
	if percent, found := contextPercent(field(show, "status"), "Worker"); !found || percent != 10 {
		t.Errorf("operator_show context_percent %d (found %v), want 10", percent, found)
	}
}

// A reinvite clears the context fill, since the new session starts empty.
func TestReinviteClearsTheContextFill(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 10, OutputTokens: 5, ContextTokens: 180_000, ContextWindow: 200_000})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if percent, found := contextPercent(status, "Worker"); found {
		t.Fatalf("context_percent %d survived the reinvite", percent)
	}
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: text(joined, "token"), InputTokens: 1, OutputTokens: 1, ContextTokens: 20_000})
	status = h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if percent, _ := contextPercent(status, "Worker"); percent != 10 {
		t.Fatalf("context_percent after rejoin = %d, want 10", percent)
	}
}
