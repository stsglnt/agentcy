package conversation

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/fresh"
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/store"
	"github.com/witseko/agentcy/internal/tokens"
	"github.com/witseko/agentcy/internal/wire"
)

// Handler implements core.Handler: it opens the workspace stores and runs each request
// in one transaction. Between requests it keeps only caches: the settings files, the
// workspace keys, the store of each recent credential (routeCache), and the derived task and activity state of recent rooms (roomCache),
// which every use checks against the store. It is safe for concurrent use.
type Handler struct {
	stores        *store.Registry
	book          *usageBook
	plugins       *fresh.SettingsFile
	workspaceKeys *paths.WorkspaceKeyCache
	freshRuns     FreshRuns
	rooms         *roomCache
	routes        *routeCache
	logger        *log.Logger
	// files keeps the shared files; nil when the process opened none.
	files *files.Store
	// version is the release version, which names the exporter in exported bundles.
	version string
}

// FreshRuns is the fresh-run worker as the rules see it. *fresh.Worker implements it.
type FreshRuns interface {
	// Ready reports whether the worker has reconciled earlier runs and takes launches.
	Ready() bool
	// Dispatch hands a committed launch with its join code to the worker.
	Dispatch(job fresh.Dispatch)
	// Wake tells the worker that a write to the workspace may have stopped a run.
	Wake(workspace string)
}

// Shared holds the process-wide resources that the handler, the assignment store and
// the fresh-run worker use together: one store registry and one loader per settings
// file, so every part sees the same open stores and cached settings.
type Shared struct {
	// Stores opens the workspace stores and the token ledger.
	Stores *store.Registry
	// Tokens loads tokens.json.
	Tokens *tokens.SettingsFile
	// Plugins loads plugins.json.
	Plugins *fresh.SettingsFile
	// Files keeps the shared files. The daemon opens it once; without it share_file,
	// read_file and operator_file are refused.
	Files *files.Store
	// Logger receives the warnings that Python logs.
	Logger *log.Logger
	// Version is the release version of the running binary, empty when unknown.
	Version string
}

// NewShared returns the shared resources of the checked data directory dataDir. The
// caller closes Stores at shutdown.
func NewShared(dataDir string, logger *log.Logger) Shared {
	return Shared{
		Stores:  store.NewRegistry(dataDir),
		Tokens:  tokens.NewSettingsFile(dataDir),
		Plugins: fresh.NewSettingsFile(dataDir),
		Logger:  logger,
	}
}

// newUsageBook returns the usage book on the shared ledger and tokens.json loader.
func (shared Shared) newUsageBook() *usageBook {
	return &usageBook{stores: shared.Stores, settings: shared.Tokens, logger: shared.Logger}
}

// NewHandler returns the handler on the shared resources. environment is the process
// environment in os.Environ form, used to find Git for workspace keys. freshRuns is the
// fresh-run worker; with nil every launch is refused as not ready.
func NewHandler(shared Shared, environment []string, freshRuns FreshRuns) *Handler {
	return &Handler{
		stores:        shared.Stores,
		book:          shared.newUsageBook(),
		plugins:       shared.Plugins,
		workspaceKeys: paths.NewWorkspaceKeyCache(environment, nil),
		freshRuns:     freshRuns,
		rooms:         newRoomCache(),
		routes:        newRouteCache(),
		logger:        shared.Logger,
		files:         shared.Files,
		version:       shared.Version,
	}
}

// The handler must satisfy the daemon's interface.
var _ core.Handler = (*Handler)(nil)

// unsupportedStoreHelp is the core.log line for a store at another schema version. The
// client gets only the former Python core's message, store.ErrUnsupportedVersion, so the
// step that fixes the store goes to the log, where the user looks after a failed call.
// Older versions kept their stores outside the stores directory, so a store there at
// another version was written by a newer agentcy.
const unsupportedStoreHelp = "%s in stores/%s.sqlite3: this core opens only schema version %d. " +
	"A newer agentcy wrote the store: upgrade agentcy."

