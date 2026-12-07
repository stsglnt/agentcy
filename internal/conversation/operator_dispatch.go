package conversation

import (
	"context"
	"database/sql"
	"path/filepath"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// Operator applies one operator request whose key the daemon accepted (Core.operate in
// core.py after its key check). Like Member, a write that wakes a room also wakes the
// fresh-run worker for that workspace.
func (handler *Handler) Operator(ctx context.Context, request wire.OperatorRequest, now time.Time) (core.Outcome, error) {
	outcome, err := handler.operator(ctx, request, now)
	if err == nil {
		if _, closed := request.(*wire.OperatorClose); closed {
			handler.unlinkRemovedFiles(ctx, outcome.Notify)
		}
		for _, room := range outcome.Notify {
			handler.wakeFreshRuns(room.Workspace)
		}
	}
	return outcome, err
}

// operatorMeta holds the target directory, optional conversation, read-only flag,
// room-notification flag, and all-stores flag for one operator request.
type operatorMeta struct {
	directory    string
	conversation string
	readOnly     bool
	notifiesRoom bool
	allStores    bool
}

// describeOperatorRequest extracts routing metadata for one operator request in a single
// switch.
func describeOperatorRequest(request wire.OperatorRequest) operatorMeta {
	switch typed := request.(type) {
	case *wire.OperatorList:
		return operatorMeta{directory: typed.Directory, readOnly: true, allStores: typed.All}
	case *wire.OperatorSearch:
		return operatorMeta{directory: typed.Directory, readOnly: true, allStores: typed.All}
	case *wire.OperatorCreate:
		return operatorMeta{directory: typed.Directory}
	case *wire.OperatorShow:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, readOnly: true}
	case *wire.OperatorTasks:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, readOnly: true}
	case *wire.OperatorExport:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, readOnly: true}
	case *wire.OperatorConcepts:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, readOnly: true}
	case *wire.OperatorFile:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, readOnly: true}
	case *wire.OperatorVerifyConcept:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorInvite:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorOpenInvite:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorLaunch:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation}
	case *wire.OperatorRetire:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorSetRole:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorSetGoal:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorRenameParticipant:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorPost:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorClose:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorReopen:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorPause:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	case *wire.OperatorResume:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation}
	case *wire.OperatorArchive:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: typed.DeprecateTasks}
	case *wire.OperatorRename:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation}
	case *wire.OperatorSetMemberBudget:
		return operatorMeta{directory: typed.Directory, conversation: typed.Conversation, notifiesRoom: true}
	}
	return operatorMeta{}
}

// operator dispatches one operator request. A list or search across stores never
// resolves the checkout, and a request that names a conversation runs in the store that
// holds it, whatever checkout it names.
func (handler *Handler) operator(ctx context.Context, request wire.OperatorRequest, now time.Time) (core.Outcome, error) {
	if outcome, handled, err := handler.operatorWithoutCheckout(ctx, request); handled {
		return outcome, err
	}
	meta := describeOperatorRequest(request)
	if meta.allStores {
		return handler.operatorAcrossStores(ctx, request)
	}
	workspace, err := handler.operatorStore(ctx, meta)
	if err != nil {
		return core.Outcome{}, err
	}
	create, isCreate := request.(*wire.OperatorCreate)
	if isCreate {
		// The conversation records the folder without symbolic links.
		if create.Directory, err = paths.RealPath(create.Directory, true); err != nil {
			return core.Outcome{}, err
		}
	}
	if !isCreate && !handler.storeExists(workspace) {
		// Listing and searching must not create a store for a checkout that has none.
		return withoutStore(request)
	}
	if launch, isLaunch := request.(*wire.OperatorLaunch); isLaunch {
		return handler.operatorLaunch(ctx, workspace, launch, now.Unix())
	}
	if resume, isResume := request.(*wire.OperatorResume); isResume {
		return handler.operatorResume(ctx, workspace, resume, now.Unix())
	}
	unix := now.Unix()
	var result wire.Value
	var revoked []core.SessionTarget
	if meta.readOnly {
		result, err = handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			return handler.applyOperatorRead(ctx, tx, workspace, request, unix)
		})
	} else {
		result, err = handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			res, targets, writeErr := handler.applyOperatorWrite(ctx, tx, workspace, meta.conversation, request, unix)
			revoked = targets
			return res, writeErr
		})
	}
	if err != nil {
		return core.Outcome{}, err
	}
	outcome := core.Outcome{Result: result, RevokeSessions: revoked}
	if meta.notifiesRoom {
		outcome.Notify = []core.Room{{Workspace: workspace, Conversation: meta.conversation}}
	}
	return outcome, nil
}

