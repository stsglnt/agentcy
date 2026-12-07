package conversation

import (
	"context"
	"database/sql"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
)

// Member applies one validated member request (Core.apply in core.py). A request with a
// credential runs in the store that holds it, whatever workspace the caller sent. After a
// committed write it wakes the authenticated member's room, or the joined room. Any
// write that wakes a room also wakes the fresh-run worker for that workspace, because a
// close, retire or round release stops runs there.
func (handler *Handler) Member(ctx context.Context, request wire.Request, now time.Time) (core.Outcome, error) {
	meta := describeMemberRequest(request)
	workspace := handler.storeKey(ctx, meta)
	outcome, err := handler.member(ctx, request, workspace, meta, now.Unix())
	if err == nil {
		if _, closed := request.(*wire.Close); closed {
			handler.unlinkRemovedFiles(ctx, outcome.Notify)
		}
		for _, room := range outcome.Notify {
			handler.wakeFreshRuns(room.Workspace)
		}
		for _, added := range outcome.Added {
			handler.wakeFreshRuns(added.Room.Workspace)
		}
	}
	return outcome, err
}

// member dispatches one member request in the store of key workspace, which storeKey
// found from the request's credential.
func (handler *Handler) member(ctx context.Context, request wire.Request, workspace string, meta memberMeta, unix int64) (core.Outcome, error) {
	switch typed := request.(type) {
	case *wire.Create:
		if typed.Directory != nil {
			directory, err := core.CheckCheckout(*typed.Directory, workspace, core.CreateOutsideWorkspace, handler.workspaceKeys.Key)
			if err != nil {
				return core.Outcome{}, err
			}
			typed.Directory = &directory
		}
		result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			return create(ctx, tx, typed, unix)
		})
		return core.Outcome{Result: result}, err
	case *wire.Join:
		result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			return join(ctx, tx, handler.book, workspace, typed, unix)
		})
		if err != nil {
			return core.Outcome{}, err
		}
		room, _ := result.Get("conversation")
		return core.Outcome{Result: result, Notify: []core.Room{{Workspace: workspace, Conversation: room.Text}}}, nil
	case *wire.ListClosed:
		return handler.listClosed(ctx, typed)
	case *wire.ReadClosed:
		return handler.readClosed(ctx, typed, unix)
	case *wire.SearchConcepts:
		return handler.searchConcepts(ctx, typed)
	case *wire.ExportConversation:
		return handler.memberExport(ctx, workspace, typed, unix)
	case *wire.Launch:
		return handler.launch(ctx, workspace, typed, unix)
	case *wire.Resume:
		return handler.memberResume(ctx, workspace, typed, unix)
	case *wire.McpTaskStatus:
		return handler.mcpTask(ctx, workspace, typed.TaskID, true, mcpTaskStatus)
	case *wire.McpTaskCancel:
		outcome, err := handler.mcpTask(ctx, workspace, typed.TaskID, false, cancelMcpTask)
		if err == nil {
			handler.wakeFreshRuns(workspace)
		}
		return outcome, err
	case *wire.Plugins:
		return handler.memberPlugins(ctx, workspace, typed)
	case *wire.ReportUsage:
		return handler.memberReportUsage(ctx, workspace, typed, unix)
	case *wire.ShareFile:
		return handler.shareFile(ctx, workspace, typed, unix)
	case *wire.ReadFile:
		return handler.readFile(ctx, workspace, typed, unix)
	}
	return handler.participantRequest(ctx, request, workspace, meta, unix)
}

