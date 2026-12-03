package memory

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/witseko/agentcy/internal/store"
)

// journalRow is one file in a publication attempt. The topic file is first.
type journalRow struct {
	id              int64
	checkoutPath    string
	targetPath      string
	baseSHA256      string
	intendedSHA256  string
	intendedContent string
	state           string
}

// RecoverPublications reconciles unfinished publications in the checkout that owns them.
func (service *Service) RecoverPublications(ctx context.Context, repo Repo, now int64) (RecoveryReport, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return RecoveryReport{}, err
	}
	mu := service.lockRepo(repo.RepoKey)
	mu.Lock()
	defer mu.Unlock()
	return recoverPublications(ctx, kbStore, repo, now)
}

// recoverPublications finds unfinished attempts, including v1 attempts whose files were
// all marked applied before the claim was finalized.
func recoverPublications(ctx context.Context, kbStore *store.Store, repo Repo, now int64) (RecoveryReport, error) {
	report := RecoveryReport{Applied: []string{}, Conflicts: []RecoveryConflict{}}
	claimIDs, err := unfinishedPublicationIDs(ctx, kbStore, repo)
	if err != nil {
		return report, err
	}
	for _, claimID := range claimIDs {
		rows, err := loadPublicationRows(ctx, kbStore, claimID, repo.RootPath)
		if err != nil {
			return report, err
		}
		conflict, err := reconcilePublication(ctx, kbStore, repo, claimID, rows, now)
		if err != nil {
			return report, err
		}
		if conflict != nil {
			report.Conflicts = append(report.Conflicts, *conflict)
			continue
		}
		report.Applied = append(report.Applied, claimID)
	}
	if len(report.Applied) > 0 {
		// The next search retries a failed index refresh.
		_ = refreshMarkdownIndex(ctx, kbStore, repo, now)
	}
	return report, nil
}

// unfinishedPublicationIDs lists claims in this checkout that can still be reconciled.
func unfinishedPublicationIDs(ctx context.Context, kbStore *store.Store, repo Repo) ([]string, error) {
	var claimIDs []string
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT j.claim_id
			FROM publication_journal j JOIN claim c ON c.id = j.claim_id
			WHERE j.checkout_path IN (?, '') AND c.repo_key = ? AND c.tier NOT IN (?, ?)
			AND NOT EXISTS (SELECT 1 FROM publication_journal conflict
				WHERE conflict.claim_id = j.claim_id AND conflict.checkout_path = j.checkout_path AND conflict.state = ?)
			GROUP BY j.claim_id ORDER BY MIN(j.id)`, repo.RootPath, repo.RepoKey, TierPublished, TierRejected, JournalConflict)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var claimID string
			if err := rows.Scan(&claimID); err != nil {
				return err
			}
			claimIDs = append(claimIDs, claimID)
		}
		return rows.Err()
	})
	return claimIDs, err
}

// loadPublicationRows reads a claim's attempt in the checkout where it was approved.
func loadPublicationRows(ctx context.Context, kbStore *store.Store, claimID, checkout string) ([]journalRow, error) {
	var journal []journalRow
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, checkout_path, target_path, base_sha256, intended_sha256, intended_content, state
			FROM publication_journal WHERE claim_id = ? AND checkout_path IN (?, '') ORDER BY id`, claimID, checkout)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row journalRow
			if err := rows.Scan(&row.id, &row.checkoutPath, &row.targetPath, &row.baseSHA256, &row.intendedSHA256, &row.intendedContent, &row.state); err != nil {
				return err
			}
			journal = append(journal, row)
		}
		return rows.Err()
	})
	return journal, err
}

