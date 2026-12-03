package conversation

// This file finds the store of a request from its credential, so a credential works
// whatever workspace key the caller sends.

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// credentialKind names the secret that a request authenticates with.
type credentialKind int

const (
	// noCredential marks a request that is not routed, such as create.
	noCredential credentialKind = iota
	participantToken
	mcpTaskID
	invitationCode
	// conversationID routes an operator request or a closed-history read by the
	// conversation it names. An ID is 96 random bits, so it names one store.
	conversationID
)

// existsQueries holds one indexed existence query per routed credential kind. Each takes
// the lookup value of the credential (lookupValue) once per placeholder.
var existsQueries = map[credentialKind]string{
	participantToken: `SELECT 1 FROM participant WHERE participant.token_hash = ?`,
	mcpTaskID:        `SELECT 1 FROM assignment WHERE assignment.mcp_task_hash = ?`,
	conversationID:   `SELECT 1 FROM conversation WHERE conversation.id = ?`,
	invitationCode: `SELECT 1 FROM participant WHERE participant.invite_hash = ? ` +
		`UNION ALL SELECT 1 FROM conversation WHERE conversation.open_invite_hash = ?`,
}

// storeKey returns the key of the store that a member request runs in: the store that
// holds its credential, else the caller's key hint. The key is also the room identity,
// the ledger key and the fresh-run wake key, so the caller passes it to every later step
// of the request.
func (handler *Handler) storeKey(ctx context.Context, meta memberMeta) string {
	if meta.credential == noCredential {
		return meta.hint
	}
	return handler.locate(ctx, meta.credential, meta.secret, meta.hint)
}

// locate returns the key of the store that holds a credential: a cached key, then the
// hint, then the other stores in key order. Without a hit it returns the hint, so the
// request fails there with the same error as a credential unknown everywhere. A store
// that fails to open or to answer is skipped and logged.
func (handler *Handler) locate(ctx context.Context, kind credentialKind, secret, hint string) string {
	secretDigest := digest(secret)
	cacheKey := routeKey{kind: kind, digest: secretDigest}
	if key, hit := handler.routes.get(cacheKey); hit && handler.stores.Exists(key) {
		return key
	}
	for _, key := range handler.candidateKeys(kind, secret, hint) {
		if handler.storeHolds(ctx, key, kind, lookupValue(kind, secret, secretDigest)) {
			if kind != invitationCode {
				handler.routes.put(cacheKey, key)
			}
			return key
		}
	}
	return hint
}

// candidateKeys lists the stores that may hold a credential, the hint first when it has a
// store. A join code names its store in its tag, so only keys whose tag matches count.
func (handler *Handler) candidateKeys(kind credentialKind, secret, hint string) []string {
	keys, err := handler.stores.WorkspaceKeys()
	if err != nil {
		handler.logger.Printf("credential lookup could not list the stores: %v", err)
		keys = nil
	}
	candidates := make([]string, 0, len(keys)+1)
	if handler.stores.Exists(hint) {
		candidates = append(candidates, hint)
	}
	for _, key := range keys {
		if key != hint {
			candidates = append(candidates, key)
		}
	}
	if kind != invitationCode {
		return candidates
	}
	tagged := candidates[:0]
	for _, key := range candidates {
		if codeTagMatches(secret, key) {
			tagged = append(tagged, key)
		}
	}
	return tagged
}

// lookupValue returns what the stores hold for a credential: the conversation ID itself,
// which is not a secret, or the digest of a secret.
func lookupValue(kind credentialKind, secret, secretDigest string) string {
	if kind == conversationID {
		return secret
	}
	return secretDigest
}

// storeHolds reports whether the existing store of key holds a credential's lookup value.
func (handler *Handler) storeHolds(ctx context.Context, key string, kind credentialKind, lookup string) bool {
	workspaceStore, err := handler.stores.Open(ctx, key)
	if err != nil {
		handler.logger.Printf("credential lookup skipped store %s: %v", key, err)
		return false
	}
	query := existsQueries[kind]
	arguments := []any{lookup}
	if kind == invitationCode {
		arguments = append(arguments, lookup)
	}
	found := false
	err = workspaceStore.Read(ctx, func(tx *sql.Tx) error {
		var one int
		scanErr := tx.QueryRowContext(ctx, query+" LIMIT 1", arguments...).Scan(&one)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		found = scanErr == nil
		return scanErr
	})
	if err != nil {
		handler.logger.Printf("credential lookup skipped store %s: %v", key, err)
		return false
	}
	return found
}

// routeCacheLimit bounds the remembered credential routes.
const routeCacheLimit = 4096

// routeKey names one credential by its kind and digest, so the cache keeps no secret.
type routeKey struct {
	kind   credentialKind
	digest string
}

// routeCache remembers which store holds a credential digest, so later requests skip the
// scan. A credential never moves between stores, so an entry can only go stale when its
// credential is revoked or its store is deleted: the request then fails authentication in
// that store, and a deleted store is scanned again. It is safe for concurrent use.
type routeCache struct {
	mutex   sync.Mutex
	entries map[routeKey]string
}

// newRouteCache returns an empty route cache.
func newRouteCache() *routeCache {
	return &routeCache{entries: map[routeKey]string{}}
}

// get returns the store key of a credential, if remembered.
func (cache *routeCache) get(key routeKey) (string, bool) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	workspace, hit := cache.entries[key]
	return workspace, hit
}

// put remembers the store key of a credential. A full cache drops one arbitrary entry
// first.
func (cache *routeCache) put(key routeKey, workspace string) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if _, present := cache.entries[key]; !present && len(cache.entries) >= routeCacheLimit {
		for dropped := range cache.entries {
			delete(cache.entries, dropped)
			break
		}
	}
	cache.entries[key] = workspace
}
