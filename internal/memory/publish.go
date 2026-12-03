package memory

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/witseko/agentcy/internal/store"
)

// indexLinksHeading is the managed link-list heading used when linking new topic notes
// into a nearest README.md or index.md.
const indexLinksHeading = "## Knowledge notes"

// plannedWrite describes one journaled Markdown file mutation.
type plannedWrite struct {
	targetRel       string
	baseSHA256      string
	intendedSHA256  string
	intendedContent []byte
}

// ApproveClaim promotes a verified claim to Tier 2 by journaling the base and intended
// hashes in SQLite, inserting the claim under "## Verified claims" while preserving all
// human-written content byte-for-byte, atomically renaming temp files into place, and
// linking newly created topic files in the nearest enrolled README.md or index.md.
// Approvals of claims of one repository run one at a time.
func (service *Service) ApproveClaim(ctx context.Context, req ApproveClaimRequest) (ApproveClaimResult, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	repoKey, err := claimRepoKey(ctx, kbStore, req.ClaimID)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	mu := service.lockRepo(repoKey)
	mu.Lock()
	defer mu.Unlock()
	return approveClaim(ctx, kbStore, req)
}

// RejectClaim transitions a non-published claim to TierRejected without touching any file.
func (service *Service) RejectClaim(ctx context.Context, claimID string, now int64) (Claim, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return Claim{}, err
	}
	repoKey, err := claimRepoKey(ctx, kbStore, claimID)
	if err != nil {
		return Claim{}, err
	}
	mu := service.lockRepo(repoKey)
	mu.Lock()
	defer mu.Unlock()
	var updated Claim
	err = kbStore.Write(ctx, func(tx *sql.Tx) error {
		claim, err := loadUnpublishedClaimTx(ctx, tx, claimID)
		if err != nil {
			return err
		}
		var started bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM publication_journal WHERE claim_id = ?)`, claimID).Scan(&started); err != nil {
			return err
		}
		if started {
			return validationErrorf(ErrPublicationConflict, "Claim %q has an approved publication in progress", claimID)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE claim SET tier = ?, updated = ? WHERE id = ?`,
			TierRejected, now, claimID,
		); err != nil {
			return err
		}
		claim.Tier = TierRejected
		claim.Updated = now
		updated = claim
		return nil
	})
	return updated, err
}