// memberReportUsage writes the member's reported usage, flushes the token ledger after
// commit, and then reads status so same-model peers reflect the updated ledger spend.
func (handler *Handler) memberReportUsage(ctx context.Context, workspace string, request *wire.ReportUsage, now int64) (core.Outcome, error) {
	var room string
	_, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, _, err := refreshParticipantReleasing(ctx, tx, request.Token, false, now)
		if err != nil {
			return wire.Value{}, err
		}
		room = member.Room
		scope := writeScope{tx: tx, book: handler.book, workspace: workspace, now: now}
		return wire.Value{}, recordReportedUsage(ctx, scope, member, request)
	})
	if err != nil {
		return core.Outcome{}, err
	}
	result, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, err := authenticate(ctx, tx, request.Token)
		if err != nil {
			return wire.Value{}, err
		}
		return reportUsageSummary(ctx, tx, handler.book, member, now)
	})
	if err != nil {
		return core.Outcome{}, err
	}
	return core.Outcome{Result: result, Notify: []core.Room{{Workspace: workspace, Conversation: room}}}, nil
}

// memberMeta holds what the dispatcher reads from one member request: the credential that
// finds its store, the caller's key as a hint, and the wake behavior of a request that a
// participant token authenticates.
type memberMeta struct {
	credential       credentialKind
	secret           string
	hint             string
	releasesRound    bool
	addsOnlyMessages bool
	noWakeOnRead     bool
	noWake           bool
}

// describeMemberRequest is the one place that knows the credential of each member
// request type. Create and the tokenless closed-history requests carry none and keep the
// caller's key.
func describeMemberRequest(request wire.Request) memberMeta {
	switch typed := request.(type) {
	case *wire.Create:
		return memberMeta{hint: typed.Workspace}
	case *wire.ListClosed:
		return memberMeta{hint: typed.Workspace}
	case *wire.ReadClosed:
		return memberMeta{hint: typed.Workspace}
	case *wire.SearchConcepts:
		return memberMeta{hint: typed.Workspace}
	case *wire.ExportConversation:
		if typed.Token == nil {
			return memberMeta{hint: typed.Workspace}
		}
		return memberMeta{credential: participantToken, secret: *typed.Token, hint: typed.Workspace}
	case *wire.Join:
		return memberMeta{credential: invitationCode, secret: typed.Code, hint: typed.Workspace}
	case *wire.McpTaskStatus:
		return memberMeta{credential: mcpTaskID, secret: typed.TaskID, hint: typed.Workspace}
	case *wire.McpTaskCancel:
		return memberMeta{credential: mcpTaskID, secret: typed.TaskID, hint: typed.Workspace}
	case *wire.Status:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, releasesRound: true, noWake: true}
	case *wire.Read:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, releasesRound: true, noWakeOnRead: true}
	case *wire.Post:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, releasesRound: true, addsOnlyMessages: typed.Kind != kindProposal}
	case *wire.ClaimTask:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, releasesRound: true, addsOnlyMessages: true}
	case *wire.SetGoal:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, releasesRound: true, addsOnlyMessages: true}
	case *wire.WriteConcept:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, addsOnlyMessages: true}
	case *wire.ListConcepts:
		return memberMeta{credential: participantToken, secret: typed.Token, hint: typed.Workspace, noWake: true}
	}
	return describeTokenRequest(request)
}

// describeTokenRequest describes the other token-authenticated member requests. All but
// the file requests keep the default wake behavior: wake the member's room after the write.
func describeTokenRequest(request wire.Request) memberMeta {
	switch typed := request.(type) {
	case *wire.Listen:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Session:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Ping:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Launch:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Plugins:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Invite:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Retire:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.SetRole:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.RenameParticipant:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.OpenInvite:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.ReportUsage:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Close:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Reopen:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Pause:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Resume:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.Release:
		return tokenMeta(typed.Token, typed.Workspace)
	case *wire.ShareFile:
		return fileMeta(typed.Token, typed.Workspace)
	case *wire.ReadFile:
		return fileMeta(typed.Token, typed.Workspace)
	}
	return memberMeta{}
}

// tokenMeta describes a request that a participant token authenticates.
func tokenMeta(token, hint string) memberMeta {
	return memberMeta{credential: participantToken, secret: token, hint: hint}
}

// fileMeta describes share_file and read_file: a participant token authenticates them,
// and they wake no room because they add no message.
func fileMeta(token, hint string) memberMeta {
	return memberMeta{credential: participantToken, secret: token, hint: hint, noWake: true}
}

