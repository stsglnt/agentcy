package memory

import (
	"context"
	"database/sql"
)

// DeltasSince returns current snapshots of changed claims in change order, plus open
// knowledge gaps of the caller's federation. LatestSeq is the next delta cursor.
func (service *Service) DeltasSince(ctx context.Context, repoKey string, afterSeq int64) (KBDelta, error) {
	delta := KBDelta{Claims: []Claim{}, OpenGaps: []KnowledgeGap{}, LatestSeq: afterSeq}
	if repoKey == "" {
		return delta, nil
	}
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return KBDelta{}, err
	}
	err = kbStore.Read(ctx, func(tx *sql.Tx) error {
		repos, err := federatedReposTx(ctx, tx, repoKey)
		if err != nil || len(repos) == 0 {
			return err
		}
		repoKeys := extractRepoKeys(repos)
		claims, latest, err := changedClaimsTx(ctx, tx, repoKeys, afterSeq)
		if err != nil {
			return err
		}
		if err := attachEvidenceTx(ctx, tx, claims); err != nil {
			return err
		}
		gaps, err := loadOpenGapsTx(ctx, tx, repoKeys, maxDeltaGaps)
		if err != nil {
			return err
		}
		delta.Claims = claims
		delta.OpenGaps = gaps
		delta.LatestSeq = latest
		return nil
	})
	return delta, err
}

// changedClaimsTx pages by the latest change per claim, including rejections so
// consumers can retire claims they already received.
func changedClaimsTx(ctx context.Context, tx *sql.Tx, repoKeys []string, afterSeq int64) ([]Claim, int64, error) {
	placeholders, repoArgs := inPlaceholders(repoKeys)
	args := append([]any{afterSeq}, repoArgs...)
	args = append(args, maxDeltaClaims)
	rows, err := tx.QueryContext(ctx, claimColumnsSQL+`, change.seq
		FROM claim_change change JOIN claim c ON c.id = change.claim_id
		JOIN repo r ON r.repo_key = c.repo_key
		WHERE change.seq > ? AND c.repo_key IN (`+placeholders+`)
		ORDER BY change.seq LIMIT ?`, args...)
	if err != nil {
		return nil, afterSeq, err
	}
	defer rows.Close()
	claims := []Claim{}
	latest := afterSeq
	for rows.Next() {
		claim, err := scanClaim(rows, &latest)
		if err != nil {
			return nil, afterSeq, err
		}
		claims = append(claims, claim)
	}
	return claims, latest, rows.Err()
}
