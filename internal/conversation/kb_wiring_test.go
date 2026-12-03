package conversation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// makeKBTestRepo creates a temporary directory with files and returns its canonical path
// and workspace key.
func makeKBTestRepo(t *testing.T, name string, files map[string]string) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	realDir, err := paths.RealPath(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	key, err := paths.WorkspaceKey(realDir, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	return realDir, key
}

// newKBTestHandler creates a Handler wired to a fresh temp data directory.
func newKBTestHandler(t *testing.T) (*Handler, Shared) {
	t.Helper()
	shared := newTestShared(t, t.TempDir(), log.New(io.Discard, "", 0))
	return NewHandler(shared, os.Environ(), nil), shared
}

// strPtr returns a pointer to s.
func strPtr(s string) *string { return &s }

// intPtr returns a pointer to n.
func intPtr(n int64) *int64 { return &n }

func TestCrossRepoKBEndToEndWiring(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, _ := newKBTestHandler(t)
	now := time.Unix(startUnix, 0)

	apiReadme := "# API Service\n\nHuman-authored intro.\n"
	apiDir, apiKey := makeKBTestRepo(t, "repo-api", map[string]string{
		"README.md":     apiReadme,
		"auth/token.go": "package auth\nconst TokenTTLMinutes = 15\nconst HeaderName = \"X-Auth-Token\"\n",
	})
	webDir, webKey := makeKBTestRepo(t, "repo-web", map[string]string{
		"README.md": "# Web Client\n",
	})

	// Group both repos via OperatorRepoGroup without any existing conversation stores.
	for _, dir := range []string{apiDir, webDir} {
		out, err := handler.Operator(ctx, &wire.OperatorRepoGroup{
			CheckoutHeader: wire.CheckoutHeader{Directory: dir},
			Group:          "acme-platform",
		}, now)
		if err != nil {
			t.Fatalf("OperatorRepoGroup(%s): %v", dir, err)
		}
		grp, _ := out.Result.Get("group")
		if grp.StringOf() != "acme-platform" {
			t.Fatalf("group = %q, want acme-platform", grp.StringOf())
		}
	}

	// Record a pending Markdown contract claim in repo-api.
	recOut, err := handler.Member(ctx, &wire.RecordFinding{
		Workspace:       apiKey,
		Directory:       apiDir,
		SubmissionID:    "sub-ttl-1",
		Scope:           "auth/tokens",
		Kind:            "contract",
		Claim:           "Access tokens expire after 15 minutes",
		ProposeMarkdown: true,
		Evidence: []wire.FindingEvidence{{
			Path:      "auth/token.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   "const TokenTTLMinutes = 15",
		}},
	}, now)
	if err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}
	claimIDVal, _ := recOut.Result.Get("id")
	claimID := claimIDVal.StringOf()
	tierVal, _ := recOut.Result.Get("tier")
	if tierVal.StringOf() != "pending_publish" || !strings.HasPrefix(claimID, "c_") {
		t.Fatalf("unexpected RecordFinding result: %s", recOut.Result.Compact())
	}

	// SearchKB from repo-web discovers repo-api's verified claim across repos.
	searchOut, err := handler.Member(ctx, &wire.SearchKB{
		Workspace: webKey,
		Directory: strPtr(webDir),
		Query:     "tokens expire",
	}, now)
	if err != nil {
		t.Fatalf("SearchKB: %v", err)
	}
	claimsVal, _ := searchOut.Result.Get("claims")
	if len(claimsVal.Items) != 1 {
		t.Fatalf("expected 1 cross-repo claim, got %s", searchOut.Result.Compact())
	}

	// RequestKB from repo-web targeting repo-api opens a gap; repo-api resolves it.
	reqOut, err := handler.Member(ctx, &wire.RequestKB{
		Workspace:    webKey,
		Directory:    strPtr(webDir),
		SubmissionID: "gap-sub-1",
		TargetRepo:   "repo-api",
		Scope:        strPtr("auth/headers"),
		Question:     "Which header carries the auth token?",
	}, now)
	if err != nil {
		t.Fatalf("RequestKB: %v", err)
	}
	gapObj, _ := reqOut.Result.Get("gap")
	gapIDVal, _ := gapObj.Get("id")
	gapID := gapIDVal.StringOf()
	if !strings.HasPrefix(gapID, "g_") {
		t.Fatalf("unexpected gap ID: %s", reqOut.Result.Compact())
	}

	resolveOut, err := handler.Member(ctx, &wire.RecordFinding{
		Workspace:    apiKey,
		Directory:    apiDir,
		SubmissionID: "sub-hdr-1",
		Scope:        "auth/headers",
		Kind:         "contract",
		Claim:        "Auth token is sent in X-Auth-Token",
		ResolvesGap:  strPtr(gapID),
		Evidence: []wire.FindingEvidence{{
			Path:      "auth/token.go",
			StartLine: 3,
			EndLine:   3,
			Excerpt:   `const HeaderName = "X-Auth-Token"`,
		}},
	}, now)
	if err != nil {
		t.Fatalf("resolving RecordFinding: %v", err)
	}
	hdrClaimIDVal, _ := resolveOut.Result.Get("id")
	hdrClaimID := hdrClaimIDVal.StringOf()

	// OperatorKBList from repo-web shows both claims and 0 open gaps.
	listOut, err := handler.Operator(ctx, &wire.OperatorKBList{
		CheckoutHeader: wire.CheckoutHeader{Directory: webDir},
		IncludeStale:   true,
	}, now)
	if err != nil {
		t.Fatalf("OperatorKBList: %v", err)
	}
	listedClaims, _ := listOut.Result.Get("claims")
	listedGaps, _ := listOut.Result.Get("gaps")
	if len(listedClaims.Items) != 2 || len(listedGaps.Items) != 0 {
		t.Fatalf("unexpected OperatorKBList: %s", listOut.Result.Compact())
	}

	// OperatorKBApprove publishes claimID to repo-api/README.md preserving human prose.
	approveOut, err := handler.Operator(ctx, &wire.OperatorKBApprove{
		CheckoutHeader: wire.CheckoutHeader{Directory: apiDir},
		ClaimID:        claimID,
		TargetPath:     strPtr("README.md"),
	}, now)
	if err != nil {
		t.Fatalf("OperatorKBApprove: %v", err)
	}
	pubVal, _ := approveOut.Result.Get("published")
	if !pubVal.Truthy() {
		t.Fatalf("expected published=true, got %s", approveOut.Result.Compact())
	}
	readmeBytes, err := os.ReadFile(filepath.Join(apiDir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(readmeBytes), apiReadme) || !strings.Contains(string(readmeBytes), "## Verified claims") || !strings.Contains(string(readmeBytes), claimID) {
		t.Fatalf("README.md mismatch:\n%s", string(readmeBytes))
	}

	// OperatorKBReject marks the second claim rejected without touching Markdown.
	rejectOut, err := handler.Operator(ctx, &wire.OperatorKBReject{
		CheckoutHeader: wire.CheckoutHeader{Directory: apiDir},
		ClaimID:        hdrClaimID,
	}, now)
	if err != nil {
		t.Fatalf("OperatorKBReject: %v", err)
	}
	rejVal, _ := rejectOut.Result.Get("rejected")
	if !rejVal.Truthy() {
		t.Fatalf("expected rejected=true, got %s", rejectOut.Result.Compact())
	}

	// Editing the cited file in repo-api flips claimID to stale on next SearchKB.
	if err := os.WriteFile(filepath.Join(apiDir, "auth/token.go"), []byte("package auth\nconst TokenTTLMinutes = 30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	staleOut, err := handler.Member(ctx, &wire.SearchKB{
		Workspace: webKey,
		Directory: strPtr(webDir),
		Query:     "tokens expire",
	}, now.Add(time.Second))
	if err != nil {
		t.Fatalf("SearchKB after edit: %v", err)
	}
	staleClaims, _ := staleOut.Result.Get("claims")
	if len(staleClaims.Items) != 1 {
		t.Fatalf("expected 1 claim, got %s", staleOut.Result.Compact())
	}
	statusVal, _ := staleClaims.Items[0].Get("status")
	if statusVal.StringOf() != "stale" {
		t.Fatalf("expected status=stale after file edit, got %q", statusVal.StringOf())
	}
}

func TestKBSecurityRejections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, _ := newKBTestHandler(t)
	now := time.Unix(startUnix, 0)

	apiDir, apiKey := makeKBTestRepo(t, "repo-api", map[string]string{
		"README.md": "# API\n",
		"code.go":   "package code\nvar X = 1\n",
	})
	otherDir, _ := makeKBTestRepo(t, "repo-other", map[string]string{
		"secret.txt": "TOP_SECRET_VALUE\n",
	})
	if err := os.Symlink(filepath.Join(otherDir, "secret.txt"), filepath.Join(apiDir, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	// Mismatched checkout directory for workspace key is rejected.
	_, err := handler.Member(ctx, &wire.RecordFinding{
		Workspace:    apiKey,
		Directory:    otherDir,
		SubmissionID: "bad-dir",
		Scope:        "sec",
		Kind:         "fact",
		Claim:        "Foreign checkout attempt",
		Evidence:     []wire.FindingEvidence{{Path: "secret.txt", StartLine: 1, EndLine: 1, Excerpt: "TOP_SECRET_VALUE"}},
	}, now)
	if !isRejection(err) || !strings.Contains(err.Error(), "outside the requested workspace") {
		t.Fatalf("expected workspace mismatch rejection, got %v", err)
	}

	// Invalid optional token is rejected.
	_, err = handler.Member(ctx, &wire.SearchKB{
		Workspace: apiKey,
		Directory: strPtr(apiDir),
		Token:     strPtr("bogus-token-value"),
		Query:     "anything",
	}, now)
	if !isRejection(err) || err.Error() != invalidToken {
		t.Fatalf("expected invalidToken rejection, got %v", err)
	}

	// Symlink escape and .. traversal are rejected as user rejections.
	for _, badPath := range []string{"escape.txt", "../repo-other/secret.txt"} {
		_, err = handler.Member(ctx, &wire.RecordFinding{
			Workspace:    apiKey,
			Directory:    apiDir,
			SubmissionID: "esc-" + badPath,
			Scope:        "sec",
			Kind:         "fact",
			Claim:        "Symlink or traversal escape",
			Evidence:     []wire.FindingEvidence{{Path: badPath, StartLine: 1, EndLine: 1, Excerpt: "TOP_SECRET_VALUE"}},
		}, now)
		if !isRejection(err) {
			t.Fatalf("path %q expected rejection, got %v", badPath, err)
		}
	}

	// Hallucinated excerpt is rejected.
	_, err = handler.Member(ctx, &wire.RecordFinding{
		Workspace:    apiKey,
		Directory:    apiDir,
		SubmissionID: "hallucinated",
		Scope:        "sec",
		Kind:         "fact",
		Claim:        "Hallucinated code",
		Evidence:     []wire.FindingEvidence{{Path: "code.go", StartLine: 2, EndLine: 2, Excerpt: "var X = 999"}},
	}, now)
	if !isRejection(err) || !strings.Contains(err.Error(), "Evidence mismatch") {
		t.Fatalf("expected Evidence mismatch rejection, got %v", err)
	}
}

func TestIsolatedModeWiringAndKBDeltas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, _ := newKBTestHandler(t)
	now := time.Unix(startUnix, 0)

	repoDir, repoKey := makeKBTestRepo(t, "repo-iso", map[string]string{
		"README.md": "# Isolated\n",
		"main.go":   "package main\nconst Port = 8080\nconst Mode = \"strict\"\n",
	})

	// Record one verified claim before creating conversations.
	if _, err := handler.Member(ctx, &wire.RecordFinding{
		Workspace:    repoKey,
		Directory:    repoDir,
		SubmissionID: "iso-claim-1",
		Scope:        "server/port",
		Kind:         "fact",
		Claim:        "Server listens on port 8080",
		Evidence:     []wire.FindingEvidence{{Path: "main.go", StartLine: 2, EndLine: 2, Excerpt: "const Port = 8080"}},
	}, now); err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}

	// Non-isolated conversation must NOT emit kb_deltas or isolated field.
	normOut, err := handler.Member(ctx, &wire.Create{
		Workspace: repoKey,
		Brief:     "Regular chat",
		Initiator: "Lead",
		Invitees:  []wire.Slot{{Name: "Worker"}},
	}, now)
	if err != nil {
		t.Fatalf("Create regular: %v", err)
	}
	normToken, _ := normOut.Result.Get("token")
	normRead, err := handler.Member(ctx, &wire.Read{
		Workspace: repoKey,
		Token:     normToken.StringOf(),
		After:     0,
	}, now)
	if err != nil {
		t.Fatalf("Read regular: %v", err)
	}
	if _, hasDeltas := normRead.Result.Get("kb_deltas"); hasDeltas {
		t.Fatalf("non-isolated read must not carry kb_deltas: %s", normRead.Result.Compact())
	}

	// Isolated conversation via wire.Create{Isolated: true}.
	isoOut, err := handler.Member(ctx, &wire.Create{
		Workspace: repoKey,
		Brief:     "Isolated sprint",
		Initiator: "Lead",
		Invitees:  []wire.Slot{{Name: "Alice"}},
		Isolated:  true,
	}, now)
	if err != nil {
		t.Fatalf("Create isolated: %v", err)
	}
	leadTokenVal, _ := isoOut.Result.Get("token")
	leadToken := leadTokenVal.StringOf()
	invObj, _ := isoOut.Result.Get("invitations")
	aliceCode, _ := invObj.Get("Alice")
	joinOut, err := handler.Member(ctx, &wire.Join{Workspace: repoKey, Code: aliceCode.StringOf()}, now)
	if err != nil {
		t.Fatalf("Join Alice: %v", err)
	}
	aliceTokenVal, _ := joinOut.Result.Get("token")
	aliceToken := aliceTokenVal.StringOf()

	// Lead posts a pool task (no `to`) and a superseded note via wire.Post{Supersedes: ...}.
	taskOut, err := handler.Member(ctx, &wire.Post{
		Workspace:    repoKey,
		Token:        leadToken,
		SubmissionID: "pool-1",
		Kind:         "task",
		Body:         "Audit port config",
		DueMinutes:   intPtr(30),
	}, now)
	if err != nil {
		t.Fatalf("Post pool task: %v", err)
	}
	taskIDVal, _ := taskOut.Result.Get("message_id")
	taskID, _ := taskIDVal.IntOf()
	if taskID <= 0 {
		t.Fatalf("expected positive message_id, got %s", taskOut.Result.Compact())
	}

	firstNote, err := handler.Member(ctx, &wire.Post{
		Workspace:    repoKey,
		Token:        leadToken,
		SubmissionID: "note-1",
		Kind:         "note",
		To:           strPtr("Alice"),
		Body:         "Old draft update",
	}, now)
	if err != nil {
		t.Fatalf("Post note-1: %v", err)
	}
	firstNoteIDVal, _ := firstNote.Result.Get("message_id")
	firstNoteID, _ := firstNoteIDVal.IntOf()
	if firstNoteID <= 0 {
		t.Fatalf("expected positive firstNote message_id, got %s", firstNote.Result.Compact())
	}

	if _, err := handler.Member(ctx, &wire.Post{
		Workspace:    repoKey,
		Token:        leadToken,
		SubmissionID: "note-2",
		Kind:         "note",
		To:           strPtr("Alice"),
		Body:         "Current update",
		Supersedes:   intPtr(firstNoteID),
	}, now); err != nil {
		t.Fatalf("Post superseding note: %v", err)
	}

	// Alice claims the pool task via wire.ClaimTask -> gets task + kb_deltas!
	claimOut, err := handler.Member(ctx, &wire.ClaimTask{
		Workspace: repoKey,
		Token:     aliceToken,
	}, now)
	if err != nil {
		t.Fatalf("ClaimTask: %v", err)
	}
	claimedID, _ := claimOut.Result.Get("task_id")
	if id, _ := claimedID.IntOf(); id != taskID {
		t.Fatalf("claimed task_id = %d, want %d", id, taskID)
	}
	claimDeltas, hasDeltas := claimOut.Result.Get("kb_deltas")
	if !hasDeltas {
		t.Fatalf("expected kb_deltas on isolated claim_task, got %s", claimOut.Result.Compact())
	}
	deltaClaims, _ := claimDeltas.Get("claims")
	if len(deltaClaims.Items) != 1 {
		t.Fatalf("expected 1 claim in claim_task kb_deltas, got %s", claimDeltas.Compact())
	}

	// Alice's ReadPage (after > 0) sees no duplicate kb_deltas yet, and omits superseded note-1.
	page1, err := handler.ReadPage(ctx, &wire.Read{
		Workspace: repoKey,
		Token:     aliceToken,
		After:     1,
	}, now)
	if err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if _, hasDup := page1.Page.Get("kb_deltas"); hasDup {
		t.Fatalf("expected no duplicate kb_deltas before new claim, got %s", page1.Page.Compact())
	}
	if strings.Contains(page1.Page.Compact(), "Old draft update") {
		t.Fatalf("superseded message leaked into isolated read: %s", page1.Page.Compact())
	}

	// Record a second finding; Alice's next ReadPage + FinishListen delivers and advances it.
	if _, err := handler.Member(ctx, &wire.RecordFinding{
		Workspace:    repoKey,
		Directory:    repoDir,
		SubmissionID: "iso-claim-2",
		Scope:        "server/mode",
		Kind:         "fact",
		Claim:        "Server runs in strict mode",
		Evidence:     []wire.FindingEvidence{{Path: "main.go", StartLine: 3, EndLine: 3, Excerpt: `const Mode = "strict"`}},
	}, now.Add(time.Second)); err != nil {
		t.Fatalf("RecordFinding 2: %v", err)
	}
	page2, err := handler.ReadPage(ctx, &wire.Read{
		Workspace: repoKey,
		Token:     aliceToken,
		After:     1,
	}, now.Add(time.Second))
	if err != nil {
		t.Fatalf("ReadPage 2: %v", err)
	}
	if _, hasNew := page2.Page.Get("kb_deltas"); !hasNew {
		t.Fatalf("expected kb_deltas on isolated ReadPage after new claim: %s", page2.Page.Compact())
	}
	if _, err := handler.FinishListen(ctx, &wire.Read{
		Workspace: repoKey,
		Token:     aliceToken,
		After:     1,
	}, page2.Page, false, now.Add(time.Second)); err != nil {
		t.Fatalf("FinishListen: %v", err)
	}
	page3, err := handler.ReadPage(ctx, &wire.Read{
		Workspace: repoKey,
		Token:     aliceToken,
		After:     1,
	}, now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("ReadPage 3: %v", err)
	}
	if _, hasDup := page3.Page.Get("kb_deltas"); hasDup {
		t.Fatalf("expected kb_deltas cursor advanced by FinishListen, got %s", page3.Page.Compact())
	}

	// OperatorCreate with Isolated: true also creates an isolated conversation.
	opIso, err := handler.Operator(ctx, &wire.OperatorCreate{
		CheckoutHeader: wire.CheckoutHeader{Directory: repoDir},
		Brief:          "Operator isolated room",
		Lead:           "Lead",
		Invitees:       []wire.Slot{{Name: "Bob"}},
		Isolated:       true,
	}, now)
	if err != nil {
		t.Fatalf("OperatorCreate isolated: %v", err)
	}
	if isoVal, _ := opIso.Result.Get("isolated"); !isoVal.Truthy() {
		t.Fatalf("expected isolated=true on OperatorCreate result: %s", opIso.Result.Compact())
	}
}

