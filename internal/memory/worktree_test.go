package memory

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
)

func TestKnowledgeWorktreesShareClaimsAndKeepCheckoutStateSeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kbStore, svc := newTestEnv(t)
	_, root := makeTestRepo(t, "project", map[string]string{
		"README.md":  "# Primary guide\n",
		"source.txt": "Original branch\n",
	})
	initTestGitRepo(t, root)
	env := os.Environ()
	linked := filepath.Join(t.TempDir(), "linked")
	git := paths.GitCommand(ctx, paths.FindGit(env), root, env, "worktree", "add", "--detach", linked, "HEAD")
	if output, err := git.CombinedOutput(); err != nil {
		t.Fatalf("add linked worktree: %v\n%s", err, output)
	}
	key, err := paths.WorkspaceKey(root, env)
	if err != nil {
		t.Fatal(err)
	}
	linkedKey, err := paths.WorkspaceKey(linked, env)
	if err != nil || linkedKey != key {
		t.Fatalf("worktree workspace key = %q, %v, want %q", linkedKey, err, key)
	}
	original := enrollTestRepo(t, svc, key, root)
	record, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo: original, Scope: "source", Kind: "fact", ClaimText: "Original branch marker",
		ProposeMarkdown: true, Now: 1,
		Evidence: []EvidenceInput{{Path: "source.txt", StartLine: 1, EndLine: 1, Excerpt: "Original branch"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(linked, "source.txt"), "Alternate branch content\n")
	writeTestFile(t, filepath.Join(linked, "README.md"), "# Sidecar guide\n")
	// The contents have the same size and timestamp across checkouts.
	stamp := time.Unix(1_700_000_000, 0)
	for _, checkout := range []string{root, linked} {
		if err := os.Chtimes(filepath.Join(checkout, "README.md"), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	alternate := enrollTestRepo(t, svc, key, linked)
	for _, test := range []struct {
		checkout Repo
		heading  string
	}{
		{original, "Primary guide"},
		{alternate, "Sidecar guide"},
		{Repo{}, "Primary guide"},
	} {
		result, err := svc.SearchKB(ctx, SearchKBRequest{RepoKey: key, Checkout: test.checkout, Query: "guide", Now: 2})
		if err != nil || len(result.MarkdownHits) != 1 || result.MarkdownHits[0].Heading != test.heading {
			t.Fatalf("Markdown for checkout %q = %+v, %v, want %q", test.checkout.RootPath, result.MarkdownHits, err, test.heading)
		}
	}
	shared, err := svc.SearchKB(ctx, SearchKBRequest{RepoKey: key, Checkout: alternate, Query: "marker", Now: 3})
	if err != nil || statusByID(shared.Claims, record.Claim.ID) != StatusActive {
		t.Fatalf("shared claim = %+v, %v, want active evidence from original checkout", shared.Claims, err)
	}

	writes, err := planPublicationWrites(alternate, record.Claim, "docs/source.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := recordJournalRows(ctx, kbStore, alternate, record.Claim.ID, writes, 4); err != nil {
		t.Fatal(err)
	}
	report, err := svc.RecoverPublications(ctx, original, 5)
	if err != nil || len(report.Applied) != 0 || len(report.Conflicts) != 0 {
		t.Fatalf("recovery in other checkout = %+v, %v, want no changes", report, err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs/source.md")); !os.IsNotExist(err) {
		t.Fatalf("publication in original checkout: stat error = %v, want file absent", err)
	}
	report, err = svc.RecoverPublications(ctx, alternate, 6)
	if err != nil || len(report.Applied) != 1 || report.Applied[0] != record.Claim.ID {
		t.Fatalf("recovery in approved checkout = %+v, %v, want claim published", report, err)
	}
	if _, err := os.Stat(filepath.Join(linked, "docs/source.md")); err != nil {
		t.Fatalf("publication in approved checkout: %v", err)
	}
}
