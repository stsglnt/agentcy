package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestApproveClaimPreservesHumanMarkdownByteForByte(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	humanBefore := "# Architecture\r\n\r\nHuman intro with trailing spaces   \r\n\r\n## Verified claims\r\n\r\n- Existing rule <!-- agentcy-claim: c_existing -->\r\n  - Evidence: `old.go:1-1`\r\n"
	humanAfter := "\r\n## Human Appendix\r\nKeep EVERY byte intact! \xC3\xA9\r\n"
	key, root := makeTestRepo(t, "docs-repo", map[string]string{
		"README.md":       "# Docs Repo\n",
		"docs/arch.md":    humanBefore + humanAfter,
		"internal/job.go": "package internal\nconst IdempotentOnly = true\n",
	})

	rec, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:            enrollTestRepo(t, svc, key, root),
		Scope:           "worker/retry",
		Kind:            "decision",
		ClaimText:       "Only idempotent jobs are retried\n## Fake Injected Heading",
		AuthorLabel:     "alice",
		RoomID:          "room_42",
		ProposeMarkdown: true,
		TargetPath:      "docs/arch.md",
		Evidence: []EvidenceInput{{
			Path:      "internal/job.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   "const IdempotentOnly = true",
			Commit:    "abcdef1234567890",
		}},
		Now: 300,
	})
	if err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}
	if rec.Claim.Tier != TierPendingPublish {
		t.Fatalf("tier = %q, want pending_publish", rec.Claim.Tier)
	}

	pub, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller:  enrollTestRepo(t, svc, key, root),
		ClaimID: rec.Claim.ID,
		Now:     301,
	})
	if err != nil {
		t.Fatalf("ApproveClaim: %v", err)
	}
	if !pub.Published || pub.TargetPath != "docs/arch.md" {
		t.Fatalf("unexpected publish result: %+v", pub)
	}

	raw, err := os.ReadFile(filepath.Join(root, "docs/arch.md"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.HasPrefix(content, humanBefore) {
		t.Fatalf("prefix before insertion was altered!\ngot prefix:\n%q\nwant:\n%q", content[:min(len(content), len(humanBefore))], humanBefore)
	}
	if !strings.HasSuffix(content, humanAfter) {
		t.Fatalf("suffix after insertion was altered!\ngot:\n%q\nwant suffix:\n%q", content, humanAfter)
	}
	wantMarker := fmt.Sprintf("<!-- agentcy-claim: %s -->", rec.Claim.ID)
	if !strings.Contains(content, wantMarker) {
		t.Fatalf("missing claim marker %q in:\n%s", wantMarker, content)
	}
	// Newline heading injection must be flattened into single bullet line.
	if strings.Contains(content, "\n## Fake Injected Heading") {
		t.Fatalf("newline heading injection was not sanitized:\n%s", content)
	}
	if !strings.Contains(content, "  - Evidence: `internal/job.go:2-2` (commit `abcdef123456`, room `room_42`)") {
		t.Fatalf("missing formatted evidence bullet:\n%s", content)
	}
}

func TestApproveClaimCreatesNewTopicAndLinksNearestIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	key, root := makeTestRepo(t, "new-topic-repo", map[string]string{
		"README.md":      "# Project Index\n\nWelcome.\n",
		"docs/README.md": "# Docs Index\n\nExisting overview.\n",
		"cache/ttl.go":   "package cache\nconst DefaultTTL = 30\n",
	})

	rec, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:        enrollTestRepo(t, svc, key, root),
		Scope:       "cache/ttl",
		Kind:        "fact",
		ClaimText:   "Default cache TTL is 30 seconds",
		AuthorLabel: "alice",
		Evidence:    []EvidenceInput{{Path: "cache/ttl.go", StartLine: 2, EndLine: 2, Excerpt: "const DefaultTTL = 30"}},
		Now:         400,
	})
	if err != nil {
		t.Fatal(err)
	}

	pub, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller:     enrollTestRepo(t, svc, key, root),
		ClaimID:    rec.Claim.ID,
		TargetPath: "docs/cache-ttl.md",
		Now:        401,
	})
	if err != nil {
		t.Fatalf("ApproveClaim: %v", err)
	}
	if pub.IndexPath != "docs/README.md" {
		t.Fatalf("IndexPath = %q, want docs/README.md", pub.IndexPath)
	}

	topicBytes, err := os.ReadFile(filepath.Join(root, "docs/cache-ttl.md"))
	if err != nil {
		t.Fatalf("read new topic: %v", err)
	}
	if !strings.Contains(string(topicBytes), ManagedSectionHeading) || !strings.Contains(string(topicBytes), rec.Claim.ID) {
		t.Fatalf("unexpected topic file:\n%s", string(topicBytes))
	}

	indexBytes, err := os.ReadFile(filepath.Join(root, "docs/README.md"))
	if err != nil {
		t.Fatalf("read docs/README.md: %v", err)
	}
	if !strings.HasPrefix(string(indexBytes), "# Docs Index\n\nExisting overview.\n") {
		t.Fatalf("docs/README.md human header altered:\n%s", string(indexBytes))
	}
	if !strings.Contains(string(indexBytes), "](cache-ttl.md)") {
		t.Fatalf("docs/README.md missing relative link to cache-ttl.md:\n%s", string(indexBytes))
	}
}

