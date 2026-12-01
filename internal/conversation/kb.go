package conversation

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/memory"
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/store"
	"github.com/witseko/agentcy/internal/wire"
)

// kbCheckoutOutsideWorkspace rejects a KB request whose checkout directory belongs to a
// different workspace or is not an absolute path.
const kbCheckoutOutsideWorkspace = "Checkout directory is outside the requested workspace"

// maxTrackedKBCursors bounds in-memory per-participant KB delta cursors in a long-lived
// daemon.
const maxTrackedKBCursors = 1024

// kbCursorKey identifies one participant's incremental KB delta cursor inside a room.
type kbCursorKey struct {
	workspace string
	room      string
	memberID  int64
}

// kbState holds process-local publication recovery flags and per-participant KB delta
// cursors for isolated rooms.
type kbState struct {
	mu        sync.Mutex
	recovered map[string]bool
	cursors   map[kbCursorKey]int64
}

// newKBState initializes empty knowledge-base daemon state.
func newKBState() *kbState {
	return &kbState{
		recovered: map[string]bool{},
		cursors:   map[kbCursorKey]int64{},
	}
}

// claimRecovery marks (workspace, rootPath) as needing recovery once per daemon lifetime.
func (state *kbState) claimRecovery(workspace, rootPath string) bool {
	key := workspace + "\x00" + rootPath
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.recovered[key] {
		return false
	}
	if len(state.recovered) >= maxTrackedKBCursors {
		clear(state.recovered)
	}
	state.recovered[key] = true
	return true
}

// cursor returns the last delivered KB sequence number for key (0 if unseen).
func (state *kbState) cursor(key kbCursorKey) int64 {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.cursors[key]
}

// advance updates key's delivered KB sequence number monotonically.
func (state *kbState) advance(key kbCursorKey, seq int64) {
	if seq <= 0 {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if current, exists := state.cursors[key]; exists && current >= seq {
		return
	}
	if _, exists := state.cursors[key]; !exists && len(state.cursors) >= maxTrackedKBCursors {
		clear(state.cursors)
	}
	state.cursors[key] = seq
}

// checkKBCheckout verifies directory is an absolute existing path whose workspace key
// matches workspace, returning its symlink-resolved real path.
func (handler *Handler) checkKBCheckout(directory, workspace string) (string, error) {
	if !filepath.IsAbs(directory) {
		return "", reject(kbCheckoutOutsideWorkspace)
	}
	key, err := handler.workspaceKeys.Key(directory)
	if errors.Is(err, paths.ErrNotDirectory) {
		return "", reject(paths.ErrNotDirectory.Error())
	}
	if err != nil {
		return "", reject("Directory must be an existing directory")
	}
	if key != workspace {
		return "", reject(kbCheckoutOutsideWorkspace)
	}
	return paths.RealPath(directory, true)
}

// maybeRecoverPublications replays pending Tier 2 Markdown publication journal entries
// once per (workspace, rootPath) checkout per daemon lifetime.
func (handler *Handler) maybeRecoverPublications(ctx context.Context, workspace, rootPath string, now int64) {
	if handler.memory == nil || workspace == "" || rootPath == "" {
		return
	}
	if !handler.kb.claimRecovery(workspace, rootPath) {
		return
	}
	report, err := handler.memory.RecoverPublications(ctx, workspace, rootPath, now)
	if err != nil {
		handler.logger.Printf("knowledge publication recovery failed for %s: %v", workspace, err)
		return
	}
	for _, conflict := range report.Conflicts {
		handler.logger.Printf("knowledge publication conflict for %s claim %s on %s", conflict.RepoKey, conflict.ClaimID, conflict.TargetPath)
	}
}

// optionalMemberIdentity authenticates an optional participant token against workspace
// without creating a missing store.
func (handler *Handler) optionalMemberIdentity(ctx context.Context, workspace string, token *string) (string, string, error) {
	if token == nil {
		return "", "", nil
	}
	if !handler.stores.Exists(workspace) {
		return "", "", reject(invalidToken)
	}
	var label, room string
	_, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, authErr := authenticate(ctx, tx, *token)
		if authErr != nil {
			return wire.Value{}, authErr
		}
		label = member.Label
		room = member.Room
		return wire.Value{}, nil
	})
	return label, room, err
}

