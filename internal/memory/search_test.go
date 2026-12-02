package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCrossRepoFederationSearchAndMarkdownRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	keyBack, rootBack := makeTestRepo(t, "backend", map[string]string{
		"README.md":       "# Backend\n\n## Authentication\n\nTokens expire after 15 minutes.\n",
		"docs/billing.md": "# Billing\n\n## Webhook Signatures\n\nVerify HMAC-SHA256 headers.\n",
		"auth/token.go":   "package auth\nconst TokenTTLMinutes = 15\n",
	})
	keyFront, rootFront := makeTestRepo(t, "frontend", map[string]string{
		"README.md":      "# Frontend\n",
		"src/session.ts": "export const refreshLeadSeconds = 60;\n",
	})
	keyOther, rootOther := makeTestRepo(t, "isolated-other", map[string]string{
		"README.md": "# Other\n\nTokens expire after 999 minutes.\n",
		"other.go":  "package other\nconst TokenTTLMinutes = 999\n",
	})

	// Put backend and frontend in the same group; keep isolated-other separate.
	if _, err := groupTestRepo(t, svc, keyBack, rootBack, "acme", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := groupTestRepo(t, svc, keyFront, rootFront, "acme", 101); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnrollRepo(ctx, keyOther, rootOther, 102); err != nil {
		t.Fatal(err)
	}

	// Record contract in backend and fact in isolated-other.
	if _, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:        enrollTestRepo(t, svc, keyBack, rootBack),
		Scope:       "auth/tokens",
		Kind:        "contract",
		ClaimText:   "Access tokens expire after 15 minutes",
		AuthorLabel: "backend-worker",
		Evidence:    []EvidenceInput{{Path: "auth/token.go", StartLine: 2, EndLine: 2, Excerpt: "const TokenTTLMinutes = 15"}},
		Now:         103,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:        enrollTestRepo(t, svc, keyOther, rootOther),
		Scope:       "auth/tokens",
		Kind:        "fact",
		ClaimText:   "Unrelated repo tokens expire after 999 minutes",
		AuthorLabel: "other-worker",
		Evidence:    []EvidenceInput{{Path: "other.go", StartLine: 2, EndLine: 2, Excerpt: "const TokenTTLMinutes = 999"}},
		Now:         104,
	}); err != nil {
		t.Fatal(err)
	}

	// Search from frontend finds backend's contract AND backend's Markdown section, NOT isolated-other.
	res, err := svc.SearchKB(ctx, SearchKBRequest{
		RepoKey: keyFront,
		Query:   `"tokens" expire!`,
		Now:     105,
	})
	if err != nil {
		t.Fatalf("SearchKB: %v", err)
	}
	if len(res.Claims) != 1 || res.Claims[0].RepoKey != keyBack {
		t.Fatalf("expected only backend claim, got %+v", res.Claims)
	}
	if len(res.MarkdownHits) == 0 || res.MarkdownHits[0].RepoKey != keyBack {
		t.Fatalf("expected backend Markdown hit, got %+v", res.MarkdownHits)
	}

	// FTS5 operator injection and malformed syntax are quoted safely without SQL errors.
	injected, err := svc.SearchKB(ctx, SearchKBRequest{
		RepoKey: keyFront,
		Query:   `tokens OR (nonexistent NEAR/2 "unclosed`,
		Now:     105,
	})
	if err != nil {
		t.Fatalf("FTS5 injection query errored: %v", err)
	}
	if len(injected.Claims) != 0 {
		t.Fatalf("expected OR treated as literal word (0 matches), got %+v", injected.Claims)
	}

	// On-demand Markdown refresh picks up edits and removes deleted files.
	writeTestFile(t, filepath.Join(rootBack, "docs/billing.md"), "# Billing\n\n## Idempotency Keys\n\nEvery charge uses UUIDv4.\n")
	res2, err := svc.SearchKB(ctx, SearchKBRequest{RepoKey: keyFront, Query: "UUIDv4", Now: 106})
	if err != nil || len(res2.MarkdownHits) != 1 || res2.MarkdownHits[0].Heading != "Idempotency Keys" {
		t.Fatalf("expected refreshed Markdown hit, got %+v err=%v", res2.MarkdownHits, err)
	}
	if err := os.Remove(filepath.Join(rootBack, "docs/billing.md")); err != nil {
		t.Fatal(err)
	}
	res3, err := svc.SearchKB(ctx, SearchKBRequest{RepoKey: keyFront, Query: "UUIDv4", Now: 107})
	if err != nil || len(res3.MarkdownHits) != 0 {
		t.Fatalf("expected deleted Markdown file pruned from FTS, got %+v err=%v", res3.MarkdownHits, err)
	}

	// Check deterministic wire JSON key ordering (no Go maps).
	wireVal := res.ToWire()
	wantKeys := []string{"claims", "markdown_hits", "open_gaps", "latest_seq"}
	gotKeys := wireVal.Keys()
	if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("SearchKBResult wire keys = %v, want %v", gotKeys, wantKeys)
	}
	if !strings.Contains(wireVal.Compact(), `"repo_name":"backend"`) {
		t.Fatalf("unexpected wire compact JSON: %s", wireVal.Compact())
	}
}