// recordJournalRows saves the approved plan before any file is written. One claim has
// one plan, so a retry cannot strand an older plan in another checkout.
func recordJournalRows(ctx context.Context, kbStore *store.Store, repo Repo, claimID string, writes []plannedWrite, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		var exists bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM publication_journal WHERE claim_id = ?)`, claimID).Scan(&exists)
		if err != nil {
			return err
		}
		if exists {
			return validationErrorf(ErrPublicationConflict, "Claim %q has an existing publication in another checkout", claimID)
		}
		for _, write := range writes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO publication_journal
				(claim_id, checkout_path, target_path, base_sha256, intended_sha256, intended_content, state, created, updated)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, claimID, repo.RootPath, write.targetRel,
				write.baseSHA256, write.intendedSHA256, string(write.intendedContent), JournalPending, now, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// bindLegacyPublication pins a v1 plan to the checkout explicitly chosen on retry.
func bindLegacyPublication(ctx context.Context, kbStore *store.Store, claimID, checkout string) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE publication_journal SET checkout_path = ?
			WHERE claim_id = ? AND checkout_path = ''`, checkout, claimID)
		return err
	})
}

// reconcilePublication applies the same approved plan on first execution and on retry.
// File writes are replayable by hash. A single transaction commits the final journal
// states and the claim tier after the disk work completes.
func reconcilePublication(ctx context.Context, kbStore *store.Store, repo Repo, claimID string, rows []journalRow, now int64) (*RecoveryConflict, error) {
	if len(rows) == 0 {
		return nil, validationErrorf(ErrNotFound, "Claim %q has no publication journal", claimID)
	}
	for _, row := range rows {
		reason, err := applyJournalFile(repo, row)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			conflict := publicationConflict(repo, claimID, row, reason)
			if row.checkoutPath == "" {
				return conflict, nil
			}
			return conflict, markPublicationConflict(ctx, kbStore, row.id, now)
		}
	}
	return nil, commitPublication(ctx, kbStore, repo, claimID, rows[0].targetPath, now)
}

// applyJournalFile validates the checkout and applies one planned file by hash.
func applyJournalFile(repo Repo, row journalRow) (string, error) {
	target, _, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, row.targetPath)
	if err != nil || !isMarkdownPath(row.targetPath) {
		return "target path is no longer inside enrolled knowledge locations", nil
	}
	currentHash, err := currentDiskSHA256(target)
	if err != nil || currentHash == row.intendedSHA256 {
		return "", err
	}
	if row.checkoutPath == "" {
		return "original checkout unknown; retry approval in the intended checkout", nil
	}
	if currentHash != row.baseSHA256 || row.state == JournalApplied {
		return "file content diverged on disk", nil
	}
	return "", atomicWriteFile(target, []byte(row.intendedContent), existingModeOrDefault(target))
}

// markPublicationConflict records the file that blocked the approved plan.
func markPublicationConflict(ctx context.Context, kbStore *store.Store, journalID, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE publication_journal SET state = ?, updated = ? WHERE id = ?`, JournalConflict, now, journalID)
		return err
	})
}

// commitPublication makes the journal and claim agree in the same transaction.
func commitPublication(ctx context.Context, kbStore *store.Store, repo Repo, claimID, targetPath string, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE publication_journal SET state = ?, updated = ?, checkout_path = ?
			WHERE claim_id = ? AND checkout_path IN (?, '')`, JournalApplied, now, repo.RootPath, claimID, repo.RootPath); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE claim SET tier = ?, target_path = ?, updated = ? WHERE id = ?`,
			TierPublished, targetPath, now, claimID)
		return err
	})
}

// publicationConflict describes the file that prevented publication.
func publicationConflict(repo Repo, claimID string, row journalRow, reason string) *RecoveryConflict {
	return &RecoveryConflict{JournalID: row.id, ClaimID: claimID, RepoKey: repo.RepoKey, TargetPath: row.targetPath, Reason: reason}
}

// currentDiskSHA256 returns the SHA-256 hex digest of path, or "" if the file does not exist.
func currentDiskSHA256(path string) (string, error) {
	data, err := readBoundedFile(path, maxMarkdownBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// atomicWriteFile writes data to a temp file in the target directory, syncs, sets mode,
// and atomically renames it over targetAbs.
func atomicWriteFile(targetAbs string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(targetAbs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	tmp, err := os.CreateTemp(dir, ".agentcy-pub-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetAbs); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// existingModeOrDefault returns the file's permission bits or 0644 when absent.
func existingModeOrDefault(path string) os.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0o644
	}
	return info.Mode().Perm()
}