// dispatchMemberKB handles additive member KB and pool-task actions, returning handled
// as false for standard conversation member actions.
func (handler *Handler) dispatchMemberKB(ctx context.Context, request wire.Request, now int64) (core.Outcome, bool, error) {
	switch typed := request.(type) {
	case *wire.RecordFinding:
		out, err := handler.memberRecordFinding(ctx, typed, now)
		return out, true, err
	case *wire.SearchKB:
		out, err := handler.memberSearchKB(ctx, typed, now)
		return out, true, err
	case *wire.RequestKB:
		out, err := handler.memberRequestKB(ctx, typed, now)
		return out, true, err
	case *wire.ClaimTask:
		out, err := handler.ClaimTask(ctx, typed.Workspace, typed.Token, typed.TaskID, now)
		return out, true, err
	}
	return core.Outcome{}, false, nil
}

// dispatchOperatorKB handles additive operator KB and repo-group actions without
// requiring a workspace conversation store.
func (handler *Handler) dispatchOperatorKB(ctx context.Context, request wire.OperatorRequest, now int64) (core.Outcome, bool, error) {
	dir, isKB := operatorKBDirectory(request)
	if !isKB {
		return core.Outcome{}, false, nil
	}
	workspace, err := handler.checkoutWorkspace(dir)
	if err != nil {
		return core.Outcome{}, true, err
	}
	out, err := handler.operatorKB(ctx, workspace, dir, request, now)
	return out, true, err
}

// maybeAttachReadDeltas piggybacks kb_deltas onto an isolated non-waiting Read result.
func (handler *Handler) maybeAttachReadDeltas(ctx context.Context, workspace, room string, memberID int64, request wire.Request, result wire.Value) {
	readReq, isRead := request.(*wire.Read)
	if !isRead || !isIsolatedPage(result) {
		return
	}
	handler.attachKBDeltas(ctx, kbDeltaOptions{
		workspace: workspace, room: room, memberID: memberID,
		reset: readReq.After == 0, advance: true,
	}, result)
}

// memberRecordFinding verifies evidence and records a Tier 1 or pending Tier 2 finding.
func (handler *Handler) memberRecordFinding(ctx context.Context, request *wire.RecordFinding, now int64) (core.Outcome, error) {
	rootPath, err := handler.checkKBCheckout(request.Directory, request.Workspace)
	if err != nil {
		return core.Outcome{}, err
	}
	authorLabel, roomID, err := handler.optionalMemberIdentity(ctx, request.Workspace, request.Token)
	if err != nil {
		return core.Outcome{}, err
	}
	handler.maybeRecoverPublications(ctx, request.Workspace, rootPath, now)
	res, err := handler.memory.RecordFinding(ctx, memory.RecordFindingRequest{
		RepoKey:         request.Workspace,
		RootPath:        rootPath,
		GroupName:       derefString(request.Group),
		Scope:           request.Scope,
		Kind:            request.Kind,
		ClaimText:       request.Claim,
		AuthorLabel:     authorLabel,
		RoomID:          roomID,
		SubmissionKey:   request.SubmissionID,
		Evidence:        toMemoryEvidence(request.Evidence),
		ProposeMarkdown: request.ProposeMarkdown,
		SupersedesID:    derefString(request.Supersedes),
		ContradictsID:   derefString(request.Contradicts),
		ResolvesGapID:   derefString(request.ResolvesGap),
		Now:             now,
	})
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: res.ToWire()}, nil
}