// openStore opens the store of a workspace key. A store at another schema version is
// refused with store.ErrUnsupportedVersion as the client's message, and logged with the
// steps that fix it.
func (handler *Handler) openStore(ctx context.Context, workspace string) (*store.Store, error) {
	workspaceStore, err := handler.stores.Open(ctx, workspace)
	if errors.Is(err, store.ErrUnsupportedVersion) {
		handler.logger.Printf(unsupportedStoreHelp, store.ErrUnsupportedVersion, workspace, store.SchemaVersion)
		return nil, reject(store.ErrUnsupportedVersion.Error())
	}
	return workspaceStore, err
}

type workspaceContextKey struct{}

// withWorkspace attaches the workspace key to ctx so status queries can resolve room
// presence from the daemon hub.
func withWorkspace(ctx context.Context, workspace string) context.Context {
	return context.WithValue(ctx, workspaceContextKey{}, workspace)
}

// workspaceFromContext returns the workspace key attached to ctx, or "".
func workspaceFromContext(ctx context.Context) string {
	workspace, _ := ctx.Value(workspaceContextKey{}).(string)
	return workspace
}

// writeResult runs work in a write transaction of a workspace store, creating the store
// when it is missing, as Python's transaction() does.
func (handler *Handler) writeResult(ctx context.Context, workspace string, work func(ctx context.Context, tx *sql.Tx) (wire.Value, error)) (wire.Value, error) {
	workspaceStore, err := handler.openStore(ctx, workspace)
	if err != nil {
		return wire.Value{}, err
	}
	ctx = withWorkspace(ctx, workspace)
	ctx, rooms := withRoomCache(ctx, handler.rooms, workspaceStore.Path())
	ctx, syncs := withLedgerSync(ctx)
	var result wire.Value
	err = workspaceStore.Write(ctx, func(tx *sql.Tx) error {
		var workErr error
		result, workErr = work(ctx, tx)
		return workErr
	})
	if err != nil {
		return wire.Value{}, err
	}
	rooms.publish()
	if err := syncs.flush(ctx, handler.book); err != nil {
		return wire.Value{}, err
	}
	return result, nil
}

// readResult runs work in a read transaction of a workspace store that exists.
func (handler *Handler) readResult(ctx context.Context, workspace string, work func(ctx context.Context, tx *sql.Tx) (wire.Value, error)) (wire.Value, error) {
	workspaceStore, err := handler.openStore(ctx, workspace)
	if err != nil {
		return wire.Value{}, err
	}
	ctx = withWorkspace(ctx, workspace)
	ctx, rooms := withRoomCache(ctx, handler.rooms, workspaceStore.Path())
	var result wire.Value
	err = workspaceStore.Read(ctx, func(tx *sql.Tx) error {
		var workErr error
		result, workErr = work(ctx, tx)
		return workErr
	})
	if err == nil {
		rooms.publish()
	}
	return result, err
}

// OpenWait authenticates the token of a waiting read and returns its room and sealed
// round deadline (the first transaction of wait_for_read). The room names the store that
// holds the token; the daemon passes it to ReadPage, RecordDelivery and FinishListen.
func (handler *Handler) OpenWait(ctx context.Context, request *wire.Read, now time.Time) (core.WaitStart, error) {
	workspace := handler.storeKey(ctx, describeMemberRequest(request))
	var member *participant
	_, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		var authErr error
		member, authErr = authenticate(ctx, tx, request.Token)
		return wire.Value{}, authErr
	})
	if err != nil {
		return core.WaitStart{}, err
	}
	start := core.WaitStart{
		Room:     core.Room{Workspace: workspace, Conversation: member.Room},
		MemberID: member.ID,
	}
	if member.RoundDeadline.Valid {
		deadline := member.RoundDeadline.Int64
		start.RoundDeadline = &deadline
	}
	return start, nil
}

