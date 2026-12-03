package memory

import (
	"context"
	"sync"

	"github.com/witseko/agentcy/internal/store"
)

// Service runs the cross-repository knowledge base operations on the knowledge store of
// one store.Registry and serializes Tier 2 Markdown publications per repository without
// global state.
type Service struct {
	registry *store.Registry
	env      []string

	locksMu   sync.Mutex
	repoLocks map[string]*sync.Mutex
}

// NewService creates a Service backed by registry.OpenKnowledge. env supplies the
// environment for git HEAD lookups (defaults to os.Environ when nil).
func NewService(registry *store.Registry, env []string) *Service {
	return &Service{
		registry:  registry,
		env:       env,
		repoLocks: map[string]*sync.Mutex{},
	}
}

// knowledgeStore opens (or returns the cached) knowledge.sqlite3 store. Every operation
// gets its store here.
func (service *Service) knowledgeStore(ctx context.Context) (*store.Store, error) {
	return service.registry.OpenKnowledge(ctx)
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