func TestApproveClaimSecurityRejectionsAndRejectClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	outsideDir := t.TempDir()
	key, root := makeTestRepo(t, "sec-pub-repo", map[string]string{
		"README.md":  "# Sec\n",
		"src/app.go": "package app\nconst Version = 1\n",
		"docs/ok.md": "# Ok\n",
	})
	if err := os.Symlink(outsideDir, filepath.Join(root, "docs", "escape")); err != nil {
		t.Fatal(err)
	}

	rec, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:        enrollTestRepo(t, svc, key, root),
		Scope:       "app/version",
		Kind:        "fact",
		ClaimText:   "App version is 1",
		AuthorLabel: "alice",
		Evidence:    []EvidenceInput{{Path: "src/app.go", StartLine: 2, EndLine: 2, Excerpt: "const Version = 1"}},
		Now:         500,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Non-enrolled path rejected.
	if _, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller: enrollTestRepo(t, svc, key, root), ClaimID: rec.Claim.ID, TargetPath: "src/notes.md", Now: 501,
	}); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("expected ErrNotEnrolled, got %v", err)
	}

	// Symlink escape rejected.
	if _, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller: enrollTestRepo(t, svc, key, root), ClaimID: rec.Claim.ID, TargetPath: "docs/escape/pwn.md", Now: 502,
	}); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape, got %v", err)
	}

	// Non-Markdown file inside docs rejected.
	if _, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller: enrollTestRepo(t, svc, key, root), ClaimID: rec.Claim.ID, TargetPath: "docs/script.sh", Now: 503,
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for .sh target, got %v", err)
	}

	// RejectClaim leaves files untouched and marks tier rejected.
	rejected, err := svc.RejectClaim(ctx, rec.Claim.ID, 504)
	if err != nil || rejected.Tier != TierRejected {
		t.Fatalf("RejectClaim = %+v, err = %v", rejected, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "docs/ok.md"))
	if err != nil || string(raw) != "# Ok\n" {
		t.Fatalf("docs/ok.md unexpectedly modified: %q", string(raw))
	}

	// Approving an unknown claim fails before any publication lock or write.
	if _, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller: enrollTestRepo(t, svc, key, root), ClaimID: "c_missing", Now: 505,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ApproveClaim of unknown claim err = %v, want ErrNotFound", err)
	}
}

