package memory

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/store"
)

// RecordFinding verifies all cited evidence against disk in sub-millisecond time,
// persists a Tier 1 ("live_verified") or Tier 2 ("pending_publish") claim inside
// knowledge.sqlite3, and applies idempotency, superseding, contradiction, and gap
// resolution atomically.
func RecordFinding(ctx context.Context, kbStore *store.Store, req RecordFindingRequest) (RecordFindingResult, error) {
	norm, err := normalizeRecordFindingRequest(req)
	if err != nil {
		return RecordFindingResult{}, err
	}
	repo, err := ensureRepoForFinding(ctx, kbStore, norm)
	if err != nil {
		return RecordFindingResult{}, err
	}
	targetClean, err := validateOptionalTargetPath(repo, norm.TargetPath)
	if err != nil {
		return RecordFindingResult{}, err
	}
	verified, err := verifyAllEvidence(ctx, repo, norm.Evidence, norm.Env)
	if err != nil {
		return RecordFindingResult{}, err
	}
	tier := TierLiveVerified
	if norm.ProposeMarkdown {
		tier = TierPendingPublish
	}
	claim := Claim{
		RepoKey:       repo.RepoKey,
		RepoName:      repo.Name,
		GroupName:     repo.GroupName,
		Scope:         norm.Scope,
		Kind:          norm.Kind,
		Tier:          tier,
		Status:        StatusActive,
		ClaimText:     norm.ClaimText,
		AuthorLabel:   norm.AuthorLabel,
		RoomID:        norm.RoomID,
		SubmissionKey: norm.SubmissionKey,
		SupersedesID:  norm.SupersedesID,
		ContradictsID: norm.ContradictsID,
		TargetPath:    targetClean,
		Created:       norm.Now,
		Updated:       norm.Now,
		Evidence:      verified,
	}
	return persistClaim(ctx, kbStore, claim, norm.ResolvesGapID)
}

// normalizeRecordFindingRequest validates and defaults fields of RecordFindingRequest.
func normalizeRecordFindingRequest(req RecordFindingRequest) (RecordFindingRequest, error) {
	req.Scope = strings.TrimSpace(req.Scope)
	req.ClaimText = strings.TrimSpace(req.ClaimText)
	req.AuthorLabel = strings.TrimSpace(req.AuthorLabel)
	req.GroupName = strings.TrimSpace(req.GroupName)
	req.Kind = strings.TrimSpace(req.Kind)
	if req.Kind == "" {
		req.Kind = KindFact
	}
	if req.AuthorLabel == "" {
		req.AuthorLabel = "member"
	}
	if err := validateClaimFields(req); err != nil {
		return RecordFindingRequest{}, err
	}
	if len(req.Evidence) == 0 || len(req.Evidence) > maxEvidenceItems {
		return RecordFindingRequest{}, validationErrorf(
			ErrInvalidInput, "Finding must cite between 1 and %d evidence items", maxEvidenceItems,
		)
	}
	return req, nil
}

// validateClaimFields checks claim text, scope, kind, and optional identifiers.
func validateClaimFields(req RecordFindingRequest) error {
	if err := validateRepoKey(req.RepoKey); err != nil {
		return err
	}
	if req.Scope == "" || utf8.RuneCountInString(req.Scope) > maxScopeRunes || hasControlChar(req.Scope) {
		return validationErrorf(ErrInvalidInput, "Scope must be 1 to %d printable characters", maxScopeRunes)
	}
	if !isValidKind(req.Kind) {
		return validationErrorf(ErrInvalidInput, "Kind must be fact, contract, or decision")
	}
	if req.ClaimText == "" || utf8.RuneCountInString(req.ClaimText) > maxClaimRunes {
		return validationErrorf(ErrInvalidInput, "Claim text must be 1 to %d characters", maxClaimRunes)
	}
	if err := validateGroupName(req.GroupName); err != nil {
		return err
	}
	return nil
}

// isValidKind reports whether kind is one of the allowed claim kinds.
func isValidKind(kind string) bool {
	return kind == KindFact || kind == KindContract || kind == KindDecision
}

