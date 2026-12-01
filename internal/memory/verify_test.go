package memory

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
)

func TestVerifyEvidenceSubMillisecondAndMismatch(t *testing.T) {
	t.Parallel()
	_, root := makeTestRepo(t, "verify-repo", map[string]string{
		"worker/retry.go": "package worker\r\n\r\nfunc ShouldRetry(idempotent bool) bool {\r\n\treturn idempotent\r\n}\r\n",
	})
	rootReal, err := canonicalRoot(root)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	ev, err := VerifyEvidence(rootReal, EvidenceInput{
		Path:      "worker/retry.go",
		StartLine: 3,
		EndLine:   5,
		Excerpt:   "func ShouldRetry(idempotent bool) bool {\n\treturn idempotent\n}\n",
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("VerifyEvidence: %v", err)
	}
	if ev.RelPath != "worker/retry.go" || ev.ExcerptSHA256 == "" || ev.FileSize == 0 {
		t.Fatalf("incomplete evidence: %+v", ev)
	}
	t.Logf("VerifyEvidence latency: %v", elapsed)

	// Mismatched excerpt returns EvidenceMismatchError with actual vs cited text.
	_, err = VerifyEvidence(rootReal, EvidenceInput{
		Path:      "worker/retry.go",
		StartLine: 4,
		EndLine:   4,
		Excerpt:   "\treturn true",
	})
	var mismatch *EvidenceMismatchError
	if !errors.As(err, &mismatch) || !errors.Is(err, ErrExcerptMismatch) || !IsUserError(err) {
		t.Fatalf("expected EvidenceMismatchError, got %v", err)
	}
	if !strings.Contains(mismatch.Actual, "return idempotent") || !strings.Contains(mismatch.Cited, "return true") {
		t.Fatalf("mismatch missing details: %+v", mismatch)
	}
}

func TestRecordFindingIdempotencySupersedesContradictsAndGitHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kbStore, _ := newTestEnv(t)

	key, root := makeTestRepo(t, "git-repo", map[string]string{
		"retry.go": "package retry\nconst MaxAttempts = 3\nconst BackoffMS = 500\n",
	})
	initTestGitRepo(t, root)

	// First finding resolves git HEAD automatically.
	first, err := RecordFinding(ctx, kbStore, RecordFindingRequest{
		RepoKey:       key,
		RootPath:      root,
		Scope:         "retry/policy",
		Kind:          KindFact,
		ClaimText:     "Max retry attempts is 3",
		AuthorLabel:   "alice",
		RoomID:        "room_1",
		SubmissionKey: "sub-1",
		Evidence: []EvidenceInput{{
			Path:      "retry.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   "const MaxAttempts = 3",
		}},
		Now: 1000,
	})
	if err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}
	if first.Idempotent || !strings.HasPrefix(first.Claim.ID, "c_") || first.Claim.Tier != TierLiveVerified {
		t.Fatalf("unexpected first result: %+v", first)
	}
	if len(first.Claim.Evidence) != 1 || len(first.Claim.Evidence[0].CommitSHA) != 40 {
		t.Fatalf("expected 40-char git HEAD commit, got %+v", first.Claim.Evidence)
	}

	// Exact retry returns idempotent hit.
	dup, err := RecordFinding(ctx, kbStore, RecordFindingRequest{
		RepoKey:       key,
		RootPath:      root,
		Scope:         "retry/policy",
		Kind:          KindFact,
		ClaimText:     "Max retry attempts is 3",
		AuthorLabel:   "alice",
		SubmissionKey: "sub-1",
		Evidence: []EvidenceInput{{
			Path:      "retry.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   "const MaxAttempts = 3",
		}},
		Now: 1001,
	})
	if err != nil || !dup.Idempotent || dup.Claim.ID != first.Claim.ID {
		t.Fatalf("expected idempotent retry for %s, got %+v err=%v", first.Claim.ID, dup, err)
	}

	// Reusing submission_key with different text fails with ErrSubmissionConflict.
	_, err = RecordFinding(ctx, kbStore, RecordFindingRequest{
		RepoKey:       key,
		RootPath:      root,
		Scope:         "retry/policy",
		Kind:          KindFact,
		ClaimText:     "Different claim text",
		AuthorLabel:   "alice",
		SubmissionKey: "sub-1",
		Evidence: []EvidenceInput{{
			Path:      "retry.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   "const MaxAttempts = 3",
		}},
		Now: 1002,
	})
	if !errors.Is(err, ErrSubmissionConflict) {
		t.Fatalf("expected ErrSubmissionConflict, got %v", err)
	}

	// Contradicting claim marks target contested.
	contra, err := RecordFinding(ctx, kbStore, RecordFindingRequest{
		RepoKey:       key,
		RootPath:      root,
		Scope:         "retry/policy",
		Kind:          KindFact,
		ClaimText:     "Backoff is 500ms not instant",
		AuthorLabel:   "bob",
		ContradictsID: first.Claim.ID,
		Evidence: []EvidenceInput{{
			Path:      "retry.go",
			StartLine: 3,
			EndLine:   3,
			Excerpt:   "const BackoffMS = 500",
		}},
		Now: 1003,
	})
	if err != nil {
		t.Fatalf("contradicting RecordFinding: %v", err)
	}
	listed, err := ListKB(ctx, kbStore, ListKBRequest{RepoKey: key, IncludeStale: true, Now: 1004})
	if err != nil {
		t.Fatal(err)
	}
	if statusByID(listed.Claims, first.Claim.ID) != StatusContested {
		t.Fatalf("expected %s to be contested, got %q", first.Claim.ID, statusByID(listed.Claims, first.Claim.ID))
	}

	// Superseding claim marks old claim stale.
	if _, err := RecordFinding(ctx, kbStore, RecordFindingRequest{
		RepoKey:      key,
		RootPath:     root,
		Scope:        "retry/policy",
		Kind:         KindFact,
		ClaimText:    "Backoff constant is explicitly 500ms",
		AuthorLabel:  "carol",
		SupersedesID: contra.Claim.ID,
		Evidence: []EvidenceInput{{
			Path:      "retry.go",
			StartLine: 3,
			EndLine:   3,
			Excerpt:   "const BackoffMS = 500",
		}},
		Now: 1005,
	}); err != nil {
		t.Fatalf("superseding RecordFinding: %v", err)
	}
	listed, err = ListKB(ctx, kbStore, ListKBRequest{RepoKey: key, IncludeStale: true, Now: 1006})
	if err != nil {
		t.Fatal(err)
	}
	if statusByID(listed.Claims, contra.Claim.ID) != StatusStale {
		t.Fatalf("expected %s to be stale, got %q", contra.Claim.ID, statusByID(listed.Claims, contra.Claim.ID))
	}
}