// memberSearchKB searches verified claims and enrolled Markdown across federated repos.
func (handler *Handler) memberSearchKB(ctx context.Context, request *wire.SearchKB, now int64) (core.Outcome, error) {
	var rootPath string
	if request.Directory != nil {
		var err error
		if rootPath, err = handler.checkKBCheckout(*request.Directory, request.Workspace); err != nil {
			return core.Outcome{}, err
		}
		handler.maybeRecoverPublications(ctx, request.Workspace, rootPath, now)
	}
	if _, _, err := handler.optionalMemberIdentity(ctx, request.Workspace, request.Token); err != nil {
		return core.Outcome{}, err
	}
	res, err := handler.memory.SearchKB(ctx, memory.SearchKBRequest{
		RepoKey:  request.Workspace,
		RootPath: rootPath,
		Query:    request.Query,
		Repo:     derefString(request.Repo),
		Group:    derefString(request.Group),
		Scope:    derefString(request.Scope),
		Kind:     derefString(request.Kind),
		AfterSeq: request.AfterSeq,
		Now:      now,
	})
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: res.ToWire()}, nil
}

// memberRequestKB searches a target repo and opens an idempotent cross-repo knowledge gap.
func (handler *Handler) memberRequestKB(ctx context.Context, request *wire.RequestKB, now int64) (core.Outcome, error) {
	var rootPath string
	if request.Directory != nil {
		var err error
		if rootPath, err = handler.checkKBCheckout(*request.Directory, request.Workspace); err != nil {
			return core.Outcome{}, err
		}
		handler.maybeRecoverPublications(ctx, request.Workspace, rootPath, now)
	}
	authorLabel, roomID, err := handler.optionalMemberIdentity(ctx, request.Workspace, request.Token)
	if err != nil {
		return core.Outcome{}, err
	}
	res, err := handler.memory.RequestKB(ctx, memory.RequestKBRequest{
		CallerRepoKey:  request.Workspace,
		CallerRootPath: rootPath,
		TargetRepo:     request.TargetRepo,
		Scope:          derefString(request.Scope),
		Question:       request.Question,
		RequesterRoom:  roomID,
		RequesterLabel: authorLabel,
		SubmissionKey:  request.SubmissionID,
		Now:            now,
	})
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: res.ToWire()}, nil
}

// operatorKBDirectory extracts the checkout directory when request is an operator KB action.
func operatorKBDirectory(request wire.OperatorRequest) (string, bool) {
	switch typed := request.(type) {
	case *wire.OperatorKBList:
		return typed.Directory, true
	case *wire.OperatorKBApprove:
		return typed.Directory, true
	case *wire.OperatorKBReject:
		return typed.Directory, true
	case *wire.OperatorRepoGroup:
		return typed.Directory, true
	}
	return "", false
}

// operatorKB dispatches operator-level knowledge base and repository group actions
// directly against knowledge.sqlite3 without requiring a workspace conversation store.
func (handler *Handler) operatorKB(ctx context.Context, workspace, directory string, request wire.OperatorRequest, now int64) (core.Outcome, error) {
	rootPath, err := paths.RealPath(directory, true)
	if err != nil {
		return core.Outcome{}, reject("Directory must be an existing directory")
	}
	handler.maybeRecoverPublications(ctx, workspace, rootPath, now)
	switch typed := request.(type) {
	case *wire.OperatorKBList:
		return handler.operatorKBList(ctx, workspace, rootPath, typed, now)
	case *wire.OperatorKBApprove:
		return handler.operatorKBApprove(ctx, workspace, rootPath, typed, now)
	case *wire.OperatorKBReject:
		return handler.operatorKBReject(ctx, workspace, rootPath, typed, now)
	case *wire.OperatorRepoGroup:
		return handler.operatorRepoGroup(ctx, workspace, rootPath, typed, now)
	}
	return core.Outcome{}, errUnknownOperation
}

// operatorKBList handles operator_kb_list against knowledge.sqlite3.
func (handler *Handler) operatorKBList(ctx context.Context, workspace, rootPath string, req *wire.OperatorKBList, now int64) (core.Outcome, error) {
	res, err := handler.memory.ListKB(ctx, memory.ListKBRequest{
		RepoKey:      workspace,
		RootPath:     rootPath,
		Group:        derefString(req.Group),
		Tier:         derefString(req.Tier),
		IncludeStale: req.IncludeStale,
		Now:          now,
	})
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: res.ToWire()}, nil
}