// ensureRepoForFinding enrolls the repository and applies an optional initial group name.
func ensureRepoForFinding(ctx context.Context, kbStore *store.Store, req RecordFindingRequest) (Repo, error) {
	repo, err := EnrollRepo(ctx, kbStore, req.RepoKey, req.RootPath, req.Now)
	if err != nil {
		return Repo{}, err
	}
	if req.GroupName != "" && repo.GroupName == "" {
		return SetRepoGroup(ctx, kbStore, repo.RepoKey, repo.RootPath, req.GroupName, req.Now)
	}
	return repo, nil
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
		if err := applyClaimLinksTx(ctx, tx, claim.SupersedesID, claim.ContradictsID, claim.Updated); err != nil {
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
		`SELECT c.seq, c.id, c.repo_key, r.name, c.group_name, c.scope, c.kind, c.tier, c.status,
		        c.claim_text, c.author_label, c.room_id, c.submission_key, c.supersedes_id,
		        c.contradicts_id, c.target_path, c.created, c.updated
		 FROM claim c
		 JOIN repo r ON r.repo_key = c.repo_key
		 WHERE c.repo_key = ? AND c.author_label = ? AND c.submission_key = ?`,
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
	evidence, err := loadClaimEvidenceTx(ctx, tx, existing.ID)
	if err != nil {
		return Claim{}, false, err
	}
	existing.Evidence = evidence
	return existing, true, nil
}

// applyClaimLinksTx validates and updates claims referenced by supersedes_id or contradicts_id.
func applyClaimLinksTx(ctx context.Context, tx *sql.Tx, supersedesID, contradictsID string, now int64) error {
	if supersedesID != "" {
		res, err := tx.ExecContext(ctx,
			`UPDATE claim SET status = ?, updated = ? WHERE id = ?`,
			StatusStale, now, supersedesID,
		)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return validationErrorf(ErrNotFound, "Superseded claim %q not found", supersedesID)
		}
	}
	if contradictsID != "" {
		res, err := tx.ExecContext(ctx,
			`UPDATE claim SET status = ?, updated = ? WHERE id = ?`,
			StatusContested, now, contradictsID,
		)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return validationErrorf(ErrNotFound, "Contradicted claim %q not found", contradictsID)
		}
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
			id, repo_key, group_name, scope, kind, tier, status, claim_text,
			author_label, room_id, submission_key, supersedes_id, contradicts_id,
			target_path, created, updated
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		claim.ID, claim.RepoKey, claim.GroupName, claim.Scope, claim.Kind, claim.Tier,
		claim.Status, claim.ClaimText, claim.AuthorLabel, claim.RoomID, claim.SubmissionKey,
		claim.SupersedesID, claim.ContradictsID, claim.TargetPath, claim.Created, claim.Updated,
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
				claim_id, ord, repo_key, rel_path, start_line, end_line, commit_sha,
				excerpt, excerpt_sha256, file_size, file_mtime_ns
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ev.ClaimID, ev.Ord, ev.RepoKey, ev.RelPath, ev.StartLine, ev.EndLine,
			ev.CommitSHA, ev.Excerpt, ev.ExcerptSHA256, ev.FileSize, ev.FileMtimeNs,
		); err != nil {
			return err
		}
	}
	return nil
}

