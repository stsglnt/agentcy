package memory

import (
	"context"
	"database/sql"
	"strings"
)

// ListKB returns the operator-facing view of a repository's federated knowledge base,
// lazily refreshing claim freshness before filtering by tier and staleness.
func (service *Service) ListKB(ctx context.Context, req ListKBRequest) (ListKBResult, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return ListKBResult{}, err
	}
	result := ListKBResult{Repos: []Repo{}, Claims: []Claim{}, Gaps: []KnowledgeGap{}}
	err = kbStore.Read(ctx, func(tx *sql.Tx) error {
		return readListKBTx(ctx, tx, req, &result)
	})
	if err != nil {
		return ListKBResult{}, err
	}
	if err := refreshClaimsFreshness(ctx, kbStore, result.Claims, req.Now); err != nil {
		return ListKBResult{}, err
	}
	if !req.IncludeStale {
		result.Claims = filterOutStale(result.Claims)
	}
	return result, nil
}

// readListKBTx populates a ListKBResult inside a single read snapshot.
func readListKBTx(ctx context.Context, tx *sql.Tx, req ListKBRequest, result *ListKBResult) error {
	caller, _, err := loadRepoTx(ctx, tx, req.RepoKey)
	if err != nil {
		return err
	}
	if req.Checkout.RepoKey == caller.RepoKey && req.Checkout.RootPath != "" {
		caller = req.Checkout
	}
	result.Repo = caller
	result.GroupName = strings.TrimSpace(req.Group)
	if result.GroupName == "" {
		result.GroupName = caller.GroupName
	}
	repos, err := searchScopeReposTx(ctx, tx, req.RepoKey, "", req.Group)
	if err != nil || len(repos) == 0 {
		return err
	}
	result.Repos = repos
	return populateListKBEntriesTx(ctx, tx, extractRepoKeys(repos), req.Tier, result)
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
