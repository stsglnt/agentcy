package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestEnrollRepoDefaultsAndConfig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	// Repo without .agentcy.json uses defaults.
	keyA, rootA := makeTestRepo(t, "alpha", map[string]string{
		"README.md": "# Alpha\n",
	})
	repoA, err := svc.EnrollRepo(ctx, keyA, rootA, 1000)
	if err != nil {
		t.Fatalf("EnrollRepo default: %v", err)
	}
	if repoA.Name != "alpha" || repoA.EntryDoc != "README.md" || repoA.GroupName != "" {
		t.Fatalf("unexpected default repo: %+v", repoA)
	}
	if !reflect.DeepEqual(repoA.EnrolledPaths, []string{"README.md", "docs"}) {
		t.Fatalf("EnrolledPaths = %v, want [README.md docs]", repoA.EnrolledPaths)
	}

	// Repo with .agentcy.json loads custom entry, knowledge_paths, and group.
	keyB, rootB := makeTestRepo(t, "beta", map[string]string{
		".agentcy.json": `{"entry":"docs/index.md","knowledge_paths":["docs","ADR.md"],"group":"commerce"}`,
		"docs/index.md": "# Beta\n",
	})
	repoB, err := svc.EnrollRepo(ctx, keyB, rootB, 1001)
	if err != nil {
		t.Fatalf("EnrollRepo config: %v", err)
	}
	if repoB.EntryDoc != "docs/index.md" || repoB.GroupName != "commerce" {
		t.Fatalf("unexpected configured repo: %+v", repoB)
	}
	if !reflect.DeepEqual(repoB.EnrolledPaths, []string{"docs", "ADR.md"}) {
		t.Fatalf("EnrolledPaths = %v, want [docs ADR.md]", repoB.EnrolledPaths)
	}
}

func TestSetRepoGroupPreservesAndClearsGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	key, root := makeTestRepo(t, "svc", map[string]string{
		"README.md": "# Service\n",
		"main.go":   "package main\nfunc main() {}\n",
	})
	repo, err := svc.EnrollRepo(ctx, key, root, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RecordFinding(ctx, RecordFindingRequest{
		Repo:        repo,
		Scope:       "startup",
		Kind:        "fact",
		ClaimText:   "main starts cleanly",
		AuthorLabel: "alice",
		Evidence:    []EvidenceInput{{Path: "main.go", StartLine: 2, EndLine: 2, Excerpt: "func main() {}"}},
		Now:         101,
	}); err != nil {
		t.Fatal(err)
	}

	grouped, err := svc.SetRepoGroup(ctx, key, "platform", 102)
	if err != nil {
		t.Fatalf("SetRepoGroup: %v", err)
	}
	if grouped.GroupName != "platform" {
		t.Fatalf("GroupName = %q, want platform", grouped.GroupName)
	}

	// Claims recorded before the group change report the repo's current group.
	listed, err := svc.ListKB(ctx, ListKBRequest{RepoKey: key, Now: 102})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Claims) != 1 || listed.Claims[0].GroupName != "platform" {
		t.Fatalf("claim group after SetRepoGroup = %+v, want platform", listed.Claims)
	}

	// An unregistered repository cannot be grouped.
	if _, err := svc.SetRepoGroup(ctx, "unregistered", "platform", 102); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetRepoGroup on unregistered repo err = %v, want ErrNotFound", err)
	}

	// Subsequent EnrollRepo keeps operator-assigned group.
	reEnrolled, err := svc.EnrollRepo(ctx, key, root, 103)
	if err != nil {
		t.Fatal(err)
	}
	if reEnrolled.GroupName != "platform" {
		t.Fatalf("EnrollRepo clobbered group: got %q", reEnrolled.GroupName)
	}

	// Clearing group with empty string works.
	cleared, err := svc.SetRepoGroup(ctx, key, "", 104)
	if err != nil {
		t.Fatalf("clear group: %v", err)
	}
	if cleared.GroupName != "" {
		t.Fatalf("GroupName = %q, want empty", cleared.GroupName)
	}
}

func TestPathContainmentBlocksAllEscapeVectors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, svc := newTestEnv(t)

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	writeTestFile(t, outsideFile, "top-secret\n")

	key, root := makeTestRepo(t, "guarded", map[string]string{
		"README.md":    "# Guarded\n",
		"docs/note.md": "# Note\n",
	})
	rootReal, err := canonicalRoot(root)
	if err != nil {
		t.Fatal(err)
	}

	// Create symlink attacks inside the repo.
	if err := os.Symlink(outsideFile, filepath.Join(root, "docs", "file-escape.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(root, "docs", "dir-escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "new-outside.md"), filepath.Join(root, "docs", "dangling-escape.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "docs", "loop-b"), filepath.Join(root, "docs", "loop-a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "docs", "loop-a"), filepath.Join(root, "docs", "loop-b")); err != nil {
		t.Fatal(err)
	}

	escapeCases := []struct {
		name      string
		relPath   string
		mustExist bool
	}{
		{"dotdot", "../secret.txt", false},
		{"nested_dotdot", "docs/../../secret.txt", false},
		{"absolute", outsideFile, false},
		{"file_symlink", "docs/file-escape.md", true},
		{"dir_symlink_existing", "docs/dir-escape/secret.txt", true},
		{"dir_symlink_new", "docs/dir-escape/new.md", false},
		{"dangling_symlink", "docs/dangling-escape.md", false},
		{"symlink_loop", "docs/loop-a", false},
	}
	for _, tc := range escapeCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ResolveContainedPath(rootReal, tc.relPath, tc.mustExist); !errors.Is(err, ErrPathEscape) {
				t.Fatalf("ResolveContainedPath(%q) err = %v, want ErrPathEscape", tc.relPath, err)
			}
		})
	}

	// Escaping path inside .agentcy.json must be rejected.
	writeTestFile(t, filepath.Join(root, ".agentcy.json"), `{"entry":"README.md","knowledge_paths":["docs/dir-escape"]}`)
	if _, err := svc.EnrollRepo(ctx, key, root, 100); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("EnrollRepo with escaping knowledge_paths err = %v, want ErrPathEscape", err)
	}

	// Symlinked .agentcy.json pointing outside root must be rejected.
	_ = os.Remove(filepath.Join(root, ".agentcy.json"))
	outsideCfg := filepath.Join(outsideDir, "agentcy.json")
	writeTestFile(t, outsideCfg, `{"entry":"README.md"}`)
	if err := os.Symlink(outsideCfg, filepath.Join(root, ".agentcy.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnrollRepo(ctx, key, root, 101); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("EnrollRepo with symlinked .agentcy.json err = %v, want ErrPathEscape", err)
	}
}