// resolveGapTx marks a knowledge_gap as resolved by claimID.
func resolveGapTx(ctx context.Context, tx *sql.Tx, gapID, claimID string, now int64) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE knowledge_gap SET status = ?, resolved_by_claim_id = ?, resolved_at = ?
		 WHERE id = ?`,
		GapResolved, claimID, now, gapID,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return validationErrorf(ErrNotFound, "Knowledge gap %q not found", gapID)
	}
	return nil
}

// SearchKB searches claims and enrolled Markdown sections across federated repositories,
// refreshing changed Markdown files on demand and lazily verifying Tier 1 claim freshness
// against disk before returning results.
func SearchKB(ctx context.Context, kbStore *store.Store, req SearchKBRequest) (SearchKBResult, error) {
	if req.Kind != "" && !isValidKind(req.Kind) {
		return SearchKBResult{}, validationErrorf(ErrInvalidInput, "Kind must be fact, contract, or decision")
	}
	if err := enrollIfRootProvided(ctx, kbStore, req.RepoKey, req.RootPath, req.Now); err != nil {
		return SearchKBResult{}, err
	}
	limit := clampLimit(req.Limit, defaultSearchLimit, maxSearchLimit)
	repos, err := loadSearchScopeRepos(ctx, kbStore, req.RepoKey, req.Repo, req.Group)
	if err != nil {
		return SearchKBResult{}, err
	}
	if len(repos) == 0 {
		return SearchKBResult{Claims: []Claim{}, MarkdownHits: []MarkdownHit{}, OpenGaps: []KnowledgeGap{}}, nil
	}
	if err := refreshAllMarkdownIndexes(ctx, kbStore, repos, req.Now); err != nil {
		return SearchKBResult{}, err
	}
	result, err := executeSearchRead(ctx, kbStore, repos, req, limit)
	if err != nil {
		return SearchKBResult{}, err
	}
	if err := refreshClaimsFreshness(ctx, kbStore, indexReposByKey(repos), result.Claims, req.Now); err != nil {
		return SearchKBResult{}, err
	}
	result.Claims = sortActiveFirst(result.Claims)
	return result, nil
}

// enrollIfRootProvided enrolls repoKey when both repoKey and rootPath are supplied.
func enrollIfRootProvided(ctx context.Context, kbStore *store.Store, repoKey, rootPath string, now int64) error {
	if repoKey == "" || rootPath == "" {
		return nil
	}
	_, err := EnrollRepo(ctx, kbStore, repoKey, rootPath, now)
	return err
}

// refreshAllMarkdownIndexes refreshes enrolled Markdown sections for every repo in repos.
func refreshAllMarkdownIndexes(ctx context.Context, kbStore *store.Store, repos []Repo, now int64) error {
	for _, repo := range repos {
		if err := RefreshMarkdownIndex(ctx, kbStore, repo, now); err != nil {
			return err
		}
	}
	return nil
}

// loadSearchScopeRepos resolves all repositories included in a SearchKB call.
func loadSearchScopeRepos(ctx context.Context, kbStore *store.Store, callerKey, repoFilter, groupFilter string) ([]Repo, error) {
	var repos []Repo
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		var err error
		repos, _, err = resolveFederatedReposTx(ctx, tx, callerKey, strings.TrimSpace(repoFilter), strings.TrimSpace(groupFilter))
		return err
	})
	return repos, err
}

// executeSearchRead runs the FTS5 claim, Markdown, and gap queries in one read snapshot.
func executeSearchRead(ctx context.Context, kbStore *store.Store, repos []Repo, req SearchKBRequest, limit int) (SearchKBResult, error) {
	repoKeys := extractRepoKeys(repos)
	expr := ftsMatchExpression(req.Query)
	result := SearchKBResult{
		Claims:       []Claim{},
		MarkdownHits: []MarkdownHit{},
		OpenGaps:     []KnowledgeGap{},
	}
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		claims, err := queryClaimsTx(ctx, tx, claimQuery{
			repoKeys: repoKeys,
			ftsExpr:  expr,
			scope:    strings.TrimSpace(req.Scope),
			kind:     strings.TrimSpace(req.Kind),
			afterSeq: req.AfterSeq,
			limit:    limit,
		})
		if err != nil {
			return err
		}
		if err := attachEvidenceTx(ctx, tx, claims); err != nil {
			return err
		}
		mdHits, err := searchMarkdownFTSTx(ctx, tx, expr, repoKeys, strings.TrimSpace(req.Scope), limit)
		if err != nil {
			return err
		}
		gaps, err := loadOpenGapsTx(ctx, tx, repoKeys, maxDeltaGaps)
		if err != nil {
			return err
		}
		latestSeq, err := maxClaimSeqTx(ctx, tx, repoKeys)
		if err != nil {
			return err
		}
		result.Claims = claims
		result.MarkdownHits = mdHits
		result.OpenGaps = gaps
		result.LatestSeq = latestSeq
		return nil
	})
	return result, err
}

// RequestKB searches the target repository first and idempotently opens a routable
// knowledge_gap when callers need verified information from another repository.
func RequestKB(ctx context.Context, kbStore *store.Store, req RequestKBRequest) (RequestKBResult, error) {
	req.TargetRepo = strings.TrimSpace(req.TargetRepo)
	req.Scope = strings.TrimSpace(req.Scope)
	req.Question = strings.TrimSpace(req.Question)
	req.RequesterLabel = strings.TrimSpace(req.RequesterLabel)
	if req.RequesterLabel == "" {
		req.RequesterLabel = "member"
	}
	if err := validateRequestKBFields(req); err != nil {
		return RequestKBResult{}, err
	}
	if req.CallerRootPath != "" && req.CallerRepoKey != "" {
		if _, err := EnrollRepo(ctx, kbStore, req.CallerRepoKey, req.CallerRootPath, req.Now); err != nil {
			return RequestKBResult{}, err
		}
	}
	targetKey, targetName, groupName, err := resolveGapTarget(ctx, kbStore, req.CallerRepoKey, req.TargetRepo)
	if err != nil {
		return RequestKBResult{}, err
	}
	searchRes, err := SearchKB(ctx, kbStore, SearchKBRequest{
		Repo:  targetKey,
		Query: req.Question,
		Scope: req.Scope,
		Limit: defaultSearchLimit,
		Now:   req.Now,
	})
	if err != nil {
		return RequestKBResult{}, err
	}
	gap, idempotent, err := persistGap(ctx, kbStore, KnowledgeGap{
		TargetRepoKey:  targetKey,
		TargetRepoName: targetName,
		GroupName:      groupName,
		Scope:          req.Scope,
		Question:       req.Question,
		Status:         GapOpen,
		RequesterRoom:  req.RequesterRoom,
		RequesterLabel: req.RequesterLabel,
		SubmissionKey:  req.SubmissionKey,
		Created:        req.Now,
	})
	if err != nil {
		return RequestKBResult{}, err
	}
	return RequestKBResult{
		Gap:            gap,
		Idempotent:     idempotent,
		ExistingClaims: searchRes.Claims,
		MarkdownHits:   searchRes.MarkdownHits,
	}, nil
}

// validateRequestKBFields checks target_repo, scope, and question constraints.
func validateRequestKBFields(req RequestKBRequest) error {
	if req.TargetRepo == "" || utf8.RuneCountInString(req.TargetRepo) > maxScopeRunes || hasControlChar(req.TargetRepo) {
		return validationErrorf(ErrInvalidInput, "Target repository must be 1 to %d printable characters", maxScopeRunes)
	}
	if utf8.RuneCountInString(req.Scope) > maxScopeRunes || hasControlChar(req.Scope) {
		return validationErrorf(ErrInvalidInput, "Scope must be at most %d printable characters", maxScopeRunes)
	}
	if req.Question == "" || utf8.RuneCountInString(req.Question) > maxQuestionRunes {
		return validationErrorf(ErrInvalidInput, "Question must be 1 to %d characters", maxQuestionRunes)
	}
	return nil
}

// resolveGapTarget resolves a target repository by key or name and inherits group_name.
func resolveGapTarget(ctx context.Context, kbStore *store.Store, callerKey, targetRepo string) (string, string, string, error) {
	targetKey := targetRepo
	targetName := targetRepo
	groupName := ""
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		matches, err := findReposByNameOrKeyTx(ctx, tx, targetRepo)
		if err != nil {
			return err
		}
		if len(matches) > 0 {
			targetKey = matches[0].RepoKey
			targetName = matches[0].Name
			groupName = matches[0].GroupName
		}
		if groupName == "" && callerKey != "" {
			caller, found, err := loadRepoTx(ctx, tx, callerKey)
			if err != nil {
				return err
			}
			if found {
				groupName = caller.GroupName
			}
		}
		return nil
	})
	return targetKey, targetName, groupName, err
}

// persistGap inserts or idempotently returns a knowledge_gap.
func persistGap(ctx context.Context, kbStore *store.Store, gap KnowledgeGap) (KnowledgeGap, bool, error) {
	var saved KnowledgeGap
	var idempotent bool
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		existing, found, err := checkGapIdempotencyTx(ctx, tx, gap)
		if err != nil {
			return err
		}
		if found {
			saved, idempotent = existing, true
			return nil
		}
		inserted, err := insertGapTx(ctx, tx, gap)
		if err != nil {
			return err
		}
		saved = inserted
		return nil
	})
	return saved, idempotent, err
}

// checkGapIdempotencyTx checks for a prior gap with the same submission key and verifies
// payload equality.
func checkGapIdempotencyTx(ctx context.Context, tx *sql.Tx, gap KnowledgeGap) (KnowledgeGap, bool, error) {
	if gap.SubmissionKey == "" {
		return KnowledgeGap{}, false, nil
	}
	existing, found, err := loadGapBySubmissionTx(ctx, tx, gap.TargetRepoKey, gap.RequesterLabel, gap.SubmissionKey)
	if err != nil || !found {
		return KnowledgeGap{}, false, err
	}
	if existing.Scope != gap.Scope || existing.Question != gap.Question {
		return KnowledgeGap{}, false, validationErrorf(ErrSubmissionConflict, "Submission ID already used for a different knowledge request")
	}
	return existing, true, nil
}

// insertGapTx generates a g_<hex> ID and inserts a new open knowledge_gap row.
func insertGapTx(ctx context.Context, tx *sql.Tx, gap KnowledgeGap) (KnowledgeGap, error) {
	id, err := generateID("g_")
	if err != nil {
		return KnowledgeGap{}, err
	}
	gap.ID = id
	res, err := tx.ExecContext(ctx,
		`INSERT INTO knowledge_gap (
			id, target_repo_key, group_name, scope, question, status,
			resolved_by_claim_id, requester_room, requester_label, submission_key,
			created, resolved_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		gap.ID, gap.TargetRepoKey, gap.GroupName, gap.Scope, gap.Question, gap.Status,
		"", gap.RequesterRoom, gap.RequesterLabel, gap.SubmissionKey, gap.Created, 0,
	)
	if err != nil {
		return KnowledgeGap{}, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return KnowledgeGap{}, err
	}
	gap.Seq = seq
	return gap, nil
}