// claimRepoKey returns the repo_key of claimID, or ErrNotFound when the claim is missing.
func claimRepoKey(ctx context.Context, kbStore *store.Store, claimID string) (string, error) {
	var repoKey string
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT repo_key FROM claim WHERE id = ?`, claimID).Scan(&repoKey)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", validationErrorf(ErrNotFound, "Claim %q not found", claimID)
	}
	return repoKey, err
}

// approveClaim publishes req.ClaimID while the caller holds the claim repository's lock.
func approveClaim(ctx context.Context, kbStore *store.Store, req ApproveClaimRequest) (ApproveClaimResult, error) {
	claim, repo, err := loadClaimAndRepoForPublish(ctx, kbStore, req.Caller, req.ClaimID, req.Now)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	rows, err := approvedPlan(ctx, kbStore, repo, claim, req)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	conflict, err := reconcilePublication(ctx, kbStore, repo, claim.ID, rows, req.Now)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	if conflict != nil {
		return ApproveClaimResult{}, validationErrorf(ErrPublicationConflict, "Publication conflict for %s: %s", conflict.TargetPath, conflict.Reason)
	}
	// The Markdown files are already written. The next search retries a failed index refresh.
	_ = refreshMarkdownIndex(ctx, kbStore, repo, req.Now)
	claim.Tier = TierPublished
	claim.TargetPath = rows[0].targetPath
	claim.Updated = req.Now
	result := ApproveClaimResult{Claim: claim, TargetPath: claim.TargetPath, Published: true}
	if len(rows) > 1 {
		result.IndexPath = rows[1].targetPath
	}
	return result, nil
}

// approvedPlan reuses the saved plan on retry or journals a new plan before any disk write.
func approvedPlan(ctx context.Context, kbStore *store.Store, repo Repo, claim Claim, req ApproveClaimRequest) ([]journalRow, error) {
	rows, err := loadPublicationRows(ctx, kbStore, claim.ID, repo.RootPath)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		return resumeApprovedPlan(ctx, kbStore, repo, req, rows)
	}
	target, err := resolvePublishTarget(repo, claim, req.TargetPath)
	if err != nil {
		return nil, err
	}
	writes, err := planPublicationWrites(repo, claim, target)
	if err != nil {
		return nil, err
	}
	if err := recordJournalRows(ctx, kbStore, repo, claim.ID, writes, req.Now); err != nil {
		return nil, err
	}
	return loadPublicationRows(ctx, kbStore, claim.ID, repo.RootPath)
}

// resumeApprovedPlan verifies the retry target and binds an unscoped v1 plan.
func resumeApprovedPlan(ctx context.Context, kbStore *store.Store, repo Repo, req ApproveClaimRequest, rows []journalRow) ([]journalRow, error) {
	if req.TargetPath != "" {
		_, target, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, req.TargetPath)
		if err != nil {
			return nil, err
		}
		if target != rows[0].targetPath {
			return nil, validationErrorf(ErrPublicationConflict, "Claim %q was already approved for %s", req.ClaimID, rows[0].targetPath)
		}
	}
	if rows[0].checkoutPath != "" {
		return rows, nil
	}
	if req.Caller.RepoKey != repo.RepoKey {
		return nil, validationErrorf(ErrPublicationConflict, "Retry approval in the intended checkout of repository %q", repo.Name)
	}
	if err := bindLegacyPublication(ctx, kbStore, req.ClaimID, repo.RootPath); err != nil {
		return nil, err
	}
	return loadPublicationRows(ctx, kbStore, req.ClaimID, repo.RootPath)
}

// loadClaimAndRepoForPublish loads an unpublished claim and the checkout to write it
// into: the caller's checkout for a claim of the caller's repository, otherwise the
// claim repository's registered checkout, enrolled again so its knowledge paths are
// current.
func loadClaimAndRepoForPublish(ctx context.Context, kbStore *store.Store, caller Repo, claimID string, now int64) (Claim, Repo, error) {
	var claim Claim
	var owner Repo
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		var err error
		if claim, err = loadUnpublishedClaimTx(ctx, tx, claimID); err != nil {
			return err
		}
		owner, _, err = loadRepoTx(ctx, tx, claim.RepoKey)
		return err
	})
	if err != nil {
		return Claim{}, Repo{}, err
	}
	if claim.RepoKey == caller.RepoKey {
		return claim, caller, nil
	}
	enrolled, err := enrollRepo(ctx, kbStore, owner.RepoKey, owner.RootPath, now)
	if err != nil {
		return Claim{}, Repo{}, err
	}
	return claim, enrolled, nil
}

// loadUnpublishedClaimTx loads claimID and rejects a missing or already published claim.
func loadUnpublishedClaimTx(ctx context.Context, tx *sql.Tx, claimID string) (Claim, error) {
	claim, found, err := loadClaimByIDTx(ctx, tx, claimID)
	if err != nil {
		return Claim{}, err
	}
	if !found {
		return Claim{}, validationErrorf(ErrNotFound, "Claim %q not found", claimID)
	}
	if claim.Tier == TierPublished {
		return Claim{}, validationErrorf(ErrAlreadyPublished, "Claim %q is already published", claimID)
	}
	return claim, nil
}

// resolvePublishTarget selects and validates the target enrolled Markdown path.
func resolvePublishTarget(repo Repo, claim Claim, explicitTarget string) (string, error) {
	candidate := strings.TrimSpace(explicitTarget)
	if candidate == "" {
		candidate = strings.TrimSpace(claim.TargetPath)
	}
	if candidate == "" {
		candidate = defaultTargetPath(repo, claim.Scope)
	}
	_, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, candidate)
	if err != nil {
		return "", err
	}
	if !isMarkdownPath(cleanRel) {
		return "", validationErrorf(ErrInvalidInput, "Publication target %q must be a Markdown (.md) file", candidate)
	}
	return cleanRel, nil
}

// defaultTargetPath chooses a sensible enrolled Markdown file from repo's enrolled paths.
func defaultTargetPath(repo Repo, scope string) string {
	slug := slugifyScope(scope)
	for _, enrolled := range repo.EnrolledPaths {
		if !isMarkdownPath(enrolled) {
			return filepath.ToSlash(filepath.Join(enrolled, slug+".md"))
		}
	}
	if isMarkdownPath(repo.EntryDoc) {
		return repo.EntryDoc
	}
	return DefaultEntryDoc
}

// slugifyScope turns a claim scope into a safe lowercase filename stem.
func slugifyScope(scope string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(scope) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			sb.WriteRune(r)
			prevDash = false
			continue
		}
		if !prevDash && sb.Len() > 0 {
			sb.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(sb.String(), "-")
	if slug == "" {
		return "notes"
	}
	if len(slug) > 48 {
		return slug[:48]
	}
	return slug
}

// planPublicationWrites prepares the topic file write and optional nearest-index link write.
func planPublicationWrites(repo Repo, claim Claim, targetRel string) ([]plannedWrite, error) {
	targetAbs, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, targetRel)
	if err != nil {
		return nil, err
	}
	existing, baseHash, isNew, err := readTargetForPublish(targetAbs)
	if err != nil {
		return nil, err
	}
	title := noteTitle(cleanRel, claim.Scope)
	entry := formatClaimMarkdownEntry(claim)
	intended := insertClaimMarkdown(existing, isNew, title, entry, claim.ID)
	writes := []plannedWrite{{
		targetRel:       cleanRel,
		baseSHA256:      baseHash,
		intendedSHA256:  sha256Hex(intended),
		intendedContent: intended,
	}}
	if !isNew {
		return writes, nil
	}
	indexWrite, ok, err := planIndexLinkWrite(repo, targetAbs, title)
	if err != nil || !ok {
		return writes, err
	}
	writes = append(writes, indexWrite)
	return writes, nil
}

// readTargetForPublish reads an existing Markdown file or reports it as new.
func readTargetForPublish(targetAbs string) ([]byte, string, bool, error) {
	info, err := os.Stat(targetAbs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", true, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	if !info.Mode().IsRegular() {
		return nil, "", false, validationErrorf(ErrInvalidInput, "Publication target is not a regular file")
	}
	data, err := readBoundedFile(targetAbs, maxMarkdownBytes)
	if err != nil {
		return nil, "", false, err
	}
	return data, sha256Hex(data), false, nil
}

// planIndexLinkWrite builds a journaled update linking a new topic file into the nearest
// enrolled README.md or index.md.
func planIndexLinkWrite(repo Repo, targetAbs, title string) (plannedWrite, bool, error) {
	indexAbs, indexRel, found := findNearestEnrolledIndex(repo, targetAbs)
	if !found {
		return plannedWrite{}, false, nil
	}
	existing, baseHash, isNew, err := readTargetForPublish(indexAbs)
	if err != nil || isNew {
		return plannedWrite{}, false, err
	}
	relLink, err := filepath.Rel(filepath.Dir(indexAbs), targetAbs)
	if err != nil {
		return plannedWrite{}, false, nil
	}
	linkSlash := filepath.ToSlash(relLink)
	if bytes.Contains(existing, []byte("]("+linkSlash+")")) {
		return plannedWrite{}, false, nil
	}
	bullet := fmt.Sprintf("- [%s](%s)", title, linkSlash)
	intended := insertUnderHeading(existing, indexLinksHeading, bullet)
	return plannedWrite{
		targetRel:       indexRel,
		baseSHA256:      baseHash,
		intendedSHA256:  sha256Hex(intended),
		intendedContent: intended,
	}, true, nil
}

// findNearestEnrolledIndex searches from targetAbs's directory up to repo.RootPath for an
// existing enrolled README.md, index.md, or repo.EntryDoc distinct from targetAbs.
func findNearestEnrolledIndex(repo Repo, targetAbs string) (string, string, bool) {
	dir := filepath.Dir(targetAbs)
	for isWithinRoot(repo.RootPath, dir) {
		for _, name := range []string{"README.md", "index.md"} {
			if abs, rel, ok := checkIndexCandidate(repo, filepath.Join(dir, name), targetAbs); ok {
				return abs, rel, true
			}
		}
		if dir == repo.RootPath {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if repo.EntryDoc != "" {
		if abs, rel, ok := checkIndexCandidate(repo, filepath.Join(repo.RootPath, repo.EntryDoc), targetAbs); ok {
			return abs, rel, true
		}
	}
	return "", "", false
}

// checkIndexCandidate verifies candidate exists, is distinct from targetAbs, and is enrolled.
func checkIndexCandidate(repo Repo, candidateAbs, targetAbs string) (string, string, bool) {
	rel, err := filepath.Rel(repo.RootPath, candidateAbs)
	if err != nil {
		return "", "", false
	}
	resolvedAbs, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, filepath.ToSlash(rel))
	if err != nil || resolvedAbs == targetAbs {
		return "", "", false
	}
	info, err := os.Stat(resolvedAbs)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false
	}
	return resolvedAbs, cleanRel, true
}
