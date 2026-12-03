package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestOpenKnowledgeCreatesSchemaAndPrivateFile(t *testing.T) {
	t.Parallel()
	dataDir := newDataDir(t)
	registry := newRegistry(t, dataDir)
	ctx := context.Background()

	kb, err := registry.OpenKnowledge(ctx)
	if err != nil {
		t.Fatalf("OpenKnowledge: %v", err)
	}
	wantPath := filepath.Join(dataDir, KnowledgeFilename)
	if kb.Path() != wantPath {
		t.Fatalf("Path = %q, want %q", kb.Path(), wantPath)
	}
	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %o, want 600", mode)
	}

	raw := openRaw(t, wantPath)
	if version := userVersion(t, raw); version != KnowledgeSchemaVersion {
		t.Fatalf("user_version = %d, want %d", version, KnowledgeSchemaVersion)
	}

	// Reopening returns the cached store pointer.
	again, err := registry.OpenKnowledge(ctx)
	if err != nil {
		t.Fatalf("second OpenKnowledge: %v", err)
	}
	if again != kb {
		t.Fatal("expected cached *Store instance")
	}

	// WorkspaceKeys must ignore knowledge.sqlite3.
	keys, err := registry.WorkspaceKeys()
	if err != nil {
		t.Fatalf("WorkspaceKeys: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("WorkspaceKeys = %v, want empty", keys)
	}
}

func TestOpenKnowledgeUnsupportedVersion(t *testing.T) {
	t.Parallel()
	dataDir := newDataDir(t)
	path := filepath.Join(dataDir, KnowledgeFilename)
	raw := openRaw(t, path)
	if _, err := raw.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatalf("set user_version: %v", err)
	}

	registry := newRegistry(t, dataDir)
	_, err := registry.OpenKnowledge(context.Background())
	if !errors.Is(err, ErrUnsupportedKnowledgeVersion) {
		t.Fatalf("OpenKnowledge error = %v, want ErrUnsupportedKnowledgeVersion", err)
	}
}

func TestOpenKnowledgeConcurrentAndFTS(t *testing.T) {
	t.Parallel()
	dataDir := newDataDir(t)
	registry := newRegistry(t, dataDir)
	ctx := context.Background()

	const workers = 8
	stores := make([]*Store, workers)
	errs := make([]error, workers)
	var group sync.WaitGroup
	for i := range workers {
		group.Add(1)
		go func(idx int) {
			defer group.Done()
			stores[idx], errs[idx] = registry.OpenKnowledge(ctx)
		}(i)
	}
	group.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		if stores[i] != stores[0] {
			t.Fatalf("worker %d got distinct *Store", i)
		}
	}

	kb := stores[0]
	err := kb.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO repo (repo_key, root_path, name, group_name, entry_doc, enrolled_paths_json, updated)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			testKey, "/tmp/repo", "demo", "grp", "README.md", `["README.md","docs"]`, 100,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO claim (id, repo_key, scope, kind, tier, status, claim_text, author_label, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"c_0123456789abcdef", testKey, "auth/retry", "fact", "live_verified", "active",
			"Only idempotent jobs are retried on timeout", "alice", 100, 100,
		); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("insert claim: %v", err)
	}

	var matchedID string
	err = kb.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT claim.id FROM claim_fts JOIN claim ON claim.seq = claim_fts.rowid WHERE claim_fts MATCH ?`,
			`"idempotent"*`,
		).Scan(&matchedID)
	})
	if err != nil {
		t.Fatalf("query claim_fts: %v", err)
	}
	if matchedID != "c_0123456789abcdef" {
		t.Fatalf("matchedID = %q, want c_0123456789abcdef", matchedID)
	}

	// A claim reference must name an existing claim; NULL means no reference.
	err = kb.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO claim (id, repo_key, scope, kind, tier, status, claim_text, author_label, supersedes_id, created, updated)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"c_fedcba9876543210", testKey, "auth/retry", "fact", "live_verified", "active",
			"Superseding claim", "bob", "c_missing", 101, 101,
		)
		return err
	})
	if err == nil {
		t.Fatal("expected a foreign key error for a supersedes_id that names no claim")
	}
}

func TestOpenKnowledgeMigratesV1CheckoutAndChangeCursor(t *testing.T) {
	t.Parallel()
	directory := newDataDir(t)
	raw := openRaw(t, filepath.Join(directory, KnowledgeFilename))
	if _, err := raw.Exec(knowledgeSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		INSERT INTO repo (repo_key, root_path, name, entry_doc, enrolled_paths_json, updated)
			VALUES ('repository', '/tmp/original', 'repo', 'README.md', '["README.md"]', 1);
		INSERT INTO claim (seq, id, repo_key, scope, kind, tier, status, claim_text, author_label, created, updated)
			VALUES (7, 'claim', 'repository', 'topic', 'fact', 'pending_publish', 'active', 'Legacy claim', 'author', 1, 1);
		INSERT INTO publication_journal (claim_id, target_path, base_sha256, intended_sha256, intended_content, state, created, updated)
			VALUES ('claim', 'README.md', 'base', 'intended', 'note', 'applied', 1, 1);
		INSERT INTO markdown_file (repo_key, rel_path, file_size, file_mtime_ns, content_sha256, updated)
			VALUES ('repository', 'README.md', 4, 1, 'cached', 1);
		PRAGMA user_version = 1;
	`); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	kb, err := newRegistry(t, directory).OpenKnowledge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version := userVersion(t, raw); version != KnowledgeSchemaVersion {
		t.Fatalf("migrated version = %d, want %d", version, KnowledgeSchemaVersion)
	}
	var claimCheckout, journalCheckout string
	var cursor int64
	if err := raw.QueryRow(`SELECT c.checkout_path, j.checkout_path, cc.seq
		FROM claim c JOIN publication_journal j ON j.claim_id = c.id
		JOIN claim_change cc ON cc.claim_id = c.id`).Scan(&claimCheckout, &journalCheckout, &cursor); err != nil {
		t.Fatal(err)
	}
	if claimCheckout != "/tmp/original" || journalCheckout != "" || cursor != 7 {
		t.Fatalf("migrated checkout and cursor = %q, %q, %d", claimCheckout, journalCheckout, cursor)
	}
	var cached int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM markdown_file`).Scan(&cached); err != nil || cached != 0 {
		t.Fatalf("migrated Markdown cache has %d files, want empty: %v", cached, err)
	}
	if err := kb.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE claim SET status = 'stale' WHERE id = 'claim'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT seq FROM claim_change WHERE claim_id = 'claim'`).Scan(&cursor); err != nil || cursor <= 7 {
		t.Fatalf("change cursor = %d, want greater than 7: %v", cursor, err)
	}
}