func TestIsolatedReadDeliversStaleClaimOnce(t *testing.T) {
	t.Parallel()
	handler, _ := newKBTestHandler(t)
	dir, key := makeKBTestRepo(t, "repo-stale", map[string]string{
		"README.md":   "# Stale claim test\n",
		"version.txt": "Version one\n",
	})
	record := mustMember(t, handler, &wire.RecordFinding{
		Workspace: key, Directory: dir, SubmissionID: "version-claim",
		Scope: "version", Kind: "fact", Claim: "Version one is installed",
		Evidence: []wire.FindingEvidence{{Path: "version.txt", StartLine: 1, EndLine: 1, Excerpt: "Version one"}},
	}, startUnix).Result
	created := mustMember(t, handler, &wire.Create{
		Workspace: key, Brief: "Follow version changes", Initiator: "Lead", Isolated: true,
	}, startUnix).Result
	read := &wire.Read{Workspace: key, Token: text(created, "token")}
	first := mustMember(t, handler, read, startUnix).Result
	before := field(first, "kb_deltas")
	beforeClaims := field(before, "claims").Items
	if len(beforeClaims) != 1 || text(beforeClaims[0], "status") != "active" {
		t.Fatalf("initial claims = %s, want one active claim", before.Compact())
	}

	if err := os.WriteFile(filepath.Join(dir, "version.txt"), []byte("Version two is installed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustMember(t, handler, &wire.SearchKB{Workspace: key, Directory: &dir, Query: "version"}, startUnix+1)
	read.After = 1
	updated := mustMember(t, handler, read, startUnix+1).Result
	after := field(updated, "kb_deltas")
	claims := field(after, "claims").Items
	if len(claims) != 1 || text(claims[0], "id") != text(record, "id") || text(claims[0], "status") != "stale" {
		t.Fatalf("updated claims = %s, want the original claim marked stale", updated.Compact())
	}
	oldCursor, _ := field(before, "latest_seq").IntOf()
	newCursor, _ := field(after, "latest_seq").IntOf()
	if newCursor <= oldCursor {
		t.Fatalf("delta cursor = %d, want greater than %d", newCursor, oldCursor)
	}
	repeated := mustMember(t, handler, read, startUnix+2).Result
	if _, ok := repeated.Get("kb_deltas"); ok {
		t.Fatalf("stale claim delivered again: %s", repeated.Compact())
	}
}

// deltaClaimCount returns the number of claims in a response's kb_deltas, or -1 when it
// has none.
func deltaClaimCount(result wire.Value) int {
	deltas, found := result.Get("kb_deltas")
	if !found {
		return -1
	}
	claims, _ := deltas.Get("claims")
	return len(claims.Items)
}

func TestKBDeltaCursorIsDurableAndAdvancesOnDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, shared := newKBTestHandler(t)
	now := time.Unix(startUnix, 0)
	repoDir, repoKey := makeKBTestRepo(t, "repo-cursor", map[string]string{
		"main.go": "package main\nconst Port = 8080\nconst Mode = \"strict\"\n",
	})
	recordClaim := func(handler *Handler, submission, excerpt string, line int64) {
		t.Helper()
		if _, err := handler.Member(ctx, &wire.RecordFinding{
			Workspace: repoKey, Directory: repoDir, SubmissionID: submission, Scope: "server", Kind: "fact",
			Claim:    "Server setting " + submission,
			Evidence: []wire.FindingEvidence{{Path: "main.go", StartLine: line, EndLine: line, Excerpt: excerpt}},
		}, now); err != nil {
			t.Fatalf("RecordFinding %s: %v", submission, err)
		}
	}
	recordClaim(handler, "claim-1", "const Port = 8080", 2)
	created := mustMember(t, handler, &wire.Create{
		Workspace: repoKey, Brief: "Isolated", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Alice"}}, Isolated: true,
	}, startUnix)
	joined := mustMember(t, handler, &wire.Join{Workspace: repoKey, Code: text(created.Result, "invitations", "Alice")}, startUnix)
	alice := text(joined.Result, "token")
	read := func(handler *Handler, after int64) wire.Value {
		t.Helper()
		return mustMember(t, handler, &wire.Read{Workspace: repoKey, Token: alice, After: after}, startUnix).Result
	}

	if got := deltaClaimCount(read(handler, 0)); got != 1 {
		t.Fatalf("first read kb_deltas claims = %d, want 1", got)
	}
	// A restarted daemon has no in-memory state, so the cursor must come from the store.
	restarted := NewHandler(shared, os.Environ(), nil)
	if got := deltaClaimCount(read(restarted, 1)); got != -1 {
		t.Fatalf("read after a restart repeated delivered kb_deltas (%d claims)", got)
	}

	// A waiting read's page does not advance the cursor until its delivery is recorded.
	recordClaim(restarted, "claim-2", `const Mode = "strict"`, 3)
	request := &wire.Read{Workspace: repoKey, Token: alice, After: 1}
	for range 2 {
		page, err := restarted.ReadPage(ctx, request, now)
		if err != nil {
			t.Fatal(err)
		}
		if got := deltaClaimCount(page.Page); got != 1 {
			t.Fatalf("undelivered page kb_deltas claims = %d, want 1", got)
		}
	}
	page, err := restarted.ReadPage(ctx, request, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.RecordDelivery(ctx, request, page.Page, now); err != nil {
		t.Fatal(err)
	}
	if got := deltaClaimCount(read(restarted, 1)); got != -1 {
		t.Fatalf("read after a recorded delivery repeated kb_deltas (%d claims)", got)
	}
	// A read from cursor zero sends every delta again.
	if got := deltaClaimCount(read(restarted, 0)); got != 2 {
		t.Fatalf("reset read kb_deltas claims = %d, want 2", got)
	}
}

func TestAutoRecoverPublicationsOnCheckoutAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, shared := newKBTestHandler(t)
	now := time.Unix(startUnix, 0)

	initial := "# Recovery Repo\n\nKeep me.\n"
	repoDir, repoKey := makeKBTestRepo(t, "repo-recover", map[string]string{
		"README.md": initial,
		"app.go":    "package app\nconst Version = 2\n",
	})

	// Record a claim so repo & claim rows exist.
	recOut, err := handler.Member(ctx, &wire.RecordFinding{
		Workspace:       repoKey,
		Directory:       repoDir,
		SubmissionID:    "rec-1",
		Scope:           "version",
		Kind:            "fact",
		Claim:           "App version is 2",
		ProposeMarkdown: true,
		Evidence:        []wire.FindingEvidence{{Path: "app.go", StartLine: 2, EndLine: 2, Excerpt: "const Version = 2"}},
	}, now)
	if err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}
	claimIDVal, _ := recOut.Result.Get("id")
	claimID := claimIDVal.StringOf()

	// Simulate a crash mid-publication by inserting a pending publication_journal row
	// and creating a fresh Handler (simulating daemon restart).
	intended := initial + "\n## Verified claims\n\n- App version is 2 <!-- agentcy-claim: " + claimID + " -->\n"
	baseSum := sha256.Sum256([]byte(initial))
	intendedSum := sha256.Sum256([]byte(intended))
	kbStore, err := shared.Stores.OpenKnowledge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO publication_journal (claim_id, checkout_path, target_path, base_sha256, intended_sha256, intended_content, state, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
			claimID, repoDir, "README.md", hex.EncodeToString(baseSum[:]), hex.EncodeToString(intendedSum[:]), intended, startUnix, startUnix,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	restarted := NewHandler(shared, os.Environ(), nil)
	if _, err := restarted.Operator(ctx, &wire.OperatorKBList{
		CheckoutHeader: wire.CheckoutHeader{Directory: repoDir},
	}, now.Add(time.Second)); err != nil {
		t.Fatalf("OperatorKBList after restart: %v", err)
	}
	afterBytes, err := os.ReadFile(filepath.Join(repoDir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != intended {
		t.Fatalf("expected RecoverPublications to apply journaled Markdown:\ngot:\n%s\nwant:\n%s", string(afterBytes), intended)
	}
}