// operatorKBApprove handles operator_kb_approve against knowledge.sqlite3.
func (handler *Handler) operatorKBApprove(ctx context.Context, workspace, rootPath string, req *wire.OperatorKBApprove, now int64) (core.Outcome, error) {
	res, err := handler.memory.ApproveClaim(ctx, memory.ApproveClaimRequest{
		RepoKey:    workspace,
		RootPath:   rootPath,
		ClaimID:    req.ClaimID,
		TargetPath: derefString(req.TargetPath),
		Now:        now,
	})
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: res.ToWire()}, nil
}

// operatorKBReject handles operator_kb_reject against knowledge.sqlite3.
func (handler *Handler) operatorKBReject(ctx context.Context, workspace, rootPath string, req *wire.OperatorKBReject, now int64) (core.Outcome, error) {
	if _, err := handler.memory.EnrollRepo(ctx, workspace, rootPath, now); err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	claim, err := handler.memory.RejectClaim(ctx, req.ClaimID, now)
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: claim.ToRejectWire()}, nil
}

// operatorRepoGroup handles operator_repo_group against knowledge.sqlite3.
func (handler *Handler) operatorRepoGroup(ctx context.Context, workspace, rootPath string, req *wire.OperatorRepoGroup, now int64) (core.Outcome, error) {
	repo, err := handler.memory.SetRepoGroup(ctx, workspace, rootPath, req.Group, now)
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: repo.ToWire()}, nil
}

// kbDeltaOptions identifies the participant and cursor policy for attaching kb_deltas.
type kbDeltaOptions struct {
	workspace string
	room      string
	memberID  int64
	reset     bool
	advance   bool
}

// attachKBDeltas piggybacks incremental KB claims and open gaps onto an isolated-mode
// read, listen, or claim_task response. Non-isolated responses never call this helper.
func (handler *Handler) attachKBDeltas(ctx context.Context, opts kbDeltaOptions, target wire.Value) {
	if handler.memory == nil || opts.workspace == "" || opts.room == "" || opts.memberID <= 0 {
		return
	}
	key := kbCursorKey{workspace: opts.workspace, room: opts.room, memberID: opts.memberID}
	afterSeq := int64(0)
	if !opts.reset {
		afterSeq = handler.kb.cursor(key)
	}
	delta, err := handler.memory.DeltasSince(ctx, opts.workspace, nil, afterSeq)
	if err != nil || delta.IsEmpty() {
		return
	}
	target.Set("kb_deltas", delta.ToWire())
	if opts.advance {
		handler.kb.advance(key, delta.LatestSeq)
	}
}

// advanceKBCursorFromPage advances a participant's KB cursor when a delivered waiting
// page carried kb_deltas.
func (handler *Handler) advanceKBCursorFromPage(workspace, room string, memberID int64, page wire.Value) {
	if workspace == "" || room == "" || memberID <= 0 {
		return
	}
	deltas, ok := page.Get("kb_deltas")
	if !ok {
		return
	}
	latest, ok := deltas.Get("latest_seq")
	if !ok {
		return
	}
	seq, ok := latest.IntOf()
	if !ok {
		return
	}
	handler.kb.advance(kbCursorKey{workspace: workspace, room: room, memberID: memberID}, seq)
}

// isIsolatedPage reports whether a read page carries isolated: true.
func isIsolatedPage(page wire.Value) bool {
	value, ok := page.Get("isolated")
	return ok && value.Truthy()
}

// toMemoryEvidence converts validated wire evidence items to memory engine inputs.
func toMemoryEvidence(items []wire.FindingEvidence) []memory.EvidenceInput {
	out := make([]memory.EvidenceInput, 0, len(items))
	for _, item := range items {
		out = append(out, memory.EvidenceInput{
			Path:      item.Path,
			StartLine: int(item.StartLine),
			EndLine:   int(item.EndLine),
			Excerpt:   item.Excerpt,
			Commit:    derefString(item.Commit),
		})
	}
	return out
}

// derefString returns *value when non-nil, or "".
func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// mapMemoryError converts safe user-facing memory rejections to core.Rejection values.
func mapMemoryError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrUnsupportedKnowledgeVersion) {
		return reject(store.ErrUnsupportedKnowledgeVersion.Error())
	}
	if memory.IsUserError(err) {
		return reject(err.Error())
	}
	return err
}
