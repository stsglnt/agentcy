package memory

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/witseko/agentcy/internal/store"
)

// defaultAuthorLabel names the author of a finding recorded without a participant token.
const defaultAuthorLabel = "member"

// RecordFinding verifies all cited evidence against disk in sub-millisecond time,
// persists a Tier 1 ("live_verified") or Tier 2 ("pending_publish") claim inside
// knowledge.sqlite3, and applies idempotency, superseding, contradiction, and gap
// resolution atomically. The wire decoder has already bounded every text field.
func (service *Service) RecordFinding(ctx context.Context, req RecordFindingRequest) (RecordFindingResult, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return RecordFindingResult{}, err
	}
	repo := req.Repo
	if req.GroupName != "" && repo.GroupName == "" {
		grouped, err := setRepoGroup(ctx, kbStore, repo.RepoKey, req.GroupName, req.Now)
		if err != nil {
			return RecordFindingResult{}, err
		}
		repo.GroupName = grouped.GroupName
	}
	targetClean, err := validateOptionalTargetPath(repo, req.TargetPath)
	if err != nil {
		return RecordFindingResult{}, err
	}
	verified, err := verifyAllEvidence(ctx, repo, req.Evidence, service.env)
	if err != nil {
		return RecordFindingResult{}, err
	}
	return persistClaim(ctx, kbStore, newClaim(repo, req, targetClean, verified), req.ResolvesGapID)
}

// newClaim builds the active claim that RecordFinding stores for req.
func newClaim(repo Repo, req RecordFindingRequest, targetPath string, evidence []Evidence) Claim {
	tier := TierLiveVerified
	if req.ProposeMarkdown {
		tier = TierPendingPublish
	}
	author := req.AuthorLabel
	if author == "" {
		author = defaultAuthorLabel
	}
	return Claim{
		checkoutPath:  repo.RootPath,
		RepoKey:       repo.RepoKey,
		RepoName:      repo.Name,
		GroupName:     repo.GroupName,
		Scope:         req.Scope,
		Kind:          req.Kind,
		Tier:          tier,
		Status:        StatusActive,
		ClaimText:     req.ClaimText,
		AuthorLabel:   author,
		RoomID:        req.RoomID,
		SubmissionKey: req.SubmissionKey,
		SupersedesID:  req.SupersedesID,
		ContradictsID: req.ContradictsID,
		TargetPath:    targetPath,
		Created:       req.Now,
		Updated:       req.Now,
		Evidence:      evidence,
	}
}

// validateOptionalTargetPath verifies an optional Markdown target path is enrolled.
func validateOptionalTargetPath(repo Repo, targetPath string) (string, error) {
	if strings.TrimSpace(targetPath) == "" {
		return "", nil
	}
	_, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, targetPath)
	if err != nil {
		return "", err
	}
	if !isMarkdownPath(cleanRel) {
		return "", validationErrorf(ErrInvalidInput, "Publication target %q must be a Markdown (.md) file", targetPath)
	}
	return cleanRel, nil
}

// verifyAllEvidence verifies every cited item against disk and populates commit SHAs.
func verifyAllEvidence(ctx context.Context, repo Repo, inputs []EvidenceInput, env []string) ([]Evidence, error) {
	verified := make([]Evidence, 0, len(inputs))
	needHead := false
	for idx, input := range inputs {
		ev, err := VerifyEvidence(repo.RootPath, input)
		if err != nil {
			return nil, err
		}
		ev.Ord = idx
		ev.RepoKey = repo.RepoKey
		if ev.CommitSHA == "" {
			needHead = true
		}
		verified = append(verified, ev)
	}
	if needHead {
		head := resolveGitHead(ctx, repo.RootPath, env)
		for i := range verified {
			if verified[i].CommitSHA == "" {
				verified[i].CommitSHA = head
			}
		}
	}
	return verified, nil
}