// participantRequest applies a request of an authenticated member and wakes its room,
// except for a status or a read that did not release a sealed round. A post that is not
// a proposal wakes only the waiting reads that the added messages concern, unless the
// request released a sealed round (port plan fix L3).
func (handler *Handler) participantRequest(ctx context.Context, request wire.Request, workspace string, meta memberMeta, now int64) (core.Outcome, error) {
	var room string
	var added []core.Message
	var roundReleased bool
	var revoked []core.SessionTarget
	targeted := meta.addsOnlyMessages
	result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, released, err := refreshParticipantReleasing(ctx, tx, meta.secret, meta.releasesRound, now)
		if err != nil {
			return wire.Value{}, err
		}
		room = member.Room
		roundReleased = released
		targeted = targeted && !released
		if !targeted {
			res, targets, applyErr := handler.applyParticipant(ctx, tx, workspace, member, request, now)
			revoked = targets
			return res, applyErr
		}
		lastMessage, err := lastRoomMessage(ctx, tx, room)
		if err != nil {
			return wire.Value{}, err
		}
		result, targets, err := handler.applyParticipant(ctx, tx, workspace, member, request, now)
		if err != nil {
			return wire.Value{}, err
		}
		revoked = targets
		added, err = addedMessages(ctx, tx, room, lastMessage)
		return result, err
	})
	if err != nil {
		return core.Outcome{}, err
	}
	outcome := core.Outcome{Result: result, RevokeSessions: revoked}
	changed := core.Room{Workspace: workspace, Conversation: room}
	switch {
	case meta.noWake:
	case meta.noWakeOnRead && !roundReleased:
	case targeted:
		if len(added) > 0 {
			outcome.Added = []core.AddedMessages{{Room: changed, Messages: added}}
		}
	default:
		outcome.Notify = []core.Room{changed}
	}
	return outcome, nil
}

// applyParticipant dispatches one request of an authenticated member (apply in
// repository.py) and returns any session streams that must close once the write commits.
func (handler *Handler) applyParticipant(ctx context.Context, tx *sql.Tx, workspace string, member *participant, request wire.Request, now int64) (wire.Value, []core.SessionTarget, error) {
	room := core.Room{Workspace: workspace, Conversation: member.Room}
	switch typed := request.(type) {
	case *wire.Status:
		current, err := status(ctx, tx, handler.book, member, now)
		return current.value, nil, err
	case *wire.Invite:
		invited, err := invite(ctx, tx, member, inviteRequest{
			workspace: workspace, name: typed.Name, role: typed.Role, model: typed.Model,
			tokenBudget: typed.TokenBudget, reinvite: typed.Reinvite,
		}, now)
		var revoked []core.SessionTarget
		if err == nil && typed.Reinvite {
			revoked = []core.SessionTarget{{Room: room, MemberID: invited.slotID}}
		}
		return invited.value(), revoked, err
	case *wire.Retire:
		res, retiredID, err := retire(ctx, tx, member, typed.Name, now)
		var revoked []core.SessionTarget
		if err == nil {
			revoked = []core.SessionTarget{{Room: room, MemberID: retiredID}}
		}
		return res, revoked, err
	case *wire.SetRole:
		res, err := setRole(ctx, tx, member, typed.Name, typed.Role, now)
		return res, nil, err
	case *wire.RenameParticipant:
		res, err := renameParticipant(ctx, tx, member, typed.Name, typed.NewName, now)
		return res, nil, err
	case *wire.OpenInvite:
		opened, err := setOpenInvite(ctx, tx, member, workspace, typed.Enabled, now)
		return opened.value(), nil, err
	case *wire.Post:
		scope := writeScope{tx: tx, book: handler.book, workspace: workspace, now: now}
		res, err := postInRound(ctx, scope, member, submissionRequest{
			submissionID: typed.SubmissionID, body: typed.Body, kind: typed.Kind, to: typed.To,
			replyTo: typed.ReplyTo, dueMinutes: typed.DueMinutes, supersedes: typed.Supersedes,
			checkpoint: typed.Checkpoint, files: typed.Files,
		})
		return res, nil, err
	case *wire.ClaimTask:
		scope := writeScope{tx: tx, book: handler.book, workspace: workspace, now: now}
		res, err := claimTask(ctx, scope, member, typed)
		return res, nil, err
	case *wire.SetGoal:
		scope := writeScope{tx: tx, book: handler.book, workspace: workspace, now: now}
		res, err := setGoal(ctx, scope, member, goalChange{member: typed.Member, text: typed.Text, state: typed.State})
		return res, nil, err
	case *wire.Read:
		scope := writeScope{tx: tx, book: handler.book, workspace: workspace, now: now}
		res, err := read(ctx, scope, member, typed)
		return res, nil, err
	case *wire.WriteConcept:
		res, err := handler.writeConcept(ctx, tx, workspace, member, typed, now)
		return res, nil, err
	case *wire.ListConcepts:
		res, err := handler.listConcepts(ctx, tx, workspace, member)
		return res, nil, err
	case *wire.Close:
		res, err := closeConversation(ctx, tx, member, typed.Summary, now)
		var revoked []core.SessionTarget
		if err == nil {
			revoked = []core.SessionTarget{{Room: room}}
		}
		return res, revoked, err
	case *wire.Reopen:
		res, err := reopenConversation(ctx, tx, member, typed.Note, now)
		return res, nil, err
	case *wire.Pause:
		res, err := pauseConversation(ctx, tx, member, typed.Note, now)
		return res, nil, err
	case *wire.Release:
		res, err := release(ctx, tx, member, now)
		return res, nil, err
	}
	return wire.Value{}, nil, errUnknownOperation
}

