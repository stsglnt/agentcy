package memory

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"

	"github.com/witseko/agentcy/internal/store"
)

// journalRow mirrors one pending row in publication_journal.
type journalRow struct {
	id              int64
	claimID         string
	targetPath      string
	baseSHA256      string
	intendedSHA256  string
	intendedContent string
}

// RecoverPublications replays any pending publication_journal rows of repo after a crash
// or restart. Files whose current hash matches base_sha256 are atomically updated; files
// already matching intended_sha256 are marked applied; files that diverged are left
// untouched and returned as conflicts. It holds the repository's publication lock.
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

// recoverPublications implements RecoverPublications while the caller holds the lock.
func recoverPublications(ctx context.Context, kbStore *store.Store, repo Repo, now int64) (RecoveryReport, error) {
	report := RecoveryReport{Applied: []string{}, Conflicts: []RecoveryConflict{}}
	pending, err := loadPendingJournalRows(ctx, kbStore, repo.RepoKey)
	if err != nil || len(pending) == 0 {
		return report, err
	}
	touchedClaims := map[string]bool{}
	for _, row := range pending {
		touchedClaims[row.claimID] = true
		conflict, err := recoverOneJournalRow(ctx, kbStore, repo, row, now)
		if err != nil {
			return report, err
		}
		if conflict != nil {
			report.Conflicts = append(report.Conflicts, *conflict)
		}
	}
	applied, err := finalizeRecoveredClaims(ctx, kbStore, touchedClaims, now)
	if err != nil {
		return report, err
	}
	report.Applied = applied
	if len(report.Applied) > 0 {
		// The recovered files are on disk; the next search retries a failed refresh.
		_ = refreshMarkdownIndex(ctx, kbStore, repo, now)
	}
	return report, nil
}

// recordJournalRows persists all planned writes as pending journal rows before disk I/O.
func recordJournalRows(ctx context.Context, kbStore *store.Store, writes []plannedWrite, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		for i := range writes {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO publication_journal (
					claim_id, target_path, base_sha256, intended_sha256,
					intended_content, state, created, updated
				 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				writes[i].claimID, writes[i].targetRel,
				writes[i].baseSHA256, writes[i].intendedSHA256, string(writes[i].intendedContent),
				JournalPending, now, now,
			)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			writes[i].journalID = id
		}
		return nil
	})
}

// executeJournalWrites checks base hashes, atomically writes files, and marks journal rows applied.
func executeJournalWrites(ctx context.Context, kbStore *store.Store, writes []plannedWrite, now int64) error {
	for _, w := range writes {
		currentHash, err := currentDiskSHA256(w.targetAbs)
		if err != nil {
			return err
		}
		if currentHash != w.baseSHA256 && currentHash != w.intendedSHA256 {
			// The conflict error below is what the caller needs; a failed state update
			// leaves the row pending, and recovery then reports the same conflict.
			_ = updateJournalState(ctx, kbStore, w.journalID, JournalConflict, now)
			return validationErrorf(ErrPublicationConflict, "Publication conflict: %s changed on disk", w.targetRel)
		}
		if currentHash != w.intendedSHA256 {
			if err := atomicWriteFile(w.targetAbs, w.intendedContent, w.mode); err != nil {
				return err
			}
		}
		if err := updateJournalState(ctx, kbStore, w.journalID, JournalApplied, now); err != nil {
			return err
		}
	}
	return nil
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

// updateJournalState updates one publication_journal row's state.
func updateJournalState(ctx context.Context, kbStore *store.Store, journalID int64, state string, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE publication_journal SET state = ?, updated = ? WHERE id = ?`,
			state, now, journalID,
		)
		return err
	})
}

// finalizeClaimPublished marks a claim as TierPublished with its published target_path.
func finalizeClaimPublished(ctx context.Context, kbStore *store.Store, claimID, targetRel string, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE claim SET tier = ?, target_path = ?, updated = ? WHERE id = ?`,
			TierPublished, targetRel, now, claimID,
		)
		return err
	})
}

