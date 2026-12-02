package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestClientKBOperationsSendExpectedJSONLines(t *testing.T) {
	core := startFakeCore(t, func(request map[string]any) string {
		switch request["action"] {
		case "operator_kb_list":
			return `{"result":{"repo":"repo_api","group":"platform","claims":[{"id":"c_1","repo":"repo_api","scope":"auth","kind":"contract","tier":"pending_publish","status":"active","claim":"Tokens expire after 1h.","evidence":[{"path":"internal/auth.go","start_line":10,"end_line":14}]}],"gaps":[{"id":"g_1","target_repo":"repo_web","scope":"headers","question":"Does web send X-Trace?"}]}}`
		case "operator_kb_approve":
			return `{"result":{"claim_id":"c_1","published":true,"tier":"published","target_path":"docs/auth.md"}}`
		case "operator_kb_reject":
			return `{"result":{"claim_id":"c_2","rejected":true,"tier":"rejected"}}`
		case "operator_repo_group":
			return `{"result":{"repo":"repo_api","group":"` + request["group"].(string) + `"}}`
		default:
			return `{"error":"Invalid bridge arguments"}`
		}
	})
	client := NewClient(core.home)

	listed, err := client.KBList(KBListRequest{Directory: "/repo_api", IncludeStale: true})
	if err != nil || listed.Repo != "repo_api" || listed.Group != "platform" || len(listed.Claims) != 1 || len(listed.Gaps) != 1 {
		t.Fatalf("KBList() = %+v, %v", listed, err)
	}
	approved, err := client.KBApprove(KBApproveRequest{Directory: "/repo_api", ClaimID: "c_1"})
	if err != nil || !approved.Published || approved.TargetPath != "docs/auth.md" {
		t.Fatalf("KBApprove() = %+v, %v", approved, err)
	}
	rejected, err := client.KBReject(KBRejectRequest{Directory: "/repo_api", ClaimID: "c_2"})
	if err != nil || !rejected.Rejected || rejected.Tier != "rejected" {
		t.Fatalf("KBReject() = %+v, %v", rejected, err)
	}
	grouped, err := client.RepoGroup(RepoGroupRequest{Directory: "/repo_api", Group: "platform"})
	if err != nil || grouped.Group != "platform" {
		t.Fatalf("RepoGroup(set) = %+v, %v", grouped, err)
	}
	cleared, err := client.RepoGroup(RepoGroupRequest{Directory: "/repo_api", Group: ""})
	if err != nil || cleared.Group != "" {
		t.Fatalf("RepoGroup(clear) = %+v, %v", cleared, err)
	}

	got := core.recorded()
	want := []map[string]any{
		{"version": 1.0, "key": "first-key", "action": "operator_kb_list", "directory": "/repo_api", "include_stale": true},
		{"version": 1.0, "key": "first-key", "action": "operator_kb_approve", "directory": "/repo_api", "claim_id": "c_1"},
		{"version": 1.0, "key": "first-key", "action": "operator_kb_reject", "directory": "/repo_api", "claim_id": "c_2"},
		{"version": 1.0, "key": "first-key", "action": "operator_repo_group", "directory": "/repo_api", "group": "platform"},
		{"version": 1.0, "key": "first-key", "action": "operator_repo_group", "directory": "/repo_api", "group": ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded requests =\n%#v\nwant\n%#v", got, want)
	}
}

func TestClientCreateOmitsIsolatedWhenFalseAndSendsWhenTrue(t *testing.T) {
	core := startFakeCore(t, func(map[string]any) string {
		return `{"result":{"conversation":"0123456789abcdef01234567","invitations":[],"roster":{}}}`
	})
	client := NewClient(core.home)

	if _, err := client.Create(CreateRequest{
		Directory: "/work", Brief: "Plain", Lead: "Lead", Invitees: []string{"W1"},
	}); err != nil {
		t.Fatalf("Create(plain) error = %v", err)
	}
	if _, err := client.Create(CreateRequest{
		Directory: "/work", Brief: "Scoped", Lead: "Lead", Invitees: []string{"W1"}, Isolated: true,
	}); err != nil {
		t.Fatalf("Create(isolated) error = %v", err)
	}
	recorded := core.recorded()
	if len(recorded) != 2 {
		t.Fatalf("recorded %d requests, want 2", len(recorded))
	}
	if _, hasIsolated := recorded[0]["isolated"]; hasIsolated {
		t.Fatalf("plain create unexpectedly sent isolated field: %#v", recorded[0])
	}
	if recorded[1]["isolated"] != true {
		t.Fatalf("isolated create did not send isolated=true: %#v", recorded[1])
	}
}

func TestKBRendersRepoGroupTierBadgesCitationsAndGaps(t *testing.T) {
	fake := &fakeOperator{
		kbList: KBListResult{
			Repo:  "repo_api",
			Group: "platform",
			Claims: []KBClaim{
				{
					ID: "c_1", Repo: "repo_api", Scope: "auth", Kind: "contract",
					Tier: "pending_publish", Status: "active",
					Claim:    "JWT tokens expire in 15 minutes.",
					Evidence: []KBEvidence{{Path: "internal/auth/token.go", StartLine: 12, EndLine: 28, Commit: "abcdef123456", Excerpt: "const tokenTTL = 15 * time.Minute"}},
				},
				{
					ID: "c_2", Repo: "repo_api", Scope: "retry", Kind: "fact",
					Tier: "live_verified", Status: "active",
					Claim:    "Only idempotent jobs retry.",
					Evidence: []KBEvidence{{Path: "internal/worker/retry.go", StartLine: 44, EndLine: 44}},
				},
				{
					ID: "c_3", Repo: "repo_web", Scope: "ui", Kind: "decision",
					Tier: "published", Status: "active",
					Claim:    "Use SSE for progress updates.",
					Evidence: []KBEvidence{{Path: "src/events.ts", StartLine: 5, EndLine: 9}},
				},
				{
					ID: "c_4", Repo: "repo_api", Scope: "db", Kind: "fact",
					Tier: "live_verified", Status: "contested",
					Claim: "WAL mode is enabled on open.",
				},
				{
					ID: "c_5", Repo: "repo_api", Scope: "cache", Kind: "fact",
					Tier: "live_verified", Status: "stale",
					Claim: "Cache TTL defaults to 60s.",
				},
			},
			Gaps: []KBGap{
				{
					ID: "g_1", TargetRepo: "repo_web", Scope: "api-contract",
					Question: "Does the web client send Idempotency-Key?",
				},
			},
		},
	}
	m := sized(newModel(fake, "/tmp/repo_api"), 140, 36)
	m, cmd := press(t, m, "k")
	m = drive(t, m, cmd)

	if m.screen != screenKB {
		t.Fatalf("screen = %v, want screenKB", m.screen)
	}
	if len(fake.kbListCalls) != 1 || !fake.kbListCalls[0].IncludeStale || fake.kbListCalls[0].Directory != "/tmp/repo_api" {
		t.Fatalf("kbListCalls = %+v", fake.kbListCalls)
	}
	rendered := ansi.Strip(m.View().Content)
	wants := []string{
		"KNOWLEDGE BASE",
		"repo_api",
		"GROUP: platform",
		"[PENDING MD]",
		"[LIVE]",
		"[PUBLISHED]",
		"[CONTESTED]",
		"[STALE]",
		"contract",
		"fact",
		"decision",
		"repo_api/auth",
		"JWT tokens expire in 15 minutes.",
		"internal/auth/token.go:12-28",
		"internal/worker/retry.go:44",
		"OPEN KNOWLEDGE GAPS (1)",
		"[GAP -> repo_web] api-contract: Does the web client send Idempotency-Key?",
	}
	for _, want := range wants {
		if !strings.Contains(rendered, want) {
			t.Errorf("KB view missing %q\nrendered:\n%s", want, rendered)
		}
	}
}

func TestKBSanitizesControlCharsAndEscapeSequences(t *testing.T) {
	fake := &fakeOperator{
		kbList: KBListResult{
			Repo:  "repo\x1b]52;c;evil\x07_api",
			Group: "grp\u009b31m\u202e",
			Claims: []KBClaim{
				{
					ID:     "c_\x1b[31m1",
					Repo:   "repo\x1b[2J_api",
					Scope:  "auth\x1b]0;pwn\x07",
					Kind:   "fact\x00",
					Tier:   "pending_publish",
					Status: "active",
					Claim:  "Safe \x1b[31mRED\x1b[0m \u202ereversed \u009b2Jclaim",
					Author: "Agent\x1b[1mX",
					Evidence: []KBEvidence{{
						Path:      "src/\x1b[32mauth.go",
						StartLine: 1,
						EndLine:   2,
						Excerpt:   "line1\x1b]52;c;YWJj\x07\nline2\u009bK",
					}},
				},
			},
			Gaps: []KBGap{
				{
					ID:         "g_1",
					TargetRepo: "repo\x1b[31m_web",
					Scope:      "sec\u202e",
					Question:   "Is \x1b]52;c;bad\x07 stripped?",
				},
			},
		},
	}
	m := sized(newModel(fake, "/tmp/repo_api"), 140, 36)
	m, cmd := press(t, m, "k")
	m = drive(t, m, cmd)

	rawView := m.View().Content
	forbidden := []string{
		"\x1b]52;",
		"\x1b]0;",
		"\x1b[2J",
		"\x1b[31mRED",
		"\x1b[32mauth.go",
		"\u009b",
		"\u202e",
		"\x07",
		"\x00",
	}
	for _, bad := range forbidden {
		if strings.Contains(rawView, bad) {
			t.Errorf("raw KB view retained unsanitized sequence %q", bad)
		}
	}
	plain := ansi.Strip(rawView)
	if !strings.Contains(plain, "\ufffd") {
		t.Errorf("expected control characters to be replaced with U+FFFD for visibility")
	}
	if !strings.Contains(plain, "Safe") || !strings.Contains(plain, "stripped?") {
		t.Errorf("sanitized KB view lost visible text:\n%s", plain)
	}
}

func TestKBKeyHandlingSelectApproveRejectAndSetGroup(t *testing.T) {
	fake := &fakeOperator{
		kbApproveRes: KBApproveResult{ClaimID: "c_1", Published: true, Tier: "published", TargetPath: "docs/auth.md"},
		kbList: KBListResult{
			Repo:  "repo_api",
			Group: "",
			Claims: []KBClaim{
				{ID: "c_1", Repo: "repo_api", Scope: "auth", Kind: "fact", Tier: "pending_publish", Status: "active", Claim: "First claim"},
				{ID: "c_2", Repo: "repo_api", Scope: "retry", Kind: "decision", Tier: "live_verified", Status: "active", Claim: "Second claim"},
			},
		},
	}
	m := sized(newModel(fake, "/tmp/repo_api"), 140, 34)
	m, cmd := press(t, m, "k")
	m = drive(t, m, cmd)
	if m.kb.selected != 0 {
		t.Fatalf("initial selected = %d, want 0", m.kb.selected)
	}

	// Move down with j and back up with k.
	m, _ = press(t, m, "j")
	if m.kb.selected != 1 {
		t.Fatalf("after j selected = %d, want 1", m.kb.selected)
	}
	m, _ = press(t, m, "k")
	if m.kb.selected != 0 {
		t.Fatalf("after k selected = %d, want 0", m.kb.selected)
	}

	// Press a to approve claim c_1.
	m, cmd = press(t, m, "a")
	m = drive(t, m, cmd)
	if len(fake.kbApproveCalls) != 1 || fake.kbApproveCalls[0] != (KBApproveRequest{Directory: "/tmp/repo_api", ClaimID: "c_1"}) {
		t.Fatalf("kbApproveCalls = %+v", fake.kbApproveCalls)
	}
	if m.popup.kind != popupSuccess || !strings.Contains(m.popup.text, "docs/auth.md") {
		t.Fatalf("approve popup = %+v", m.popup)
	}

	// Select claim c_2 and press x to reject it.
	m, _ = press(t, m, "j")
	m, cmd = press(t, m, "x")
	m = drive(t, m, cmd)
	if len(fake.kbRejectCalls) != 1 || fake.kbRejectCalls[0] != (KBRejectRequest{Directory: "/tmp/repo_api", ClaimID: "c_2"}) {
		t.Fatalf("kbRejectCalls = %+v", fake.kbRejectCalls)
	}
	if m.popup.kind != popupSuccess || !strings.Contains(m.popup.text, "c_2") {
		t.Fatalf("reject popup = %+v", m.popup)
	}

	// Press g to open the group editor modal, cancel with esc.
	m, _ = press(t, m, "g")
	if m.prompt.kind != promptRepoGroup || !strings.Contains(ansi.Strip(m.View().Content), "Set repository group") {
		t.Fatalf("group modal did not open")
	}
	m, _ = press(t, m, "esc")
	if m.prompt.kind == promptRepoGroup || len(fake.repoGroupCalls) != 0 {
		t.Fatalf("esc should cancel group modal without calling RepoGroup")
	}

	// Press g again, type "core-mesh", and press enter.
	m, _ = press(t, m, "g")
	m = typeText(t, m, "core-mesh")
	m, cmd = press(t, m, "enter")
	m = drive(t, m, cmd)
	if len(fake.repoGroupCalls) != 1 || fake.repoGroupCalls[0] != (RepoGroupRequest{Directory: "/tmp/repo_api", Group: "core-mesh"}) {
		t.Fatalf("repoGroupCalls = %+v", fake.repoGroupCalls)
	}
	if m.kb.group != "core-mesh" || !strings.Contains(ansi.Strip(m.View().Content), "GROUP: core-mesh") {
		t.Fatalf("group = %q, view did not update badge", m.kb.group)
	}

	// Press esc to return to home.
	m, cmd = press(t, m, "esc")
	m = drive(t, m, cmd)
	if m.screen != screenHome {
		t.Fatalf("after esc screen = %v, want screenHome", m.screen)
	}
}

func TestCtrlKOpensKBFromChatAndEscReturnsToChat(t *testing.T) {
	fake := &fakeOperator{kbList: KBListResult{Repo: "repo_api"}}
	m := sized(chatModel(t, fake), 140, 34)

	m, cmd := press(t, m, "ctrl+k")
	m = drive(t, m, cmd)
	if m.screen != screenKB {
		t.Fatalf("screen = %v, want screenKB", m.screen)
	}
	m, cmd = press(t, m, "esc")
	m = drive(t, m, cmd)
	if m.screen != screenChat {
		t.Fatalf("after esc screen = %v, want screenChat", m.screen)
	}
}

func TestKBOlderCoreFallbackShowsUnavailable(t *testing.T) {
	fake := &fakeOperator{
		kbListErr: &CoreError{Message: invalidArgumentsError},
	}
	m := sized(newModel(fake, "/tmp/repo_api"), 120, 30)
	m, cmd := press(t, m, "k")
	m = drive(t, m, cmd)

	if !m.kb.unavailable {
		t.Fatal("expected m.kb.unavailable to be true")
	}
	if m.popup.kind != popupNone {
		t.Fatalf("expected no disruptive error popup on older core, got %+v", m.popup)
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "Knowledge base unavailable") {
		t.Fatalf("expected fallback message in view:\n%s", plain)
	}
	// Action keys should safely no-op while unavailable.
	m, cmd = press(t, m, "a")
	m = drive(t, m, cmd)
	m, cmd = press(t, m, "x")
	m = drive(t, m, cmd)
	m, cmd = press(t, m, "g")
	m = drive(t, m, cmd)
	if len(fake.kbApproveCalls) != 0 || len(fake.kbRejectCalls) != 0 || len(fake.repoGroupCalls) != 0 || m.prompt.kind == promptRepoGroup {
		t.Fatalf("unexpected mutations while KB unavailable")
	}
}

func TestKBEmptyAndUnreachableFallbacks(t *testing.T) {
	fake := &fakeOperator{kbList: KBListResult{Repo: "repo_empty"}}
	m := sized(newModel(fake, "/tmp/repo_empty"), 120, 30)
	m, cmd := press(t, m, "k")
	m = drive(t, m, cmd)

	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "No verified claims or open knowledge gaps yet.") {
		t.Fatalf("empty KB view missing guidance:\n%s", plain)
	}
	// Approving or rejecting with no claims should not send an RPC.
	m, _ = press(t, m, "a")
	m, _ = press(t, m, "x")
	if len(fake.kbApproveCalls) != 0 || len(fake.kbRejectCalls) != 0 {
		t.Fatalf("empty KB sent unexpected approve/reject")
	}

	// Unreachable core marks offline and renders unavailable fallback.
	fake.kbListErr = errCoreUnreachable
	m, cmd = press(t, m, "r")
	m = drive(t, m, cmd)
	if !m.offline || !m.kb.unavailable || !strings.Contains(ansi.Strip(m.View().Content), "Knowledge base unavailable") {
		t.Fatalf("offline=%v unavailable=%v", m.offline, m.kb.unavailable)
	}
}

