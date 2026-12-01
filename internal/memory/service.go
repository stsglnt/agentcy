package memory

import (
	"context"
	"database/sql"
	"strings"
	"sync"

	"github.com/witseko/agentcy/internal/store"
)

// Service coordinates cross-repository knowledge base operations on one store.Registry
// and serializes Tier 2 Markdown publications per repository without global state.
type Service struct {
	openStore func(ctx context.Context) (*store.Store, error)
	env       []string

	locksMu   sync.Mutex
	repoLocks map[string]*sync.Mutex
}

// NewService creates a Service backed by registry.OpenKnowledge. env supplies the
// environment for git HEAD lookups (defaults to os.Environ when nil).
func NewService(registry *store.Registry, env []string) *Service {
	return &Service{
		openStore: registry.OpenKnowledge,
		env:       env,
		repoLocks: map[string]*sync.Mutex{},
	}
}

// NewServiceWithStore creates a Service backed directly by an already-open knowledge store.
func NewServiceWithStore(kbStore *store.Store, env []string) *Service {
	return &Service{
		openStore: func(context.Context) (*store.Store, error) { return kbStore, nil },
		env:       env,
		repoLocks: map[string]*sync.Mutex{},
	}
}

// lockRepo returns a per-repository mutex to serialize Markdown publication cycles.
func (service *Service) lockRepo(repoKey string) *sync.Mutex {
	service.locksMu.Lock()
	defer service.locksMu.Unlock()
	mu, ok := service.repoLocks[repoKey]
	if !ok {
		mu = &sync.Mutex{}
		service.repoLocks[repoKey] = mu
	}
	return mu
}

// EnrollRepo enrolls or refreshes one repository checkout in knowledge.sqlite3.
func (service *Service) EnrollRepo(ctx context.Context, repoKey, rootPath string, now int64) (Repo, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return Repo{}, err
	}
	return EnrollRepo(ctx, kbStore, repoKey, rootPath, now)
}

// SetRepoGroup assigns a repository to a cross-repo federation group.
func (service *Service) SetRepoGroup(ctx context.Context, repoKey, rootPath, groupName string, now int64) (Repo, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return Repo{}, err
	}
	return SetRepoGroup(ctx, kbStore, repoKey, rootPath, groupName, now)
}

// RecordFinding verifies evidence and persists a Tier 1 or pending Tier 2 claim.
func (service *Service) RecordFinding(ctx context.Context, req RecordFindingRequest) (RecordFindingResult, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return RecordFindingResult{}, err
	}
	if req.Env == nil {
		req.Env = service.env
	}
	return RecordFinding(ctx, kbStore, req)
}

// SearchKB searches claims and enrolled Markdown across federated repositories.
func (service *Service) SearchKB(ctx context.Context, req SearchKBRequest) (SearchKBResult, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return SearchKBResult{}, err
	}
	return SearchKB(ctx, kbStore, req)
}

// RequestKB searches a target repository and opens an idempotent knowledge_gap.
func (service *Service) RequestKB(ctx context.Context, req RequestKBRequest) (RequestKBResult, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return RequestKBResult{}, err
	}
	return RequestKB(ctx, kbStore, req)
}

// DeltasSince returns incremental claims and open gaps for piggybacking onto isolated reads.
func (service *Service) DeltasSince(ctx context.Context, groupOrRepo string, scopes []string, afterSeq int64) (KBDelta, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return KBDelta{}, err
	}
	return DeltasSince(ctx, kbStore, groupOrRepo, scopes, afterSeq)
}

// ListKB returns the operator view of a repository's federated knowledge base.
func (service *Service) ListKB(ctx context.Context, req ListKBRequest) (ListKBResult, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return ListKBResult{}, err
	}
	return ListKB(ctx, kbStore, req)
}

// ApproveClaim serializes publication per repository and writes the approved claim to Markdown.
func (service *Service) ApproveClaim(ctx context.Context, req ApproveClaimRequest) (ApproveClaimResult, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	lockKey := service.resolveApproveLockKey(ctx, kbStore, req)
	mu := service.lockRepo(lockKey)
	mu.Lock()
	defer mu.Unlock()
	return ApproveClaim(ctx, kbStore, req)
}

// resolveApproveLockKey resolves the claim's owning repo_key so concurrent approvals for
// the same repository always serialize on one mutex.
func (service *Service) resolveApproveLockKey(ctx context.Context, kbStore *store.Store, req ApproveClaimRequest) string {
	var claimRepo string
	_ = kbStore.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT repo_key FROM claim WHERE id = ?`,
			strings.TrimSpace(req.ClaimID),
		).Scan(&claimRepo)
	})
	if claimRepo != "" {
		return claimRepo
	}
	if req.RepoKey != "" {
		return req.RepoKey
	}
	return strings.TrimSpace(req.ClaimID)
}

// RejectClaim marks a claim as rejected without modifying Markdown files.
func (service *Service) RejectClaim(ctx context.Context, claimID string, now int64) (Claim, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return Claim{}, err
	}
	return RejectClaim(ctx, kbStore, claimID, now)
}

// RecoverPublications serializes per repository and replays pending journal entries.
func (service *Service) RecoverPublications(ctx context.Context, repoKey, rootPath string, now int64) (RecoveryReport, error) {
	kbStore, err := service.openStore(ctx)
	if err != nil {
		return RecoveryReport{}, err
	}
	mu := service.lockRepo(repoKey)
	mu.Lock()
	defer mu.Unlock()
	return RecoverPublications(ctx, kbStore, repoKey, rootPath, now)
}