// DeltasSince returns incremental claims (with seq > afterSeq) and open knowledge gaps
// for groupOrRepo (matching a group name, repo key, or repo name, expanding to the
// repo's federation group when set) optionally filtered by scopes.
func DeltasSince(ctx context.Context, kbStore *store.Store, groupOrRepo string, scopes []string, afterSeq int64) (KBDelta, error) {
	delta := KBDelta{
		Claims:    []Claim{},
		OpenGaps:  []KnowledgeGap{},
		LatestSeq: afterSeq,
	}
	target := strings.TrimSpace(groupOrRepo)
	if target == "" {
		return delta, nil
	}
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		repoKeys, err := resolveDeltaRepoKeysTx(ctx, tx, target)
		if err != nil || len(repoKeys) == 0 {
			return err
		}
		claims, err := queryClaimsTx(ctx, tx, claimQuery{
			repoKeys: repoKeys,
			afterSeq: afterSeq,
			ascOrder: true,
			limit:    maxDeltaClaims,
		})
		if err != nil {
			return err
		}
		claims = filterClaimsByScopes(claims, scopes)
		if err := attachEvidenceTx(ctx, tx, claims); err != nil {
			return err
		}
		gaps, err := loadOpenGapsTx(ctx, tx, repoKeys, maxDeltaGaps)
		if err != nil {
			return err
		}
		latest := afterSeq
		for _, claim := range claims {
			if claim.Seq > latest {
				latest = claim.Seq
			}
		}
		delta.Claims = claims
		delta.OpenGaps = gaps
		delta.LatestSeq = latest
		return nil
	})
	return delta, err
}

