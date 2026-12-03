package memory

import (
	"context"
	"database/sql"
)

// DeltasSince returns the claims with seq > afterSeq, oldest first and at most
// maxDeltaClaims, plus the open knowledge gaps of the repositories that repoKey
// federates with. LatestSeq is the cursor to pass on the next call.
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
		claims, err := queryClaimsTx(ctx, tx, claimQuery{
			repoKeys: repoKeys,
			afterSeq: afterSeq,
			ascOrder: true,
			limit:    maxDeltaClaims,
		})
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
		if len(claims) > 0 {
			delta.LatestSeq = claims[len(claims)-1].Seq
		}
		return nil
	})
	return delta, err
}