func TestLazyStalenessDetectionOnFileModification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kbStore, _ := newTestEnv(t)

	key, root := makeTestRepo(t, "stale-repo", map[string]string{
		"limits.go": "package limits\nconst RateLimit = 100\n",
	})
	rec, err := RecordFinding(ctx, kbStore, RecordFindingRequest{
		RepoKey:     key,
		RootPath:    root,
		Scope:       "api/limits",
		Kind:        KindFact,
		ClaimText:   "API rate limit is 100 requests per minute",
		AuthorLabel: "alice",
		Evidence: []EvidenceInput{{
			Path:      "limits.go",
			StartLine: 2,
			EndLine:   2,
			Excerpt:   "const RateLimit = 100",
		}},
		Now: 2000,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Touching file mtime without changing cited line keeps claim active.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(root, "limits.go"), future, future); err != nil {
		t.Fatal(err)
	}
	res1, err := SearchKB(ctx, kbStore, SearchKBRequest{
		RepoKey: key,
		Query:   "rate limit",
		Now:     2001,
	})
	if err != nil || len(res1.Claims) != 1 || res1.Claims[0].Status != StatusActive {
		t.Fatalf("expected active claim after mtime-only change, got %+v err=%v", res1.Claims, err)
	}

	// Modifying the cited line auto-marks the claim stale on next SearchKB.
	writeTestFile(t, filepath.Join(root, "limits.go"), "package limits\nconst RateLimit = 250\n")
	res2, err := SearchKB(ctx, kbStore, SearchKBRequest{
		RepoKey: key,
		Query:   "rate limit",
		Now:     2002,
	})
	if err != nil || len(res2.Claims) != 1 || res2.Claims[0].Status != StatusStale {
		t.Fatalf("expected stale claim after edit, got %+v err=%v", res2.Claims, err)
	}

	// Verify SQLite persisted status = 'stale'.
	listed, err := ListKB(ctx, kbStore, ListKBRequest{RepoKey: key, IncludeStale: false, Now: 2003})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Claims) != 0 {
		t.Fatalf("expected stale claim %s filtered when IncludeStale=false, got %+v", rec.Claim.ID, listed.Claims)
	}
}

// initTestGitRepo initializes a minimal git repo with one commit when git is installed.
func initTestGitRepo(t *testing.T, root string) {
	t.Helper()
	pathVal, pathSet := lookupEnvVar(os.Environ(), "PATH")
	gitBin := paths.FindOnPath("git", pathVal, pathSet)
	if gitBin == "" {
		t.Skip("git not found on PATH")
	}
	env := append(filterEnvVars(os.Environ(), gitIgnoredVars),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"commit", "-q", "-m", "initial"},
	} {
		cmd := exec.Command(gitBin, append([]string{"-C", root}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
}

func statusByID(claims []Claim, id string) string {
	for _, c := range claims {
		if c.ID == id {
			return c.Status
		}
	}
	return ""
}