// listClosed lists the closed conversations of the caller's store, or of every store when
// the request sets all, without creating a store.
func (handler *Handler) listClosed(ctx context.Context, request *wire.ListClosed) (core.Outcome, error) {
	if request.All {
		return handler.listClosedAcrossStores(ctx, request.Archived), nil
	}
	if !handler.stores.Exists(request.Workspace) {
		return core.Outcome{Result: singleField("conversations", wire.ListValue(nil))}, nil
	}
	result, err := handler.readResult(ctx, request.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return listClosed(ctx, tx, request.Archived)
	})
	return core.Outcome{Result: result}, err
}

// closedWorkspace returns the store of a tokenless closed-history request: the caller's
// own, or with all set the store that holds the conversation.
func (handler *Handler) closedWorkspace(ctx context.Context, workspace, conversation string, all bool) string {
	if all {
		return handler.locate(ctx, conversationID, conversation, workspace)
	}
	return workspace
}

// readClosed reads a closed conversation without creating a store. With all set, it reads
// the conversation from the store that holds it, whatever store the caller names.
func (handler *Handler) readClosed(ctx context.Context, request *wire.ReadClosed, now int64) (core.Outcome, error) {
	workspace := handler.closedWorkspace(ctx, request.Workspace, request.Conversation, request.All)
	if !handler.stores.Exists(workspace) {
		return core.Outcome{}, reject(unknownClosed)
	}
	result, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return readClosed(ctx, tx, request.Conversation, request.After, now)
	})
	return core.Outcome{Result: result}, err
}

// mcpTask reads or cancels the fresh run behind an MCP task without creating a store.
func (handler *Handler) mcpTask(ctx context.Context, workspace, taskID string, readOnly bool, action func(context.Context, *sql.Tx, string) (wire.Value, error)) (core.Outcome, error) {
	if !handler.stores.Exists(workspace) {
		return core.Outcome{}, reject(unknownMcpTask)
	}
	run := handler.writeResult
	if readOnly {
		run = handler.readResult
	}
	result, err := run(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return action(ctx, tx, taskID)
	})
	return core.Outcome{Result: result}, err
}
