package memory

import (
	"context"
	"database/sql"
	"strings"

	"github.com/witseko/agentcy/internal/store"
)

// SearchKB searches claims and enrolled Markdown sections across federated repositories,
// refreshing changed Markdown files on demand and lazily verifying Tier 1 claim freshness
// against disk before returning results.
func (service *Service) SearchKB(ctx context.Context, req SearchKBRequest) (SearchKBResult, error) {
	kbStore, err := service.knowledgeStore(ctx)
	if err != nil {
		return SearchKBResult{}, err
	}
	var repos []Repo
	err = kbStore.Read(ctx, func(tx *sql.Tx) error {
		var err error
		repos, err = searchScopeReposTx(ctx, tx, req.RepoKey, req.Repo, req.Group)
		return err
	})
	if err != nil {
		return SearchKBResult{}, err
	}
	return searchRepos(ctx, kbStore, repos, req)
}

// searchScopeReposTx returns the repositories one search or listing covers. repoFilter
// selects the repos matching it by key or name. Otherwise groupFilter selects that group
// plus the caller. With neither filter the caller's federation applies.
func searchScopeReposTx(ctx context.Context, tx *sql.Tx, callerKey, repoFilter, groupFilter string) ([]Repo, error) {
	repoFilter = strings.TrimSpace(repoFilter)
	groupFilter = strings.TrimSpace(groupFilter)
	if repoFilter != "" {
		return findReposByNameOrKeyTx(ctx, tx, repoFilter)
	}
	if groupFilter == "" {
		return federatedReposTx(ctx, tx, callerKey)
	}
	repos, err := findReposByGroupTx(ctx, tx, groupFilter)
	if err != nil {
		return nil, err
	}
	caller, found, err := loadRepoTx(ctx, tx, callerKey)
	if err != nil {
		return nil, err
	}
	if found && !containsRepoKey(repos, caller.RepoKey) {
		repos = append(repos, caller)
	}
	return repos, nil
}

// containsRepoKey reports whether repos already includes repoKey.
func containsRepoKey(repos []Repo, repoKey string) bool {
	for _, repo := range repos {
		if repo.RepoKey == repoKey {
			return true
		}
	}
	return false
}

// searchRepos runs the search of req over repos: it refreshes their Markdown indexes,
// queries claims, sections, and gaps, and marks claims whose evidence changed as stale.
func searchRepos(ctx context.Context, kbStore *store.Store, repos []Repo, req SearchKBRequest) (SearchKBResult, error) {
	if len(repos) == 0 {
		return SearchKBResult{Claims: []Claim{}, MarkdownHits: []MarkdownHit{}, OpenGaps: []KnowledgeGap{}}, nil
	}
	for i, repo := range repos {
		if repo.RepoKey == req.Checkout.RepoKey {
			repos[i] = req.Checkout
			repo = req.Checkout
		}
		if err := refreshMarkdownIndex(ctx, kbStore, repo, req.Now); err != nil {
			return SearchKBResult{}, err
		}
	}
	result, err := executeSearchRead(ctx, kbStore, repos, req)
	if err != nil {
		return SearchKBResult{}, err
	}
	if err := refreshClaimsFreshness(ctx, kbStore, result.Claims, req.Now); err != nil {
		return SearchKBResult{}, err
	}
	result.Claims = sortActiveFirst(result.Claims)
	return result, nil
}

// executeSearchRead runs the FTS5 claim, Markdown, and gap queries in one read snapshot.
func executeSearchRead(ctx context.Context, kbStore *store.Store, repos []Repo, req SearchKBRequest) (SearchKBResult, error) {
	repoKeys := extractRepoKeys(repos)
	expr := ftsMatchExpression(req.Query)
	limit := clampLimit(req.Limit, defaultSearchLimit, maxSearchLimit)
	scope := strings.TrimSpace(req.Scope)
	var result SearchKBResult
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		claims, err := queryClaimsTx(ctx, tx, claimQuery{
			repoKeys: repoKeys,
			ftsExpr:  expr,
			scope:    scope,
			kind:     req.Kind,
			afterSeq: req.AfterSeq,
			limit:    limit,
		})
		if err != nil {
			return err
		}
		if err := attachEvidenceTx(ctx, tx, claims); err != nil {
			return err
		}
		mdHits, err := searchMarkdownFTSTx(ctx, tx, expr, repos, scope, limit)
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
		result = SearchKBResult{Claims: claims, MarkdownHits: mdHits, OpenGaps: gaps, LatestSeq: latestSeq}
		return nil
	})
	return result, err
}

// sortActiveFirst partitions claims so non-stale claims precede stale ones while
// preserving relative ordering within each group.
func sortActiveFirst(claims []Claim) []Claim {
	ordered := filterOutStale(claims)
	for _, claim := range claims {
		if claim.Status == StatusStale {
			ordered = append(ordered, claim)
		}
	}
	return ordered
}