// operatorWithoutCheckout answers the operator requests that name no checkout: the plugin
// list and the store list. It reports whether it handled the request.
func (handler *Handler) operatorWithoutCheckout(ctx context.Context, request wire.OperatorRequest) (core.Outcome, bool, error) {
	switch request.(type) {
	case *wire.OperatorPlugins:
		result, err := handler.pluginNames()
		return core.Outcome{Result: result}, true, err
	case *wire.OperatorStores:
		result, err := handler.listStores(ctx)
		return core.Outcome{Result: result}, true, err
	}
	return core.Outcome{}, false, nil
}

// operatorStore returns the key of the store that an operator request runs in: the store
// that holds the named conversation, else the checkout's store.
func (handler *Handler) operatorStore(ctx context.Context, meta operatorMeta) (string, error) {
	if meta.conversation == "" {
		return handler.checkoutWorkspace(meta.directory)
	}
	return handler.conversationStore(ctx, meta.conversation, meta.directory)
}

// conversationStore returns the key of the store that holds a conversation. The checkout
// is only a hint for the lookup: its error counts only when no store holds the
// conversation, so the request then fails as it did before the lookup. Without a hit and
// with a valid checkout it returns the checkout's key, where the request fails as unknown.
func (handler *Handler) conversationStore(ctx context.Context, conversation, directory string) (string, error) {
	hint, checkoutErr := handler.checkoutWorkspace(directory)
	workspace := handler.locate(ctx, conversationID, conversation, hint)
	if workspace == "" {
		return "", checkoutErr
	}
	return workspace, nil
}

// checkoutWorkspace derives the workspace key from an existing absolute checkout path,
// from the workspace key cache (checkout_workspace in operator.py, plan fix L7).
func (handler *Handler) checkoutWorkspace(directory string) (string, error) {
	if !filepath.IsAbs(directory) {
		return "", reject("Directory must be an absolute path")
	}
	key, err := handler.workspaceKeys.Key(directory)
	if err != nil {
		return "", reject("Directory must be an existing directory")
	}
	return key, nil
}

// withoutStore answers a request for a checkout that has no store.
func withoutStore(request wire.OperatorRequest) (core.Outcome, error) {
	switch request.(type) {
	case *wire.OperatorList:
		return core.Outcome{Result: singleField("conversations", wire.ListValue(nil))}, nil
	case *wire.OperatorSearch:
		return core.Outcome{Result: singleField("hits", wire.ListValue(nil))}, nil
	}
	return core.Outcome{}, reject(unknownConversation)
}

// applyOperatorRead runs one read-only operator action.
func (handler *Handler) applyOperatorRead(ctx context.Context, tx *sql.Tx, workspace string, request wire.OperatorRequest, now int64) (wire.Value, error) {
	switch typed := request.(type) {
	case *wire.OperatorList:
		return listConversations(ctx, tx, typed.Archived)
	case *wire.OperatorSearch:
		expression, err := matchExpression(typed.Query)
		if err != nil {
			return wire.Value{}, err
		}
		return searchConversations(ctx, tx, selectBestMatches, expression)
	case *wire.OperatorShow:
		return operatorShow(ctx, tx, handler.book, typed, now)
	case *wire.OperatorTasks:
		return operatorTasks(ctx, tx, typed, now)
	case *wire.OperatorExport:
		return handler.operatorExport(ctx, tx, workspace, typed, now)
	case *wire.OperatorConcepts:
		return handler.operatorConcepts(ctx, tx, workspace, typed)
	case *wire.OperatorFile:
		return handler.operatorFile(ctx, tx, typed, now)
	}
	return wire.Value{}, errUnknownOperation
}