func TestRecoverPublicationsInterruptedAndDivergedConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kbStore, svc := newTestEnv(t)

	key, root := makeTestRepo(t, "recover-repo", map[string]string{
		"README.md":        "# Root\n",
		"docs/README.md":   "# Docs\n",
		"docs/conflict.md": "# Conflict\n\nOriginal text.\n",
		"code.go":          "package code\nconst Safe = true\n",
	})

	repo := enrollTestRepo(t, svc, key, root)
	// Claim 1: simulate crash AFTER topic file written, BEFORE index file written.
	rec1, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:            repo,
		Scope:           "recovery/ok",
		Kind:            "fact",
		ClaimText:       "Crash recovery completes interrupted index updates",
		AuthorLabel:     "alice",
		ProposeMarkdown: true,
		Evidence:        []EvidenceInput{{Path: "code.go", StartLine: 2, EndLine: 2, Excerpt: "const Safe = true"}},
		Now:             600,
	})
	if err != nil {
		t.Fatal(err)
	}
	topicContent := "# recovery/ok\n\n## Verified claims\n\n- Crash recovery completes interrupted index updates <!-- agentcy-claim: " + rec1.Claim.ID + " -->\n"
	indexOrig := "# Docs\n"
	indexIntended := "# Docs\n\n## Knowledge notes\n\n- [recovery/ok](recovered.md)\n"

	// Topic file already on disk (matching intended), index file still at base.
	writeTestFile(t, filepath.Join(root, "docs/recovered.md"), topicContent)
	if err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO publication_journal (claim_id, checkout_path, target_path, base_sha256, intended_sha256, intended_content, state, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec1.Claim.ID, repo.RootPath, "docs/recovered.md", "", sha256Hex([]byte(topicContent)), topicContent, JournalPending, 601, 601,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO publication_journal (claim_id, checkout_path, target_path, base_sha256, intended_sha256, intended_content, state, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec1.Claim.ID, repo.RootPath, "docs/README.md", sha256Hex([]byte(indexOrig)), sha256Hex([]byte(indexIntended)), indexIntended, JournalPending, 601, 601,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Claim 2: simulate human editing docs/conflict.md before recovery runs.
	rec2, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:            repo,
		Scope:           "recovery/conflict",
		Kind:            "fact",
		ClaimText:       "Human edits are never overwritten on conflict",
		AuthorLabel:     "bob",
		ProposeMarkdown: true,
		Evidence:        []EvidenceInput{{Path: "code.go", StartLine: 2, EndLine: 2, Excerpt: "const Safe = true"}},
		Now:             602,
	})
	if err != nil {
		t.Fatal(err)
	}
	origConflict := "# Conflict\n\nOriginal text.\n"
	intendedConflict := origConflict + "\n## Verified claims\n\n- Human edits are never overwritten on conflict <!-- agentcy-claim: " + rec2.Claim.ID + " -->\n"
	if err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO publication_journal (claim_id, checkout_path, target_path, base_sha256, intended_sha256, intended_content, state, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rec2.Claim.ID, repo.RootPath, "docs/conflict.md", sha256Hex([]byte(origConflict)), sha256Hex([]byte(intendedConflict)), intendedConflict, JournalPending, 603, 603,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Human modifies docs/conflict.md concurrently before restart!
	humanEdit := "# Conflict\n\nHuman edited this line!\n"
	writeTestFile(t, filepath.Join(root, "docs/conflict.md"), humanEdit)

	report, err := svc.RecoverPublications(ctx, repo, 604)
	if err != nil {
		t.Fatalf("RecoverPublications: %v", err)
	}
	if len(report.Applied) != 1 || report.Applied[0] != rec1.Claim.ID {
		t.Fatalf("Applied = %v, want [%s]", report.Applied, rec1.Claim.ID)
	}
	if len(report.Conflicts) != 1 || report.Conflicts[0].ClaimID != rec2.Claim.ID {
		t.Fatalf("Conflicts = %+v, want conflict for %s", report.Conflicts, rec2.Claim.ID)
	}

	// Verify docs/README.md was completed and docs/conflict.md preserved humanEdit byte-for-byte.
	idxBytes, err := os.ReadFile(filepath.Join(root, "docs/README.md"))
	if err != nil || string(idxBytes) != indexIntended {
		t.Fatalf("docs/README.md = %q, want %q", string(idxBytes), indexIntended)
	}
	confBytes, err := os.ReadFile(filepath.Join(root, "docs/conflict.md"))
	if err != nil || string(confBytes) != humanEdit {
		t.Fatalf("docs/conflict.md was overwritten! got %q, want %q", string(confBytes), humanEdit)
	}
}

func TestConcurrentServiceOperationsRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	key, root := makeTestRepo(t, "race-repo", map[string]string{
		"README.md":      "# Race\n",
		"docs/shared.md": "# Shared Notes\n",
		"pkg/rules.go":   "package pkg\nconst RuleA = 1\nconst RuleB = 2\nconst RuleC = 3\nconst RuleD = 4\n",
	})
	repo, err := groupTestRepo(t, svc, key, root, "race-grp", 700)
	if err != nil {
		t.Fatal(err)
	}

	const n = 4
	claimIDs := make([]string, n)
	var wg sync.WaitGroup
	errs := make(chan error, n*3)

	// Record 4 findings concurrently.
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			lineNum := idx + 2
			excerpt := fmt.Sprintf("const Rule%c = %d", 'A'+idx, idx+1)
			rec, err := svc.RecordFinding(ctx, RecordFindingRequest{
				Repo:        repo,
				Scope:       fmt.Sprintf("rules/r%d", idx),
				Kind:        "fact",
				ClaimText:   fmt.Sprintf("Rule %c equals %d", 'A'+idx, idx+1),
				AuthorLabel: fmt.Sprintf("worker-%d", idx),
				TargetPath:  "docs/shared.md",
				Evidence:    []EvidenceInput{{Path: "pkg/rules.go", StartLine: lineNum, EndLine: lineNum, Excerpt: excerpt}},
				Now:         int64(701 + idx),
			})
			if err != nil {
				errs <- err
				return
			}
			claimIDs[idx] = rec.Claim.ID
		}(i)
	}
	wg.Wait()

	// Concurrently approve all 4 claims into the SAME Markdown file + run concurrent searches/deltas.
	for i := range n {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			if _, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
				Caller:     repo,
				ClaimID:    claimIDs[idx],
				TargetPath: "docs/shared.md",
				Now:        int64(710 + idx),
			}); err != nil {
				errs <- err
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			if _, err := svc.SearchKB(ctx, SearchKBRequest{RepoKey: key, Query: "Rule", Now: int64(720 + idx)}); err != nil {
				errs <- err
			}
			if _, err := svc.DeltasSince(ctx, key, 0); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent operation failed: %v", err)
	}

	// All 4 claim markers must be present in docs/shared.md without lost updates.
	raw, err := os.ReadFile(filepath.Join(root, "docs/shared.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range claimIDs {
		if !strings.Contains(string(raw), id) {
			t.Fatalf("lost concurrent publication for %s in:\n%s", id, string(raw))
		}
	}
}

