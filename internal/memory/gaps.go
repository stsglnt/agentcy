package memory

import (
	"context"
	"database/sql"
	"errors"

	"github.com/witseko/agentcy/internal/store"
)

// gapSelectSQL selects knowledge gaps with the name and group of their target repo, ready
// for a WHERE clause. A target that is not registered reads its key as its name.
const gapSelectSQL = `SELECT g.seq, g.id, g.target_repo_key, COALESCE(r.name, g.target_repo_key),
	COALESCE(r.group_name, ''), g.scope, g.question, g.status, COALESCE(g.resolved_by_claim_id, ''),
	g.requester_room, g.requester_label, g.submission_key, g.created, g.resolved_at
	FROM knowledge_gap g
	LEFT JOIN repo r ON r.repo_key = g.target_repo_key`

// RequestKB searches the target repository first and idempotently opens a routable
// knowledge_gap when callers need verified information from another repository. The
// target is matched by repo key or name; an unknown target keeps the given text as key.
func (service *Service) RequestKB(ctx context.Context, req RequestKBRequest) (RequestKBResult, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return RequestKBResult{}, err
	}
	target, found, err := findGapTarget(ctx, kbStore, req.TargetRepo)
	if err != nil {
		return RequestKBResult{}, err
	}
	var searchScope []Repo
	if found {
		searchScope = []Repo{target}
	}
	searchRes, err := searchRepos(ctx, kbStore, searchScope, SearchKBRequest{
		Checkout: req.Checkout,
		Query:    req.Question,
		Scope:    req.Scope,
		Limit:    defaultSearchLimit,
		Now:      req.Now,
	})
	if err != nil {
		return RequestKBResult{}, err
	}
	requester := req.RequesterLabel
	if requester == "" {
		requester = defaultAuthorLabel
	}
	gap, idempotent, err := persistGap(ctx, kbStore, KnowledgeGap{
		TargetRepoKey:  target.RepoKey,
		TargetRepoName: target.Name,
		GroupName:      target.GroupName,
		Scope:          req.Scope,
		Question:       req.Question,
		Status:         GapOpen,
		RequesterRoom:  req.RequesterRoom,
		RequesterLabel: requester,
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

// findGapTarget returns the first registered repo whose key or name is targetRepo. When
// none matches, found is false and the returned Repo carries targetRepo as key and name.
func findGapTarget(ctx context.Context, kbStore *store.Store, targetRepo string) (Repo, bool, error) {
	target := Repo{RepoKey: targetRepo, Name: targetRepo}
	found := false
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		matches, err := findReposByNameOrKeyTx(ctx, tx, targetRepo)
		if err != nil || len(matches) == 0 {
			return err
		}
		target, found = matches[0], true
		return nil
	})
	return target, found, err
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
	row := tx.QueryRowContext(ctx,
		gapSelectSQL+` WHERE g.target_repo_key = ? AND g.requester_label = ? AND g.submission_key = ?`,
		gap.TargetRepoKey, gap.RequesterLabel, gap.SubmissionKey,
	)
	existing, err := scanGap(row)
	if errors.Is(err, sql.ErrNoRows) {
		return KnowledgeGap{}, false, nil
	}
	if err != nil {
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
			id, target_repo_key, scope, question, status,
			requester_room, requester_label, submission_key, created, resolved_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		gap.ID, gap.TargetRepoKey, gap.Scope, gap.Question, gap.Status,
		gap.RequesterRoom, gap.RequesterLabel, gap.SubmissionKey, gap.Created,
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
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return validationErrorf(ErrNotFound, "Knowledge gap %q not found", gapID)
	}
	return nil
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
		gapSelectSQL+` WHERE g.status = ? AND g.target_repo_key IN (`+placeholders+`)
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

// scanGap decodes one row selected with gapSelectSQL.
func scanGap(scanner repoScanner) (KnowledgeGap, error) {
	var g KnowledgeGap
	err := scanner.Scan(
		&g.Seq, &g.ID, &g.TargetRepoKey, &g.TargetRepoName, &g.GroupName, &g.Scope, &g.Question,
		&g.Status, &g.ResolvedByClaimID, &g.RequesterRoom, &g.RequesterLabel,
		&g.SubmissionKey, &g.Created, &g.ResolvedAt,
	)
	return g, err
}