// resolveDeltaRepoKeysTx maps a group name, repo key, or repo name to all federated repo keys.
func resolveDeltaRepoKeysTx(ctx context.Context, tx *sql.Tx, groupOrRepo string) ([]string, error) {
	byGroup, err := findReposByGroupTx(ctx, tx, groupOrRepo)
	if err != nil {
		return nil, err
	}
	if len(byGroup) > 0 {
		return extractRepoKeys(byGroup), nil
	}
	byRepo, err := findReposByNameOrKeyTx(ctx, tx, groupOrRepo)
	if err != nil || len(byRepo) == 0 {
		return nil, err
	}
	if byRepo[0].GroupName != "" {
		groupRepos, err := findReposByGroupTx(ctx, tx, byRepo[0].GroupName)
		if err != nil {
			return nil, err
		}
		return extractRepoKeys(groupRepos), nil
	}
	return extractRepoKeys(byRepo), nil
}

// ListKB returns the operator-facing view of a repository's federated knowledge base,
// lazily refreshing claim freshness before filtering by tier and staleness.
func ListKB(ctx context.Context, kbStore *store.Store, req ListKBRequest) (ListKBResult, error) {
	if err := enrollIfRootProvided(ctx, kbStore, req.RepoKey, req.RootPath, req.Now); err != nil {
		return ListKBResult{}, err
	}
	result := ListKBResult{
		Repos:  []Repo{},
		Claims: []Claim{},
		Gaps:   []KnowledgeGap{},
	}
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		return readListKBTx(ctx, tx, req, &result)
	})
	if err != nil {
		return ListKBResult{}, err
	}
	if err := refreshClaimsFreshness(ctx, kbStore, indexReposByKey(result.Repos), result.Claims, req.Now); err != nil {
		return ListKBResult{}, err
	}
	if !req.IncludeStale {
		result.Claims = filterOutStale(result.Claims)
	}
	return result, nil
}