// persistClaim handles idempotency, cross-references, and atomic insertion of claim + evidence.
func persistClaim(ctx context.Context, kbStore *store.Store, claim Claim, resolvesGapID string) (RecordFindingResult, error) {
	var result RecordFindingResult
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		existing, found, err := checkClaimIdempotencyTx(ctx, tx, claim)
		if err != nil {
			return err
		}
		if found {
			result = RecordFindingResult{Claim: existing, Idempotent: true}
			return nil
		}
		if err := markLinkedClaimTx(ctx, tx, claim.SupersedesID, StatusStale, "Superseded", claim.Updated); err != nil {
			return err
		}
		if err := markLinkedClaimTx(ctx, tx, claim.ContradictsID, StatusContested, "Contradicted", claim.Updated); err != nil {
			return err
		}
		if err := insertClaimTx(ctx, tx, &claim); err != nil {
			return err
		}
		if resolvesGapID != "" {
			if err := resolveGapTx(ctx, tx, resolvesGapID, claim.ID, claim.Updated); err != nil {
				return err
			}
		}
		result = RecordFindingResult{Claim: claim, Idempotent: false}
		return nil
	})
	return result, err
}

// checkClaimIdempotencyTx checks for a prior claim sharing (repo_key, author_label, submission_key).
func checkClaimIdempotencyTx(ctx context.Context, tx *sql.Tx, incoming Claim) (Claim, bool, error) {
	if incoming.SubmissionKey == "" {
		return Claim{}, false, nil
	}
	row := tx.QueryRowContext(ctx,
		claimSelectSQL+` WHERE c.repo_key = ? AND c.author_label = ? AND c.submission_key = ?`,
		incoming.RepoKey, incoming.AuthorLabel, incoming.SubmissionKey,
	)
	existing, err := scanClaim(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, err
	}
	if existing.ClaimText != incoming.ClaimText || existing.Scope != incoming.Scope || existing.Kind != incoming.Kind {
		return Claim{}, false, validationErrorf(ErrSubmissionConflict, "Submission ID already used for a different finding")
	}
	claims := []Claim{existing}
	if err := attachEvidenceTx(ctx, tx, claims); err != nil {
		return Claim{}, false, err
	}
	return claims[0], true, nil
}

// markLinkedClaimTx sets the status of the claim that a new finding supersedes or
// contradicts. label names the link in the not-found error. An empty claimID is a no-op.
func markLinkedClaimTx(ctx context.Context, tx *sql.Tx, claimID, status, label string, now int64) error {
	if claimID == "" {
		return nil
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE claim SET status = ?, updated = ? WHERE id = ?`,
		status, now, claimID,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return validationErrorf(ErrNotFound, "%s claim %q not found", label, claimID)
	}
	return nil
}

// insertClaimTx assigns a cryptographic claim ID and inserts the claim and its evidence.
func insertClaimTx(ctx context.Context, tx *sql.Tx, claim *Claim) error {
	id, err := generateID("c_")
	if err != nil {
		return err
	}
	claim.ID = id
	res, err := tx.ExecContext(ctx,
		`INSERT INTO claim (
			id, repo_key, scope, kind, tier, status, claim_text,
			author_label, room_id, submission_key, supersedes_id, contradicts_id,
			target_path, created, updated, checkout_path
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		claim.ID, claim.RepoKey, claim.Scope, claim.Kind, claim.Tier,
		claim.Status, claim.ClaimText, claim.AuthorLabel, claim.RoomID, claim.SubmissionKey,
		nullableID(claim.SupersedesID), nullableID(claim.ContradictsID), claim.TargetPath,
		claim.Created, claim.Updated, claim.checkoutPath,
	)
	if err != nil {
		return err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return err
	}
	claim.Seq = seq
	for i := range claim.Evidence {
		claim.Evidence[i].ClaimID = claim.ID
		ev := claim.Evidence[i]
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO claim_evidence (
				claim_id, ord, rel_path, start_line, end_line, commit_sha,
				excerpt, excerpt_sha256, file_size, file_mtime_ns
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ev.ClaimID, ev.Ord, ev.RelPath, ev.StartLine, ev.EndLine,
			ev.CommitSHA, ev.Excerpt, ev.ExcerptSHA256, ev.FileSize, ev.FileMtimeNs,
		); err != nil {
			return err
		}
	}
	return nil
}

// nullableID stores an empty optional claim reference as SQL NULL so the foreign key
// on claim(id) applies only to real references.
func nullableID(id string) any {
	if id == "" {
		return nil
	}
	return id
}
