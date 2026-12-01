package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/store"
)

// gitHeadTimeout bounds the optional git rev-parse HEAD lookup.
const gitHeadTimeout = 2 * time.Second

// gitIgnoredVars are stripped from git's environment so caller overrides cannot redirect
// repository commit lookups.
var gitIgnoredVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"}

// VerifyEvidence deterministically checks one evidence item against disk in sub-millisecond
// time. It enforces path containment inside rootReal, extracts 1-based inclusive lines
// StartLine..EndLine, compares normalized excerpts, and records SHA-256, size, and mtime.
func VerifyEvidence(rootReal string, input EvidenceInput) (Evidence, error) {
	if err := validateEvidenceInput(input); err != nil {
		return Evidence{}, err
	}
	absPath, cleanRel, err := ResolveContainedPath(rootReal, input.Path, true)
	if err != nil {
		return Evidence{}, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return Evidence{}, validationErrorf(ErrNotFound, "Evidence file not found: %s", input.Path)
	}
	if !info.Mode().IsRegular() {
		return Evidence{}, validationErrorf(ErrInvalidInput, "Evidence path is not a regular file: %s", input.Path)
	}
	actual, err := readLineRange(absPath, cleanRel, input.StartLine, input.EndLine)
	if err != nil {
		return Evidence{}, err
	}
	cited := normalizeExcerpt(input.Excerpt)
	if actual != cited {
		return Evidence{}, &EvidenceMismatchError{
			Path:      cleanRel,
			StartLine: input.StartLine,
			EndLine:   input.EndLine,
			Cited:     cited,
			Actual:    actual,
		}
	}
	return Evidence{
		RelPath:       cleanRel,
		StartLine:     input.StartLine,
		EndLine:       input.EndLine,
		CommitSHA:     strings.TrimSpace(input.Commit),
		Excerpt:       actual,
		ExcerptSHA256: sha256Hex([]byte(actual)),
		FileSize:      info.Size(),
		FileMtimeNs:   info.ModTime().UnixNano(),
	}, nil
}

// validateEvidenceInput checks line range and excerpt bounds before touching disk.
func validateEvidenceInput(input EvidenceInput) error {
	if input.StartLine < 1 || input.EndLine < input.StartLine {
		return validationErrorf(ErrInvalidInput, "Evidence line range %d-%d is invalid", input.StartLine, input.EndLine)
	}
	if strings.TrimSpace(input.Excerpt) == "" {
		return validationErrorf(ErrInvalidInput, "Evidence excerpt must not be empty")
	}
	if hasControlChar(strings.TrimSpace(input.Commit)) {
		return validationErrorf(ErrInvalidInput, "Evidence commit must not contain control characters")
	}
	return nil
}

// readLineRange reads 1-based inclusive lines startLine..endLine from absPath and joins
// them with "\n" after normalizing CRLF line endings.
func readLineRange(absPath, relPath string, startLine, endLine int) (string, error) {
	data, err := readBoundedFile(absPath, maxEvidenceBytes)
	if err != nil {
		return "", err
	}
	lines := splitNormalizedLines(string(data))
	if endLine > len(lines) {
		return "", &EvidenceMismatchError{
			Path:      relPath,
			StartLine: startLine,
			EndLine:   endLine,
			Cited:     "",
			Actual:    "",
		}
	}
	return strings.Join(lines[startLine-1:endLine], "\n"), nil
}

// splitNormalizedLines splits text on LF after converting CRLF to LF, dropping the
// trailing empty element after a final newline so a 2-line file has length 2.
func splitNormalizedLines(text string) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if normalized == "" {
		return nil
	}
	normalized = strings.TrimSuffix(normalized, "\n")
	return strings.Split(normalized, "\n")
}

// normalizeExcerpt normalizes CRLF to LF and removes a single trailing newline so
// caller-supplied excerpts match sliced file lines consistently.
func normalizeExcerpt(text string) string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	return strings.TrimSuffix(normalized, "\n")
}

