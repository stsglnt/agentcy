package conversation

import (
	"context"
	"database/sql"
	"errors"
	"log"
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

// maxTrackedKBRecoveries bounds the publication recovery flags of a long-lived daemon.
const maxTrackedKBRecoveries = 1024

// kbState holds the process-local publication recovery flags.
type kbState struct {
	mu        sync.Mutex
	recovered map[string]bool
}

// newKBState initializes empty knowledge-base daemon state.
func newKBState() *kbState {
	return &kbState{recovered: map[string]bool{}}
}

// claimRecovery marks (workspace, rootPath) as needing recovery once per daemon lifetime.
func (state *kbState) claimRecovery(workspace, rootPath string) bool {
	key := workspace + "\x00" + rootPath
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.recovered[key] {
		return false
	}
	if len(state.recovered) >= maxTrackedKBRecoveries {
		clear(state.recovered)
	}
	state.recovered[key] = true
	return true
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

// kbRepo checks that directory is a checkout of workspace, enrolls it in the knowledge
// base, replays its pending Tier 2 publications once per daemon lifetime, and returns
// the enrolled repository.
func (handler *Handler) kbRepo(ctx context.Context, workspace, directory string, now int64) (memory.Repo, error) {
	rootPath, err := handler.checkKBCheckout(directory, workspace)
	if err != nil {
		return memory.Repo{}, err
	}
	repo, err := handler.memory.EnrollRepo(ctx, workspace, rootPath, now)
	if err != nil {
		return memory.Repo{}, mapMemoryError(err)
	}
	handler.maybeRecoverPublications(ctx, repo, now)
	return repo, nil
}

// optionalKBRepo enrolls the request's checkout when it names one.
func (handler *Handler) optionalKBRepo(ctx context.Context, workspace string, directory *string, now int64) (memory.Repo, error) {
	if directory == nil {
		return memory.Repo{}, nil
	}
	return handler.kbRepo(ctx, workspace, *directory, now)
}

// maybeRecoverPublications replays pending Tier 2 Markdown publication journal entries
// once per (workspace, checkout) per daemon lifetime. Failures are logged, not returned,
// so a broken journal never blocks knowledge base reads.
func (handler *Handler) maybeRecoverPublications(ctx context.Context, repo memory.Repo, now int64) {
	if !handler.kb.claimRecovery(repo.RepoKey, repo.RootPath) {
		return
	}
	report, err := handler.memory.RecoverPublications(ctx, repo, now)
	if err != nil {
		handler.logger.Printf("knowledge publication recovery failed for %s: %v", repo.RepoKey, err)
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

// dispatchMemberKB handles additive member KB actions, returning handled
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

// memberRecordFinding verifies evidence and records a Tier 1 or pending Tier 2 finding.
func (handler *Handler) memberRecordFinding(ctx context.Context, request *wire.RecordFinding, now int64) (core.Outcome, error) {
	repo, err := handler.kbRepo(ctx, request.Workspace, request.Directory, now)
	if err != nil {
		return core.Outcome{}, err
	}
	authorLabel, roomID, err := handler.optionalMemberIdentity(ctx, request.Workspace, request.Token)
	if err != nil {
		return core.Outcome{}, err
	}
	res, err := handler.memory.RecordFinding(ctx, memory.RecordFindingRequest{
		Repo:            repo,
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
	checkout, err := handler.optionalKBRepo(ctx, request.Workspace, request.Directory, now)
	if err != nil {
		return core.Outcome{}, err
	}
	if _, _, err := handler.optionalMemberIdentity(ctx, request.Workspace, request.Token); err != nil {
		return core.Outcome{}, err
	}
	res, err := handler.memory.SearchKB(ctx, memory.SearchKBRequest{
		Checkout: checkout,
		RepoKey:  request.Workspace,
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
	checkout, err := handler.optionalKBRepo(ctx, request.Workspace, request.Directory, now)
	if err != nil {
		return core.Outcome{}, err
	}
	authorLabel, roomID, err := handler.optionalMemberIdentity(ctx, request.Workspace, request.Token)
	if err != nil {
		return core.Outcome{}, err
	}
	res, err := handler.memory.RequestKB(ctx, memory.RequestKBRequest{
		Checkout:       checkout,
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
	repo, err := handler.kbRepo(ctx, workspace, directory, now)
	if err != nil {
		return core.Outcome{}, err
	}
	var result wire.Value
	switch typed := request.(type) {
	case *wire.OperatorKBList:
		result, err = handler.operatorKBList(ctx, repo, typed, now)
	case *wire.OperatorKBApprove:
		result, err = handler.operatorKBApprove(ctx, repo, typed, now)
	case *wire.OperatorKBReject:
		result, err = handler.operatorKBReject(ctx, typed, now)
	case *wire.OperatorRepoGroup:
		result, err = handler.operatorRepoGroup(ctx, repo, typed, now)
	default:
		return core.Outcome{}, errUnknownOperation
	}
	if err != nil {
		return core.Outcome{}, mapMemoryError(err)
	}
	return core.Outcome{Result: result}, nil
}

// operatorKBList handles operator_kb_list against knowledge.sqlite3.
func (handler *Handler) operatorKBList(ctx context.Context, repo memory.Repo, req *wire.OperatorKBList, now int64) (wire.Value, error) {
	res, err := handler.memory.ListKB(ctx, memory.ListKBRequest{
		Checkout:     repo,
		RepoKey:      repo.RepoKey,
		Group:        derefString(req.Group),
		Tier:         derefString(req.Tier),
		IncludeStale: req.IncludeStale,
		Now:          now,
	})
	return res.ToWire(), err
}

// operatorKBApprove handles operator_kb_approve against knowledge.sqlite3.
func (handler *Handler) operatorKBApprove(ctx context.Context, repo memory.Repo, req *wire.OperatorKBApprove, now int64) (wire.Value, error) {
	res, err := handler.memory.ApproveClaim(ctx, memory.ApproveClaimRequest{
		Caller:     repo,
		ClaimID:    req.ClaimID,
		TargetPath: derefString(req.TargetPath),
		Now:        now,
	})
	return res.ToWire(), err
}

// operatorKBReject handles operator_kb_reject against knowledge.sqlite3.
func (handler *Handler) operatorKBReject(ctx context.Context, req *wire.OperatorKBReject, now int64) (wire.Value, error) {
	claim, err := handler.memory.RejectClaim(ctx, req.ClaimID, now)
	return claim.ToRejectWire(), err
}

// operatorRepoGroup handles operator_repo_group against knowledge.sqlite3.
func (handler *Handler) operatorRepoGroup(ctx context.Context, repo memory.Repo, req *wire.OperatorRepoGroup, now int64) (wire.Value, error) {
	grouped, err := handler.memory.SetRepoGroup(ctx, repo.RepoKey, req.Group, now)
	if err != nil {
		return wire.Value{}, err
	}
	repo.GroupName = grouped.GroupName
	repo.Updated = grouped.Updated
	return repo.ToWire(), nil
}

// kbDeltas attaches the knowledge base deltas of one workspace to the responses of
// isolated rooms. The zero value attaches nothing.
type kbDeltas struct {
	memory    *memory.Service
	logger    *log.Logger
	workspace string
}

// kbDeltas returns the knowledge base delta source of workspace.
func (handler *Handler) kbDeltas(workspace string) kbDeltas {
	return kbDeltas{memory: handler.memory, logger: handler.logger, workspace: workspace}
}

const selectKBDeliveredSeq = `SELECT participant.kb_delivered_seq FROM participant WHERE participant.id = ?`

// attach adds to page the kb_deltas that member has not been delivered yet: new, stale,
// or contested claims and open gaps after the member's delivered sequence, or all of
// them when reset is set (a read from cursor zero). Only isolated read, listen, and
// claim_task responses call it. A failed knowledge base lookup is logged and leaves the
// page without deltas.
func (deltas kbDeltas) attach(ctx context.Context, tx *sql.Tx, member *participant, reset bool, page wire.Value) error {
	if deltas.memory == nil {
		return nil
	}
	afterSeq := int64(0)
	if !reset {
		if err := tx.QueryRowContext(ctx, selectKBDeliveredSeq, member.ID).Scan(&afterSeq); err != nil {
			return err
		}
	}
	delta, err := deltas.memory.DeltasSince(ctx, deltas.workspace, afterSeq)
	if err != nil {
		deltas.logger.Printf("knowledge base deltas failed for %s: %v", deltas.workspace, err)
		return nil
	}
	if !delta.IsEmpty() {
		page.Set("kb_deltas", delta.ToWire())
	}
	return nil
}

const advanceKBDeliveredSeq = `UPDATE participant SET kb_delivered_seq = ? WHERE participant.id = ? AND participant.kb_delivered_seq < ?`

// recordKBDelivery moves a member's delivered delta sequence forward to the latest_seq
// of the kb_deltas on page, in the write transaction that records the page's delivery.
// The delivered page is the only record of which deltas the member received, because a
// waiting read builds its page in one transaction and records the delivery in another.
func recordKBDelivery(ctx context.Context, tx *sql.Tx, memberID int64, page wire.Value) error {
	deltas, found := page.Get("kb_deltas")
	if !found {
		return nil
	}
	latest, _ := deltas.Get("latest_seq")
	seq, isInteger := latest.IntOf()
	if !isInteger || seq <= 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, advanceKBDeliveredSeq, seq, memberID, seq)
	return err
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

// deliverClaimKBDeltas attaches the undelivered kb_deltas to the claim result of an
// isolated room and records their delivery.
func (handler *Handler) deliverClaimKBDeltas(ctx context.Context, tx *sql.Tx, workspace string, member *participant, result wire.Value) error {
	isolated, err := IsRoomIsolated(ctx, tx, member.Room)
	if err != nil || !isolated {
		return err
	}
	if err := handler.kbDeltas(workspace).attach(ctx, tx, member, false, result); err != nil {
		return err
	}
	return recordKBDelivery(ctx, tx, member.ID, result)
}