// readListKBTx populates a ListKBResult inside a single read snapshot.
func readListKBTx(ctx context.Context, tx *sql.Tx, req ListKBRequest, result *ListKBResult) error {
	loaded, found, err := loadOptionalRepoTx(ctx, tx, req.RepoKey)
	if err != nil {
		return err
	}
	if found {
		result.Repo = loaded
	}
	repos, effectiveGroup, err := resolveFederatedReposTx(ctx, tx, req.RepoKey, "", req.Group)
	if err != nil {
		return err
	}
	result.Repos = repos
	result.GroupName = effectiveGroup
	if len(repos) == 0 {
		return nil
	}
	return populateListKBEntriesTx(ctx, tx, extractRepoKeys(repos), strings.TrimSpace(req.Tier), result)
}

// populateListKBEntriesTx loads claims, evidence, open gaps, and latest_seq for repoKeys.
func populateListKBEntriesTx(ctx context.Context, tx *sql.Tx, repoKeys []string, tier string, result *ListKBResult) error {
	claims, err := queryClaimsTx(ctx, tx, claimQuery{
		repoKeys:        repoKeys,
		tier:            tier,
		includeRejected: tier == TierRejected,
		limit:           maxSearchLimit,
	})
	if err != nil {
		return err
	}
	if err := attachEvidenceTx(ctx, tx, claims); err != nil {
		return err
	}
	gaps, err := loadOpenGapsTx(ctx, tx, repoKeys, maxSearchLimit)
	if err != nil {
		return err
	}
	latestSeq, err := maxClaimSeqTx(ctx, tx, repoKeys)
	if err != nil {
		return err
	}
	result.Claims = claims
	result.Gaps = gaps
	result.LatestSeq = latestSeq
	return nil
}

// claimQuery bundles parameters for queryClaimsTx.
type claimQuery struct {
	repoKeys        []string
	ftsExpr         string
	scope           string
	kind            string
	tier            string
	includeRejected bool
	afterSeq        int64
	ascOrder        bool
	limit           int
}