func TestNewChatIsolatedTasksToggleSendsIsolatedFlag(t *testing.T) {
	fake := &fakeOperator{}
	m := sized(newModel(fake, "/work"), 120, 40)
	m, cmd := press(t, m, "n")
	m = drive(t, m, cmd)
	m = typeText(t, m, "Run isolated analysis")

	m, _ = press(t, m, "tab") // lead name
	m, _ = press(t, m, "tab") // open invite
	m, _ = press(t, m, "tab") // isolated tasks
	if kind, _ := m.form.field(m.form.focus); kind != fieldIsolated {
		t.Fatalf("focus = %d, want fieldIsolated (%d)", m.form.focus, fieldIsolated)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "[ ] Isolated tasks") {
		t.Fatalf("expected unchecked Isolated tasks toggle in form")
	}
	m, _ = press(t, m, "space")
	if !m.form.isolated {
		t.Fatal("space did not toggle isolated on")
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "[x] Isolated tasks") || !strings.Contains(view, "Isolated tasks on") {
		t.Fatalf("expected checked Isolated tasks toggle and summary in form:\n%s", view)
	}
	m, cmd = press(t, m, "ctrl+s")
	m = drive(t, m, cmd)
	if len(fake.creates) != 1 || !fake.creates[0].Isolated {
		t.Fatalf("creates = %+v, want Isolated=true", fake.creates)
	}
}