// applyOperatorWrite runs one operator action that may write (apply in operator.py) and
// returns any session streams that must close once the write commits.
func (handler *Handler) applyOperatorWrite(ctx context.Context, tx *sql.Tx, workspace, conversation string, request wire.OperatorRequest, now int64) (wire.Value, []core.SessionTarget, error) {
	room := core.Room{Workspace: workspace, Conversation: conversation}
	switch typed := request.(type) {
	case *wire.OperatorCreate:
		res, err := operatorCreate(ctx, tx, workspace, typed, now)
		return res, nil, err
	case *wire.OperatorArchive:
		res, err := archiveConversation(ctx, tx, typed, now)
		return res, nil, err
	case *wire.OperatorRename:
		res, err := renameConversation(ctx, tx, typed)
		return res, nil, err
	case *wire.OperatorInvite:
		res, slotID, err := operatorInvite(ctx, tx, workspace, typed, now)
		var revoked []core.SessionTarget
		if err == nil && typed.Reinvite {
			revoked = []core.SessionTarget{{Room: room, MemberID: slotID}}
		}
		return res, revoked, err
	case *wire.OperatorOpenInvite:
		res, err := operatorOpenInvite(ctx, tx, workspace, typed, now)
		return res, nil, err
	case *wire.OperatorSetMemberBudget:
		res, err := setMemberBudget(ctx, tx, handler.book, workspace, typed)
		return res, nil, err
	case *wire.OperatorClose:
		res, err := operatorClose(ctx, tx, typed, now)
		var revoked []core.SessionTarget
		if err == nil {
			revoked = []core.SessionTarget{{Room: room}}
		}
		return res, revoked, err
	}
	return handler.applyHumanAction(ctx, tx, workspace, conversation, request, now)
}

// applyHumanAction runs an action that the human performs as a member of the room.
func (handler *Handler) applyHumanAction(ctx context.Context, tx *sql.Tx, workspace, conversation string, request wire.OperatorRequest, now int64) (wire.Value, []core.SessionTarget, error) {
	human, err := writingActor(ctx, tx, conversation)
	if err != nil {
		return wire.Value{}, nil, err
	}
	switch typed := request.(type) {
	case *wire.OperatorRetire:
		res, retiredID, err := retire(ctx, tx, &human.participant, typed.Name, now)
		var revoked []core.SessionTarget
		if err == nil {
			revoked = []core.SessionTarget{{Room: core.Room{Workspace: workspace, Conversation: conversation}, MemberID: retiredID}}
		}
		return res, revoked, err
	case *wire.OperatorSetRole:
		res, err := setRole(ctx, tx, &human.participant, typed.Name, typed.Role, now)
		return res, nil, err
	case *wire.OperatorRenameParticipant:
		res, err := renameParticipant(ctx, tx, &human.participant, typed.Name, typed.NewName, now)
		return res, nil, err
	case *wire.OperatorPost:
		// The human's usage is not recorded, so the scope names no workspace.
		scope := writeScope{tx: tx, book: handler.book, now: now}
		res, err := postInRound(ctx, scope, &human.participant, submissionRequest{
			submissionID: typed.SubmissionID, body: typed.Body, kind: typed.Kind, to: typed.To,
			replyTo: typed.ReplyTo, dueMinutes: typed.DueMinutes,
		})
		return res, nil, err
	case *wire.OperatorSetGoal:
		// The human's usage is not recorded, so the scope names no workspace.
		scope := writeScope{tx: tx, book: handler.book, now: now}
		res, err := setGoal(ctx, scope, &human.participant, goalChange{member: typed.Member, text: typed.Text, state: typed.State})
		return res, nil, err
	case *wire.OperatorReopen:
		res, err := reopenConversation(ctx, tx, &human.participant, typed.Note, now)
		return res, nil, err
	case *wire.OperatorPause:
		res, err := pauseConversation(ctx, tx, &human.participant, typed.Note, now)
		return res, nil, err
	case *wire.OperatorVerifyConcept:
		res, err := handler.verifyConcept(ctx, tx, workspace, &human.participant, typed, now)
		return res, nil, err
	}
	return wire.Value{}, nil, errUnknownOperation
}
