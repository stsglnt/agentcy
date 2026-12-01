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
// docs), validates every enrolled path stays strictly inside rootPath, and upserts the
// repository record in knowledge.sqlite3. An existing operator-configured group name is
// preserved when .agentcy.json does not override it.
func EnrollRepo(ctx context.Context, kbStore *store.Store, repoKey, rootPath string, now int64) (Repo, error) {
	if err := validateRepoKey(repoKey); err != nil {
		return Repo{}, err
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
		if found && existing.GroupName != "" {
			repo.GroupName = existing.GroupName
		}
		return upsertRepoTx(ctx, tx, repo)
	})
	if err != nil {
		return Repo{}, err
	}
	return repo, nil
}

// SetRepoGroup assigns a repository to a cross-repo federation group (or clears its
// group when groupName is empty), updating existing claims and open gaps for that repo
// so federation searches immediately reflect the new membership.
func SetRepoGroup(ctx context.Context, kbStore *store.Store, repoKey, rootPath, groupName string, now int64) (Repo, error) {
	if err := validateRepoKey(repoKey); err != nil {
		return Repo{}, err
	}
	groupName = strings.TrimSpace(groupName)
	if err := validateGroupName(groupName); err != nil {
		return Repo{}, err
	}
	var repo Repo
	if rootPath != "" {
		enrolled, err := EnrollRepo(ctx, kbStore, repoKey, rootPath, now)
		if err != nil {
			return Repo{}, err
		}
		repo = enrolled
	}
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		var err error
		repo, err = applyRepoGroupTx(ctx, tx, repo, repoKey, groupName, now)
		return err
	})
	if err != nil {
		return Repo{}, err
	}
	return repo, nil
}

// applyRepoGroupTx loads repo when absent, updates its group_name, and propagates the
// group change to existing claims and gaps.
func applyRepoGroupTx(ctx context.Context, tx *sql.Tx, repo Repo, repoKey, groupName string, now int64) (Repo, error) {
	if repo.RepoKey == "" {
		existing, found, err := loadRepoTx(ctx, tx, repoKey)
		if err != nil {
			return Repo{}, err
		}
		if !found {
			return Repo{}, validationErrorf(ErrNotFound, "Repository %q is not registered", repoKey)
		}
		repo = existing
	}
	repo.GroupName = groupName
	repo.Updated = now
	if err := upsertRepoTx(ctx, tx, repo); err != nil {
		return Repo{}, err
	}
	return repo, propagateRepoGroupTx(ctx, tx, repoKey, groupName)
}

// validateRepoKey ensures repoKey is non-empty and free of control characters.
func validateRepoKey(repoKey string) error {
	if strings.TrimSpace(repoKey) == "" || hasControlChar(repoKey) {
		return validationErrorf(ErrInvalidInput, "Repository key must not be empty")
	}
	return nil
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

// propagateRepoGroupTx keeps denormalized group_name on claims and gaps aligned with
// the repo's current group assignment.
func propagateRepoGroupTx(ctx context.Context, tx *sql.Tx, repoKey, groupName string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE claim SET group_name = ? WHERE repo_key = ?`,
		groupName, repoKey,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`UPDATE knowledge_gap SET group_name = ? WHERE target_repo_key = ?`,
		groupName, repoKey,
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

// resolveFederatedReposTx computes the set of repositories in scope for a query.
// When repoFilter is set, it matches repos by key or name. Otherwise it includes all
// repos sharing groupFilter (or the caller repo's group when non-empty) plus callerKey.
func resolveFederatedReposTx(ctx context.Context, tx *sql.Tx, callerKey, repoFilter, groupFilter string) ([]Repo, string, error) {
	if repoFilter != "" {
		repos, err := findReposByNameOrKeyTx(ctx, tx, repoFilter)
		return repos, groupFilter, err
	}
	caller, hasCaller, err := loadOptionalRepoTx(ctx, tx, callerKey)
	if err != nil {
		return nil, "", err
	}
	effectiveGroup := strings.TrimSpace(groupFilter)
	if effectiveGroup == "" && hasCaller {
		effectiveGroup = caller.GroupName
	}
	if effectiveGroup == "" {
		return singleRepoSlice(caller, hasCaller), "", nil
	}
	repos, err := findReposByGroupTx(ctx, tx, effectiveGroup)
	if err != nil {
		return nil, "", err
	}
	if hasCaller && !containsRepoKey(repos, caller.RepoKey) {
		repos = append(repos, caller)
	}
	return repos, effectiveGroup, nil
}

// loadOptionalRepoTx loads repoKey when non-empty.
func loadOptionalRepoTx(ctx context.Context, tx *sql.Tx, repoKey string) (Repo, bool, error) {
	if repoKey == "" {
		return Repo{}, false, nil
	}
	return loadRepoTx(ctx, tx, repoKey)
}

// singleRepoSlice returns a one-element slice when present is true, or nil otherwise.
func singleRepoSlice(repo Repo, present bool) []Repo {
	if !present {
		return nil
	}
	return []Repo{repo}
}

// containsRepoKey reports whether repos already includes repoKey.
func containsRepoKey(repos []Repo, repoKey string) bool {
	for _, repo := range repos {
		if repo.RepoKey == repoKey {
			return true
		}
	}
	return false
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