// loadPendingJournalRows reads pending journal entries of the claims of repoKey in
// insertion order.
func loadPendingJournalRows(ctx context.Context, kbStore *store.Store, repoKey string) ([]journalRow, error) {
	var rowsList []journalRow
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT j.id, j.claim_id, j.target_path, j.base_sha256, j.intended_sha256, j.intended_content
			 FROM publication_journal j
			 JOIN claim c ON c.id = j.claim_id
			 WHERE c.repo_key = ? AND j.state = ?
			 ORDER BY j.id ASC`,
			repoKey, JournalPending,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r journalRow
			if err := rows.Scan(
				&r.id, &r.claimID, &r.targetPath,
				&r.baseSHA256, &r.intendedSHA256, &r.intendedContent,
			); err != nil {
				return err
			}
			rowsList = append(rowsList, r)
		}
		return rows.Err()
	})
	return rowsList, err
}

// recoverOneJournalRow reconciles one pending journal entry against disk.
func recoverOneJournalRow(ctx context.Context, kbStore *store.Store, repo Repo, row journalRow, now int64) (*RecoveryConflict, error) {
	targetAbs, _, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, row.targetPath)
	if err != nil || !isMarkdownPath(row.targetPath) {
		if err := updateJournalState(ctx, kbStore, row.id, JournalConflict, now); err != nil {
			return nil, err
		}
		return newRecoveryConflict(repo, row, "target path is no longer inside enrolled knowledge locations"), nil
	}
	currentHash, err := currentDiskSHA256(targetAbs)
	if err != nil {
		return nil, err
	}
	if currentHash == row.intendedSHA256 {
		return nil, updateJournalState(ctx, kbStore, row.id, JournalApplied, now)
	}
	if currentHash != row.baseSHA256 {
		if err := updateJournalState(ctx, kbStore, row.id, JournalConflict, now); err != nil {
			return nil, err
		}
		return newRecoveryConflict(repo, row, "file content diverged on disk before recovery"), nil
	}
	mode := existingModeOrDefault(targetAbs)
	if err := atomicWriteFile(targetAbs, []byte(row.intendedContent), mode); err != nil {
		return nil, err
	}
	return nil, updateJournalState(ctx, kbStore, row.id, JournalApplied, now)
}

// newRecoveryConflict describes a journal row of repo that recovery could not apply.
func newRecoveryConflict(repo Repo, row journalRow, reason string) *RecoveryConflict {
	return &RecoveryConflict{
		JournalID:  row.id,
		ClaimID:    row.claimID,
		RepoKey:    repo.RepoKey,
		TargetPath: row.targetPath,
		Reason:     reason,
	}
}

// existingModeOrDefault returns the file's permission bits or 0644 when absent.
func existingModeOrDefault(path string) os.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0o644
	}
	return info.Mode().Perm()
}

// finalizeRecoveredClaims marks claims published when all their journal rows are applied.
func finalizeRecoveredClaims(ctx context.Context, kbStore *store.Store, claimIDs map[string]bool, now int64) ([]string, error) {
	applied := []string{}
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		for claimID := range claimIDs {
			published, err := finalizeRecoveredClaimTx(ctx, tx, claimID, now)
			if err != nil {
				return err
			}
			if published {
				applied = append(applied, claimID)
			}
		}
		return nil
	})
	sort.Strings(applied)
	return applied, err
}

// finalizeRecoveredClaimTx publishes claimID at the target of its first journal row when
// every journal row of the claim is applied, and reports whether it did.
func finalizeRecoveredClaimTx(ctx context.Context, tx *sql.Tx, claimID string, now int64) (bool, error) {
	var unresolved int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM publication_journal WHERE claim_id = ? AND state != ?`,
		claimID, JournalApplied,
	).Scan(&unresolved); err != nil {
		return false, err
	}
	if unresolved > 0 {
		return false, nil
	}
	var firstTarget string
	if err := tx.QueryRowContext(ctx,
		`SELECT target_path FROM publication_journal WHERE claim_id = ? ORDER BY id ASC LIMIT 1`,
		claimID,
	).Scan(&firstTarget); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE claim SET tier = ?, target_path = ?, updated = ? WHERE id = ?`,
		TierPublished, firstTarget, now, claimID,
	); err != nil {
		return false, err
	}
	return true, nil
}
