package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/witseko/agentcy/internal/store"
)

// newTestEnv sets up a fresh knowledge.sqlite3 store and Service inside t.TempDir().
func newTestEnv(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	registry := store.NewRegistry(dataDir)
	t.Cleanup(func() {
		if err := registry.Close(); err != nil {
			t.Error(err)
		}
	})
	kbStore, err := registry.OpenKnowledge(context.Background())
	if err != nil {
		t.Fatalf("OpenKnowledge: %v", err)
	}
	return kbStore, NewService(registry, os.Environ())
}

// enrollTestRepo enrolls the checkout root under key and returns its Repo.
func enrollTestRepo(t *testing.T, svc *Service, key, root string) Repo {
	t.Helper()
	repo, err := svc.EnrollRepo(context.Background(), key, root, 1)
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	return repo
}

// groupTestRepo enrolls the checkout root under key and assigns it to group.
func groupTestRepo(t *testing.T, svc *Service, key, root, group string, now int64) (Repo, error) {
	t.Helper()
	enrollTestRepo(t, svc, key, root)
	return svc.SetRepoGroup(context.Background(), key, group, now)
}

// makeTestRepo creates a temp repository directory with initial relative files and
// returns its repoKey (64-hex) and directory path.
func makeTestRepo(t *testing.T, name string, files map[string]string) (string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		writeTestFile(t, filepath.Join(root, rel), content)
	}
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:]), root
}

// writeTestFile creates parent directories and writes content to path.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
