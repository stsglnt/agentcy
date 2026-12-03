package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/witseko/agentcy/internal/store"
)

// EnrollRepo reads optional <rootPath>/.agentcy.json (falling back to README.md and
// docs) and validates the checkout paths. The first checkout enrolled for a repository
// remains its default for searches that do not name a checkout.
func (service *Service) EnrollRepo(ctx context.Context, repoKey, rootPath string, now int64) (Repo, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return Repo{}, err
	}
	return enrollRepo(ctx, kbStore, repoKey, rootPath, now)
}

// SetRepoGroup assigns an enrolled repository to a cross-repo federation group, or clears
// its group when groupName is empty. Claims and gaps read the group through the repo row,
// so federation reflects the new membership immediately.
func (service *Service) SetRepoGroup(ctx context.Context, repoKey, groupName string, now int64) (Repo, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return Repo{}, err
	}
	return setRepoGroup(ctx, kbStore, repoKey, groupName, now)
}

// enrollRepo implements EnrollRepo on an open knowledge store.
func enrollRepo(ctx context.Context, kbStore *store.Store, repoKey, rootPath string, now int64) (Repo, error) {
	if strings.TrimSpace(repoKey) == "" || hasControlChar(repoKey) {
		return Repo{}, validationErrorf(ErrInvalidInput, "Repository key must not be empty")
	}
	rootReal, err := canonicalRoot(rootPath)
	if err != nil {
		return Repo{}, err
	}
	cfg, err := loadEnrollmentConfig(rootReal)
	if err != nil {
		return Repo{}, err
	}
	repo := Repo{
		RepoKey:       repoKey,
		RootPath:      rootReal,
		Name:          filepath.Base(rootReal),
		GroupName:     cfg.Group,
		EntryDoc:      cfg.Entry,
		EnrolledPaths: cfg.KnowledgePaths,
		Updated:       now,
	}
	err = kbStore.Write(ctx, func(tx *sql.Tx) error {
		existing, found, err := loadRepoTx(ctx, tx, repoKey)
		if err != nil {
			return err
		}
		if found {
			repo.Name = existing.Name
			if existing.RootPath != repo.RootPath {
				repo.GroupName = existing.GroupName
				return nil
			}
			if existing.GroupName != "" {
				repo.GroupName = existing.GroupName
			}
		}
		return upsertRepoTx(ctx, tx, repo)
	})
	if err != nil {
		return Repo{}, err
	}
	return repo, nil
}

// setRepoGroup implements SetRepoGroup on an open knowledge store.
func setRepoGroup(ctx context.Context, kbStore *store.Store, repoKey, groupName string, now int64) (Repo, error) {
	var repo Repo
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		existing, found, err := loadRepoTx(ctx, tx, repoKey)
		if err != nil {
			return err
		}
		if !found {
			return validationErrorf(ErrNotFound, "Repository %q is not registered", repoKey)
		}
		repo = existing
		repo.GroupName = strings.TrimSpace(groupName)
		repo.Updated = now
		return upsertRepoTx(ctx, tx, repo)
	})
	if err != nil {
		return Repo{}, err
	}
	return repo, nil
}

// upsertRepoTx inserts or updates one row in the repo table.
func upsertRepoTx(ctx context.Context, tx *sql.Tx, repo Repo) error {
	encoded, err := json.Marshal(repo.EnrolledPaths)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO repo (repo_key, root_path, name, group_name, entry_doc, enrolled_paths_json, updated)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(repo_key) DO UPDATE SET
			root_path = excluded.root_path,
			name = excluded.name,
			group_name = excluded.group_name,
			entry_doc = excluded.entry_doc,
			enrolled_paths_json = excluded.enrolled_paths_json,
			updated = excluded.updated`,
		repo.RepoKey, repo.RootPath, repo.Name, repo.GroupName, repo.EntryDoc, string(encoded), repo.Updated,
	)
	return err
}

// loadRepoTx fetches one repo by primary key.
func loadRepoTx(ctx context.Context, tx *sql.Tx, repoKey string) (Repo, bool, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT repo_key, root_path, name, group_name, entry_doc, enrolled_paths_json, updated
		 FROM repo WHERE repo_key = ?`,
		repoKey,
	)
	repo, err := scanRepo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Repo{}, false, nil
	}
	if err != nil {
		return Repo{}, false, err
	}
	return repo, true, nil
}

// findReposByNameOrKeyTx returns all repos matching either repo_key or name.
func findReposByNameOrKeyTx(ctx context.Context, tx *sql.Tx, target string) ([]Repo, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT repo_key, root_path, name, group_name, entry_doc, enrolled_paths_json, updated
		 FROM repo WHERE repo_key = ? OR name = ? ORDER BY repo_key`,
		target, target,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRepoRows(rows)
}

// findReposByGroupTx returns all repos belonging to groupName in deterministic key order.
func findReposByGroupTx(ctx context.Context, tx *sql.Tx, groupName string) ([]Repo, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT repo_key, root_path, name, group_name, entry_doc, enrolled_paths_json, updated
		 FROM repo WHERE group_name = ? ORDER BY repo_key`,
		groupName,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRepoRows(rows)
}

// federatedReposTx returns the repositories that repoKey federates with: every repo of
// its group, or only the repo itself when it has no group. It returns nil for a repo
// that is not registered.
func federatedReposTx(ctx context.Context, tx *sql.Tx, repoKey string) ([]Repo, error) {
	repo, found, err := loadRepoTx(ctx, tx, repoKey)
	if err != nil || !found {
		return nil, err
	}
	if repo.GroupName == "" {
		return []Repo{repo}, nil
	}
	return findReposByGroupTx(ctx, tx, repo.GroupName)
}

// repoScanner abstracts *sql.Row and *sql.Rows for shared scanning logic.
type repoScanner interface {
	Scan(dest ...any) error
}

// scanRepo decodes one repo row including its enrolled_paths_json array.
func scanRepo(scanner repoScanner) (Repo, error) {
	var repo Repo
	var pathsJSON string
	err := scanner.Scan(
		&repo.RepoKey, &repo.RootPath, &repo.Name, &repo.GroupName,
		&repo.EntryDoc, &pathsJSON, &repo.Updated,
	)
	if err != nil {
		return Repo{}, err
	}
	if err := json.Unmarshal([]byte(pathsJSON), &repo.EnrolledPaths); err != nil {
		return Repo{}, err
	}
	return repo, nil
}

// scanRepoRows scans every row from rows into a Repo slice.
func scanRepoRows(rows *sql.Rows) ([]Repo, error) {
	var repos []Repo
	for rows.Next() {
		repo, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		repos = append(repos, repo)
	}
	return repos, rows.Err()
}