// queryClaimsTx executes a parameterized claim search (with optional FTS5 join).
func queryClaimsTx(ctx context.Context, tx *sql.Tx, q claimQuery) ([]Claim, error) {
	if len(q.repoKeys) == 0 {
		return []Claim{}, nil
	}
	sqlText, args := buildClaimQuerySQL(q)
	rows, err := tx.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claims := []Claim{}
	for rows.Next() {
		claim, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	return claims, rows.Err()
}

// buildClaimQuerySQL builds the SELECT statement and bound parameters for queryClaimsTx.
func buildClaimQuerySQL(q claimQuery) (string, []any) {
	var args []any
	var sb strings.Builder
	sb.WriteString(`SELECT c.seq, c.id, c.repo_key, r.name, c.group_name, c.scope, c.kind, c.tier, c.status,
		c.claim_text, c.author_label, c.room_id, c.submission_key, c.supersedes_id,
		c.contradicts_id, c.target_path, c.created, c.updated FROM `)
	if q.ftsExpr != "" {
		sb.WriteString(`claim_fts JOIN claim c ON c.seq = claim_fts.rowid JOIN repo r ON r.repo_key = c.repo_key WHERE claim_fts MATCH ? AND `)
		args = append(args, q.ftsExpr)
	} else {
		sb.WriteString(`claim c JOIN repo r ON r.repo_key = c.repo_key WHERE `)
	}
	placeholders, keyArgs := inPlaceholders(q.repoKeys)
	sb.WriteString(`c.repo_key IN (` + placeholders + `)`)
	args = append(args, keyArgs...)
	if !q.includeRejected {
		sb.WriteString(` AND c.tier != ?`)
		args = append(args, TierRejected)
	}
	if q.tier != "" {
		sb.WriteString(` AND c.tier = ?`)
		args = append(args, q.tier)
	}
	if q.kind != "" {
		sb.WriteString(` AND c.kind = ?`)
		args = append(args, q.kind)
	}
	if q.scope != "" {
		sb.WriteString(` AND c.scope LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(q.scope)+"%")
	}
	if q.afterSeq > 0 {
		sb.WriteString(` AND c.seq > ?`)
		args = append(args, q.afterSeq)
	}
	switch {
	case q.ftsExpr != "":
		sb.WriteString(` ORDER BY claim_fts.rank, c.seq DESC`)
	case q.ascOrder:
		sb.WriteString(` ORDER BY c.seq ASC`)
	default:
		sb.WriteString(` ORDER BY c.seq DESC`)
	}
	sb.WriteString(` LIMIT ?`)
	args = append(args, q.limit)
	return sb.String(), args
}

// attachEvidenceTx loads evidence rows for every claim in claims.
func attachEvidenceTx(ctx context.Context, tx *sql.Tx, claims []Claim) error {
	for i := range claims {
		ev, err := loadClaimEvidenceTx(ctx, tx, claims[i].ID)
		if err != nil {
			return err
		}
		claims[i].Evidence = ev
	}
	return nil
}

// loadClaimEvidenceTx fetches ordered evidence items for one claim.
func loadClaimEvidenceTx(ctx context.Context, tx *sql.Tx, claimID string) ([]Evidence, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT claim_id, ord, repo_key, rel_path, start_line, end_line, commit_sha,
		        excerpt, excerpt_sha256, file_size, file_mtime_ns
		 FROM claim_evidence WHERE claim_id = ? ORDER BY ord ASC`,
		claimID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Evidence{}
	for rows.Next() {
		var ev Evidence
		if err := rows.Scan(
			&ev.ClaimID, &ev.Ord, &ev.RepoKey, &ev.RelPath, &ev.StartLine, &ev.EndLine,
			&ev.CommitSHA, &ev.Excerpt, &ev.ExcerptSHA256, &ev.FileSize, &ev.FileMtimeNs,
		); err != nil {
			return nil, err
		}
		items = append(items, ev)
	}
	return items, rows.Err()
}

// loadClaimByIDTx fetches one claim and its evidence by claim ID.
func loadClaimByIDTx(ctx context.Context, tx *sql.Tx, claimID string) (Claim, bool, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT c.seq, c.id, c.repo_key, r.name, c.group_name, c.scope, c.kind, c.tier, c.status,
		        c.claim_text, c.author_label, c.room_id, c.submission_key, c.supersedes_id,
		        c.contradicts_id, c.target_path, c.created, c.updated
		 FROM claim c
		 JOIN repo r ON r.repo_key = c.repo_key
		 WHERE c.id = ?`,
		claimID,
	)
	claim, err := scanClaim(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, err
	}
	ev, err := loadClaimEvidenceTx(ctx, tx, claim.ID)
	if err != nil {
		return Claim{}, false, err
	}
	claim.Evidence = ev
	return claim, true, nil
}

// loadOpenGapsTx fetches open knowledge gaps targeting any of repoKeys.
func loadOpenGapsTx(ctx context.Context, tx *sql.Tx, repoKeys []string, limit int) ([]KnowledgeGap, error) {
	if len(repoKeys) == 0 {
		return []KnowledgeGap{}, nil
	}
	placeholders, args := inPlaceholders(repoKeys)
	queryArgs := append([]any{GapOpen}, args...)
	queryArgs = append(queryArgs, limit)
	rows, err := tx.QueryContext(ctx,
		`SELECT g.seq, g.id, g.target_repo_key, COALESCE(r.name, g.target_repo_key), g.group_name,
		        g.scope, g.question, g.status, g.resolved_by_claim_id, g.requester_room,
		        g.requester_label, g.submission_key, g.created, g.resolved_at
		 FROM knowledge_gap g
		 LEFT JOIN repo r ON r.repo_key = g.target_repo_key
		 WHERE g.status = ? AND g.target_repo_key IN (`+placeholders+`)
		 ORDER BY g.seq ASC LIMIT ?`,
		queryArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gaps := []KnowledgeGap{}
	for rows.Next() {
		gap, err := scanGap(rows)
		if err != nil {
			return nil, err
		}
		gaps = append(gaps, gap)
	}
	return gaps, rows.Err()
}

// loadGapBySubmissionTx checks for an existing gap matching the idempotency key.
func loadGapBySubmissionTx(ctx context.Context, tx *sql.Tx, targetRepoKey, requesterLabel, submissionKey string) (KnowledgeGap, bool, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT g.seq, g.id, g.target_repo_key, COALESCE(r.name, g.target_repo_key), g.group_name,
		        g.scope, g.question, g.status, g.resolved_by_claim_id, g.requester_room,
		        g.requester_label, g.submission_key, g.created, g.resolved_at
		 FROM knowledge_gap g
		 LEFT JOIN repo r ON r.repo_key = g.target_repo_key
		 WHERE g.target_repo_key = ? AND g.requester_label = ? AND g.submission_key = ?`,
		targetRepoKey, requesterLabel, submissionKey,
	)
	gap, err := scanGap(row)
	if errors.Is(err, sql.ErrNoRows) {
		return KnowledgeGap{}, false, nil
	}
	if err != nil {
		return KnowledgeGap{}, false, err
	}
	return gap, true, nil
}

// maxClaimSeqTx returns the highest claim sequence number across repoKeys.
func maxClaimSeqTx(ctx context.Context, tx *sql.Tx, repoKeys []string) (int64, error) {
	if len(repoKeys) == 0 {
		return 0, nil
	}
	placeholders, args := inPlaceholders(repoKeys)
	var latest sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT MAX(seq) FROM claim WHERE repo_key IN (`+placeholders+`)`,
		args...,
	).Scan(&latest)
	if err != nil || !latest.Valid {
		return 0, err
	}
	return latest.Int64, nil
}

// scanClaim decodes one claim row.
func scanClaim(scanner repoScanner) (Claim, error) {
	var c Claim
	err := scanner.Scan(
		&c.Seq, &c.ID, &c.RepoKey, &c.RepoName, &c.GroupName, &c.Scope, &c.Kind,
		&c.Tier, &c.Status, &c.ClaimText, &c.AuthorLabel, &c.RoomID, &c.SubmissionKey,
		&c.SupersedesID, &c.ContradictsID, &c.TargetPath, &c.Created, &c.Updated,
	)
	return c, err
}

// scanGap decodes one knowledge_gap row.
func scanGap(scanner repoScanner) (KnowledgeGap, error) {
	var g KnowledgeGap
	err := scanner.Scan(
		&g.Seq, &g.ID, &g.TargetRepoKey, &g.TargetRepoName, &g.GroupName, &g.Scope, &g.Question,
		&g.Status, &g.ResolvedByClaimID, &g.RequesterRoom, &g.RequesterLabel,
		&g.SubmissionKey, &g.Created, &g.ResolvedAt,
	)
	return g, err
}

// generateID creates a cryptographically random prefixed identifier such as "c_<16hex>".
func generateID(prefix string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

// clampLimit bounds limit to [1, maxVal] using defaultVal when limit <= 0.
func clampLimit(limit, defaultVal, maxVal int) int {
	if limit <= 0 {
		return defaultVal
	}
	if limit > maxVal {
		return maxVal
	}
	return limit
}

// extractRepoKeys collects RepoKey values from repos.
func extractRepoKeys(repos []Repo) []string {
	keys := make([]string, 0, len(repos))
	for _, repo := range repos {
		keys = append(keys, repo.RepoKey)
	}
	return keys
}

// indexReposByKey maps RepoKey to Repo.
func indexReposByKey(repos []Repo) map[string]Repo {
	byKey := make(map[string]Repo, len(repos))
	for _, repo := range repos {
		byKey[repo.RepoKey] = repo
	}
	return byKey
}

// sortActiveFirst partitions claims so non-stale claims precede stale ones while
// preserving relative ordering within each group.
func sortActiveFirst(claims []Claim) []Claim {
	ordered := make([]Claim, 0, len(claims))
	for _, claim := range claims {
		if claim.Status != StatusStale {
			ordered = append(ordered, claim)
		}
	}
	for _, claim := range claims {
		if claim.Status == StatusStale {
			ordered = append(ordered, claim)
		}
	}
	return ordered
}

// filterOutStale removes stale claims when the caller asked only for active/contested ones.
func filterOutStale(claims []Claim) []Claim {
	kept := make([]Claim, 0, len(claims))
	for _, claim := range claims {
		if claim.Status != StatusStale {
			kept = append(kept, claim)
		}
	}
	return kept
}

// filterClaimsByScopes keeps claims whose scope matches any prefix in scopes.
func filterClaimsByScopes(claims []Claim, scopes []string) []Claim {
	if len(scopes) == 0 {
		return claims
	}
	kept := make([]Claim, 0, len(claims))
	for _, claim := range claims {
		if matchesAnyScope(claim.Scope, scopes) {
			kept = append(kept, claim)
		}
	}
	return kept
}

// matchesAnyScope reports whether claimScope matches at least one requested scope filter.
func matchesAnyScope(claimScope string, scopes []string) bool {
	lowerClaim := strings.ToLower(claimScope)
	for _, scope := range scopes {
		trimmed := strings.ToLower(strings.TrimSpace(scope))
		if trimmed != "" && (strings.HasPrefix(lowerClaim, trimmed) || strings.Contains(lowerClaim, trimmed)) {
			return true
		}
	}
	return false
}