func TestRecoverPublicationAfterAllJournalFilesWereApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kbStore, svc := newTestEnv(t)
	key, root := makeTestRepo(t, "recover-finalize", map[string]string{
		"README.md": "# Root\n", "docs/README.md": "# Notes\n", "version.txt": "Version one\n",
	})
	repo := enrollTestRepo(t, svc, key, root)
	record, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo: repo, Scope: "version", Kind: "fact", ClaimText: "Version one is installed",
		ProposeMarkdown: true, Now: 1,
		Evidence: []EvidenceInput{{Path: "version.txt", StartLine: 1, EndLine: 1, Excerpt: "Version one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	writes, err := planPublicationWrites(repo, record.Claim, "docs/version.md")
	if err != nil || len(writes) != 2 {
		t.Fatalf("publication plan has %d files, want topic and index: %v", len(writes), err)
	}
	if err := recordJournalRows(ctx, kbStore, repo, record.Claim.ID, writes, 2); err != nil {
		t.Fatal(err)
	}
	for _, write := range writes {
		writeTestFile(t, filepath.Join(root, write.targetRel), string(write.intendedContent))
	}
	// Version 1 marked each file applied before finalizing the claim and kept no checkout.
	if err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE publication_journal SET state = ?, checkout_path = '' WHERE claim_id = ?`, JournalApplied, record.Claim.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	report, err := svc.RecoverPublications(ctx, repo, 3)
	if err != nil || len(report.Applied) != 1 || report.Applied[0] != record.Claim.ID {
		t.Fatalf("recovery = %+v, %v, want claim finalized", report, err)
	}
	listed, err := svc.ListKB(ctx, ListKBRequest{RepoKey: key, Tier: TierPublished, Now: 4})
	if err != nil || len(listed.Claims) != 1 || listed.Claims[0].TargetPath != "docs/version.md" {
		t.Fatalf("published claims = %+v, %v, want recovered topic", listed.Claims, err)
	}
	retried, err := svc.RecoverPublications(ctx, repo, 5)
	if err != nil || len(retried.Applied) != 0 || len(retried.Conflicts) != 0 {
		t.Fatalf("repeated recovery = %+v, %v, want no further changes", retried, err)
	}
}

func TestLegacyPublicationRequiresCheckoutBeforeWriting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kbStore, svc := newTestEnv(t)
	key, root := makeTestRepo(t, "legacy-publication", map[string]string{
		"README.md": "# Root\n", "version.txt": "Version one\n",
	})
	repo := enrollTestRepo(t, svc, key, root)
	record, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo: repo, Scope: "version", Kind: "fact", ClaimText: "Version one is installed",
		ProposeMarkdown: true, Now: 1,
		Evidence: []EvidenceInput{{Path: "version.txt", StartLine: 1, EndLine: 1, Excerpt: "Version one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	target := "docs/version.md"
	writes, err := planPublicationWrites(repo, record.Claim, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := recordJournalRows(ctx, kbStore, repo, record.Claim.ID, writes, 2); err != nil {
		t.Fatal(err)
	}
	if err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE publication_journal SET checkout_path = '' WHERE claim_id = ?`, record.Claim.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	report, err := svc.RecoverPublications(ctx, repo, 3)
	if err != nil || len(report.Conflicts) != 1 || len(report.Applied) != 0 {
		t.Fatalf("legacy recovery = %+v, %v, want conflict awaiting the approving checkout", report, err)
	}
	if _, err := os.Stat(filepath.Join(root, target)); !os.IsNotExist(err) {
		t.Fatalf("legacy recovery target: stat error = %v, want file absent", err)
	}
	approved, err := svc.ApproveClaim(ctx, ApproveClaimRequest{
		Caller: repo, ClaimID: record.Claim.ID, TargetPath: target, Now: 4,
	})
	if err != nil || !approved.Published {
		t.Fatalf("explicit approval = %+v, %v, want published", approved, err)
	}
}