// ReadPage refreshes the participant and loads one page in the store of the room that
// OpenWait returned, without recording usage (read_page in concurrency.py). The filter
// describes the reader as it read the page.
func (handler *Handler) ReadPage(ctx context.Context, room core.Room, request *wire.Read, now time.Time) (core.WaitPage, error) {
	var waitPage core.WaitPage
	_, err := handler.writeResult(ctx, room.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, err := refreshParticipant(ctx, tx, request.Token, true, now.Unix())
		if err != nil {
			return wire.Value{}, err
		}
		page, _, err := readPage(ctx, tx, member, request.After, now.Unix())
		if err != nil {
			return wire.Value{}, err
		}
		waitPage = page
		return page.Page, nil
	})
	if err != nil {
		return core.WaitPage{}, err
	}
	return waitPage, nil
}

// RecordDelivery records the estimated input tokens of a page that a waiting read
// delivers, in the store of the room that OpenWait returned (_record_delivered_usage in
// concurrency.py).
func (handler *Handler) RecordDelivery(ctx context.Context, room core.Room, request *wire.Read, page wire.Value, now time.Time) error {
	_, err := handler.writeResult(ctx, room.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		scope := writeScope{tx: tx, book: handler.book, workspace: room.Workspace, now: now.Unix()}
		return wire.Value{}, handler.recordDelivery(ctx, scope, request, page)
	})
	return err
}

// recordDelivery records the estimated input tokens of a delivered page in scope's store.
func (handler *Handler) recordDelivery(ctx context.Context, scope writeScope, request *wire.Read, page wire.Value) error {
	messages, _ := page.Get("messages")
	bodies := make([]string, 0, len(messages.Items))
	for _, message := range messages.Items {
		body, _ := message.Get("body")
		bodies = append(bodies, body.StringOf())
	}
	brief, _ := page.Get("brief")
	member, err := authenticate(ctx, scope.tx, request.Token)
	if err != nil {
		return err
	}
	return recordReadUsage(ctx, scope, member, bodies, brief.StringOf())
}

// FinishListen records the delivery of a listen's page, when deliver is true, and
// returns the caller's status, in the store of the room that OpenWait returned. When
// deliver is true, the delivery write commits and flushes the token ledger before reading
// status so model_tokens_used and token_balance reflect the delivered page.
func (handler *Handler) FinishListen(ctx context.Context, room core.Room, request *wire.Read, page wire.Value, deliver bool, now time.Time) (wire.Value, error) {
	unix := now.Unix()
	if !deliver {
		return handler.writeResult(ctx, room.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			member, err := refreshParticipant(ctx, tx, request.Token, true, unix)
			if err != nil {
				return wire.Value{}, err
			}
			current, err := status(ctx, tx, handler.book, member, unix)
			return current.value, err
		})
	}
	if _, err := handler.writeResult(ctx, room.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		scope := writeScope{tx: tx, book: handler.book, workspace: room.Workspace, now: unix}
		if err := handler.recordDelivery(ctx, scope, request, page); err != nil {
			return wire.Value{}, err
		}
		_, err := refreshParticipant(ctx, tx, request.Token, true, unix)
		return wire.Value{}, err
	}); err != nil {
		return wire.Value{}, err
	}
	return handler.readResult(ctx, room.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, err := authenticate(ctx, tx, request.Token)
		if err != nil {
			return wire.Value{}, err
		}
		current, err := status(ctx, tx, handler.book, member, unix)
		return current.value, err
	})
}

// HasActiveWork reports whether any workspace store has an open conversation or a
// pending assignment (Core.handle_timeout in core.py).
func (handler *Handler) HasActiveWork(ctx context.Context, now time.Time) (bool, error) {
	keys, err := handler.stores.WorkspaceKeys()
	if err != nil {
		return false, err
	}
	for _, key := range keys {
		active := false
		_, err := handler.readResult(ctx, key, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			pending, err := hasPendingAssignment(ctx, tx)
			if err != nil || pending {
				active = pending
				return wire.Value{}, err
			}
			active, err = hasOpenConversation(ctx, tx)
			return wire.Value{}, err
		})
		if err != nil || active {
			return active, err
		}
	}
	return false, nil
}