func TestRequestKBGapResolutionAndDeltasSince(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	keyBack, rootBack := makeTestRepo(t, "payments-api", map[string]string{
		"README.md":  "# Payments API\n",
		"webhook.go": "package webhook\nconst SignatureHeader = \"X-Pay-Sig\"\n",
	})
	keyFront, rootFront := makeTestRepo(t, "checkout-ui", map[string]string{
		"README.md": "# Checkout UI\n",
	})
	if _, err := groupTestRepo(t, svc, keyBack, rootBack, "pay-group", 200); err != nil {
		t.Fatal(err)
	}
	if _, err := groupTestRepo(t, svc, keyFront, rootFront, "pay-group", 201); err != nil {
		t.Fatal(err)
	}

	// Frontend opens a cross-repo knowledge gap targeting payments-api by repo name.
	gapRes, err := svc.RequestKB(ctx, RequestKBRequest{
		TargetRepo:     "payments-api",
		Scope:          "webhooks/signature",
		Question:       "Which HTTP header carries the webhook signature?",
		RequesterRoom:  "room_ui",
		RequesterLabel: "ui-worker",
		SubmissionKey:  "gap-sub-1",
		Now:            202,
	})
	if err != nil {
		t.Fatalf("RequestKB: %v", err)
	}
	if gapRes.Idempotent || !strings.HasPrefix(gapRes.Gap.ID, "g_") || gapRes.Gap.TargetRepoKey != keyBack {
		t.Fatalf("unexpected RequestKB result: %+v", gapRes)
	}
	if gapRes.Gap.GroupName != "pay-group" || gapRes.Gap.TargetRepoName != "payments-api" {
		t.Fatalf("gap target = %q in group %q, want payments-api in pay-group", gapRes.Gap.TargetRepoName, gapRes.Gap.GroupName)
	}

	// Idempotent retry returns the same gap; conflicting question fails.
	dupGap, err := svc.RequestKB(ctx, RequestKBRequest{
		TargetRepo:     "payments-api",
		Scope:          "webhooks/signature",
		Question:       "Which HTTP header carries the webhook signature?",
		RequesterLabel: "ui-worker",
		SubmissionKey:  "gap-sub-1",
		Now:            203,
	})
	if err != nil || !dupGap.Idempotent || dupGap.Gap.ID != gapRes.Gap.ID {
		t.Fatalf("expected idempotent gap, got %+v err=%v", dupGap, err)
	}
	_, err = svc.RequestKB(ctx, RequestKBRequest{
		TargetRepo:     "payments-api",
		Scope:          "webhooks/signature",
		Question:       "Completely different question?",
		RequesterLabel: "ui-worker",
		SubmissionKey:  "gap-sub-1",
		Now:            204,
	})
	if !errors.Is(err, ErrSubmissionConflict) {
		t.Fatalf("expected ErrSubmissionConflict, got %v", err)
	}

	// DeltasSince reports the open gap before resolution.
	delta1, err := svc.DeltasSince(ctx, keyFront, 0)
	if err != nil || len(delta1.OpenGaps) != 1 || delta1.OpenGaps[0].ID != gapRes.Gap.ID {
		t.Fatalf("expected 1 open gap in delta, got %+v err=%v", delta1, err)
	}

	// Backend records a verified contract resolving the gap.
	ans, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:          enrollTestRepo(t, svc, keyBack, rootBack),
		Scope:         "webhooks/signature",
		Kind:          "contract",
		ClaimText:     "Webhook signature is sent in header X-Pay-Sig",
		AuthorLabel:   "api-worker",
		ResolvesGapID: gapRes.Gap.ID,
		Evidence: []EvidenceInput{{
			Path:      "webhook.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   `const SignatureHeader = "X-Pay-Sig"`,
		}},
		Now: 205,
	})
	if err != nil {
		t.Fatalf("resolving RecordFinding: %v", err)
	}

	// DeltasSince from checkout-ui sees the new cross-repo claim and 0 open gaps!
	delta2, err := svc.DeltasSince(ctx, keyFront, 0)
	if err != nil {
		t.Fatalf("DeltasSince: %v", err)
	}
	if len(delta2.Claims) != 1 || delta2.Claims[0].ID != ans.Claim.ID || len(delta2.OpenGaps) != 0 {
		t.Fatalf("unexpected delta after resolution: %+v", delta2)
	}
	// Polling after LatestSeq returns empty delta.
	delta3, err := svc.DeltasSince(ctx, keyFront, delta2.LatestSeq)
	if err != nil || !delta3.IsEmpty() {
		t.Fatalf("expected empty delta after cursor %d, got %+v err=%v", delta2.LatestSeq, delta3, err)
	}
}