// sha256Hex returns the lowercase hexadecimal SHA-256 digest of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// resolveGitHead resolves the current HEAD commit SHA of rootReal using paths.FindOnPath
// and an explicit environment with no shell. Returns "" outside Git or if git is absent.
func resolveGitHead(ctx context.Context, rootReal string, env []string) string {
	if env == nil {
		env = os.Environ()
	}
	pathVal, pathSet := lookupEnvVar(env, "PATH")
	gitPath := paths.FindOnPath("git", pathVal, pathSet)
	if gitPath == "" {
		return ""
	}
	gitCtx, cancel := context.WithTimeout(ctx, gitHeadTimeout)
	defer cancel()
	cmd := exec.CommandContext(gitCtx, gitPath, "-C", rootReal, "rev-parse", "HEAD")
	cmd.Env = filterEnvVars(env, gitIgnoredVars)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// lookupEnvVar reads the last assignment of name from an os.Environ-style slice.
func lookupEnvVar(env []string, name string) (string, bool) {
	val, found := "", false
	for _, entry := range env {
		key, entryVal, ok := strings.Cut(entry, "=")
		if ok && key == name {
			val, found = entryVal, true
		}
	}
	return val, found
}

// filterEnvVars returns a copy of env omitting any variable listed in excluded.
func filterEnvVars(env []string, excluded []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(excluded, key) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// evidenceStatUpdate records a refreshed (size, mtime) for evidence whose content still matches.
type evidenceStatUpdate struct {
	claimID string
	ord     int
	size    int64
	mtimeNs int64
}

// refreshClaimsFreshness performs lazy staleness verification on active/contested claims.
// Unchanged files cost only an os.Stat; modified files re-check the cited line range and
// auto-update claim status to "stale" in SQLite when lines diverge.
func refreshClaimsFreshness(ctx context.Context, kbStore *store.Store, reposByKey map[string]Repo, claims []Claim, now int64) error {
	var staleIDs []string
	var statUpdates []evidenceStatUpdate
	for i := range claims {
		if claims[i].Status == StatusStale || len(claims[i].Evidence) == 0 {
			continue
		}
		repo, ok := reposByKey[claims[i].RepoKey]
		if !ok || repo.RootPath == "" {
			continue
		}
		stale, updates := verifyClaimEvidenceOnDisk(repo.RootPath, claims[i])
		statUpdates = append(statUpdates, updates...)
		if stale {
			claims[i].Status = StatusStale
			claims[i].Updated = now
			staleIDs = append(staleIDs, claims[i].ID)
		}
	}
	if len(staleIDs) == 0 && len(statUpdates) == 0 {
		return nil
	}
	return persistFreshnessUpdates(ctx, kbStore, staleIDs, statUpdates, now)
}

// verifyClaimEvidenceOnDisk checks every evidence item of claim against disk.
func verifyClaimEvidenceOnDisk(rootReal string, claim Claim) (bool, []evidenceStatUpdate) {
	var updates []evidenceStatUpdate
	for _, ev := range claim.Evidence {
		stale, update := checkOneEvidenceFreshness(rootReal, ev)
		if stale {
			return true, nil
		}
		if update != nil {
			updates = append(updates, *update)
		}
	}
	return false, updates
}

// checkOneEvidenceFreshness stats one cited file and re-verifies lines only when size or
// mtime changed.
func checkOneEvidenceFreshness(rootReal string, ev Evidence) (bool, *evidenceStatUpdate) {
	absPath, _, err := ResolveContainedPath(rootReal, ev.RelPath, true)
	if err != nil {
		return true, nil
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() {
		return true, nil
	}
	size, mtime := info.Size(), info.ModTime().UnixNano()
	if size == ev.FileSize && mtime == ev.FileMtimeNs {
		return false, nil
	}
	actual, err := readLineRange(absPath, ev.RelPath, ev.StartLine, ev.EndLine)
	if err != nil {
		var mismatch *EvidenceMismatchError
		if errors.As(err, &mismatch) {
			return true, nil
		}
		return true, nil
	}
	if sha256Hex([]byte(actual)) != ev.ExcerptSHA256 {
		return true, nil
	}
	return false, &evidenceStatUpdate{
		claimID: ev.ClaimID,
		ord:     ev.Ord,
		size:    size,
		mtimeNs: mtime,
	}
}

// persistFreshnessUpdates writes auto-detected staleness and refreshed stat metadata in
// a single short write transaction.
func persistFreshnessUpdates(ctx context.Context, kbStore *store.Store, staleIDs []string, statUpdates []evidenceStatUpdate, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		for _, id := range staleIDs {
			if _, err := tx.ExecContext(ctx,
				`UPDATE claim SET status = ?, updated = ? WHERE id = ? AND status != ?`,
				StatusStale, now, id, StatusStale,
			); err != nil {
				return err
			}
		}
		for _, upd := range statUpdates {
			if _, err := tx.ExecContext(ctx,
				`UPDATE claim_evidence SET file_size = ?, file_mtime_ns = ? WHERE claim_id = ? AND ord = ?`,
				upd.size, upd.mtimeNs, upd.claimID, upd.ord,
			); err != nil {
				return err
			}
		}
		return nil
	})
}
