package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
)

// claimTarget holds the resolved unassigned pool task selected for atomic claiming.
type claimTarget struct {
	id         int64
	body       string
	due        sql.NullInt64
	dueMinutes sql.NullInt64
}

const (
	selectTaskExists = `SELECT 1 FROM message WHERE message.room = ? AND message.id = ? AND message.kind = ? LIMIT 1`
	selectTaskDetail = `SELECT message.body, message.due_minutes FROM message WHERE message.room = ? AND message.id = ?`
	insertTaskClaim  = `INSERT INTO message (room, author, body, created, kind, recipient, reply_to, due_minutes) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
)

// claimTask atomically claims either request.TaskID (when set and open/unowned) or the
// earliest open unowned pool task in the authenticated caller's room. Inside the store's
// serialized write transaction it records a kind='accept' message replying to the task so
// existing task ownership, status, cache, and timeline rules immediately reflect the
// caller as the owner.
func (handler *Handler) claimTask(ctx context.Context, request *wire.ClaimTask, now int64) (core.Outcome, error) {
	if request.TaskID != nil && *request.TaskID <= 0 {
		return core.Outcome{}, reject("Task ID must be a positive integer")
	}
	workspace := request.Workspace
	var room string
	var added []core.Message
	var roundReleased bool
	result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, released, err := refreshParticipantReleasing(ctx, tx, request.Token, true, now)
		if err != nil {
			return wire.Value{}, err
		}
		room = member.Room
		roundReleased = released
		scope := writeScope{tx: tx, book: handler.book, workspace: workspace, now: now}
		res, msgs, err := claimTaskInTx(ctx, scope, member, request.TaskID, !released)
		if err != nil {
			return wire.Value{}, err
		}
		added = msgs
		return res, handler.deliverClaimKBDeltas(ctx, tx, workspace, member, res)
	})
	if err != nil {
		return core.Outcome{}, err
	}
	outcome := claimOutcome(workspace, room, result, added, roundReleased)
	if len(outcome.Notify) > 0 || len(outcome.Added) > 0 {
		handler.wakeFreshRuns(workspace)
	}
	return outcome, nil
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

// claimOutcome constructs the daemon wake outcome for a committed task claim.
func claimOutcome(workspace, room string, result wire.Value, added []core.Message, roundReleased bool) core.Outcome {
	changed := core.Room{Workspace: workspace, Conversation: room}
	if roundReleased {
		return core.Outcome{Result: result, Notify: []core.Room{changed}}
	}
	if len(added) > 0 {
		return core.Outcome{Result: result, Added: []core.AddedMessages{{Room: changed, Messages: added}}}
	}
	return core.Outcome{Result: result}
}

// claimTaskInTx verifies caller eligibility, picks an open unowned task, records the
// accept reply, and returns the wire result and newly added messages.
func claimTaskInTx(ctx context.Context, scope writeScope, member *participant, taskID *int64, collectAdded bool) (wire.Value, []core.Message, error) {
	if err := checkClaimEligibility(member); err != nil {
		return wire.Value{}, nil, err
	}
	var lastMessage int64
	if collectAdded {
		var err error
		if lastMessage, err = lastRoomMessage(ctx, scope.tx, member.Room); err != nil {
			return wire.Value{}, nil, err
		}
	}
	target, err := selectClaimableTask(ctx, scope.tx, member.Room, taskID)
	if err != nil {
		return wire.Value{}, nil, err
	}
	acceptID, err := recordTaskClaim(ctx, scope, member, target.id)
	if err != nil {
		return wire.Value{}, nil, err
	}
	var added []core.Message
	if collectAdded {
		if added, err = addedMessages(ctx, scope.tx, member.Room, lastMessage); err != nil {
			return wire.Value{}, nil, err
		}
	}
	return claimResultValue(member.Label, target, acceptID), added, nil
}

// checkClaimEligibility verifies that member is an active non-human participant in an
// open conversation.
func checkClaimEligibility(member *participant) error {
	if member.Retired {
		return reject(retiredError)
	}
	if !member.Open {
		return reject(conversationClosed)
	}
	if member.Role == roleHuman {
		return rejectf("The %s cannot own a task", roleLabel(roleHuman))
	}
	return nil
}

// selectClaimableTask resolves either an explicit open unowned taskID or, when taskID
// is nil, the earliest open unowned task in room.
func selectClaimableTask(ctx context.Context, tx *sql.Tx, room string, taskID *int64) (claimTarget, error) {
	state, err := roomState(ctx, tx, room)
	if err != nil {
		return claimTarget{}, err
	}
	var selectedID int64
	var selectedState *task
	if taskID != nil {
		selectedState, err = resolveExplicitClaim(ctx, tx, room, state.board, *taskID)
		if err != nil {
			return claimTarget{}, err
		}
		selectedID = *taskID
	} else {
		selectedID, selectedState = firstUnownedTask(state.board)
		if selectedState == nil {
			return claimTarget{}, reject("No open unassigned tasks to claim")
		}
	}
	return loadClaimTarget(ctx, tx, room, selectedID, selectedState.due)
}

// resolveExplicitClaim validates that taskID is an open unowned task on board.
func resolveExplicitClaim(ctx context.Context, tx *sql.Tx, room string, board *taskBoard, taskID int64) (*task, error) {
	state := board.tasks[taskID]
	if state == nil {
		exists, err := firstValueSet(ctx, tx, selectTaskExists, room, taskID, kindTask)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, reject("Unknown task in this conversation")
		}
		return nil, reject("Task is already closed")
	}
	if state.done {
		return nil, reject("Task is already closed")
	}
	if state.owner.Valid {
		return nil, reject("Task is already claimed")
	}
	return state, nil
}

// firstUnownedTask returns the oldest unfinished task on board without an owner.
func firstUnownedTask(board *taskBoard) (int64, *task) {
	for _, id := range board.order {
		state := board.tasks[id]
		if state != nil && !state.done && !state.owner.Valid {
			return id, state
		}
	}
	return 0, nil
}

// loadClaimTarget reads the body and due_minutes of a resolved pool task.
func loadClaimTarget(ctx context.Context, tx *sql.Tx, room string, taskID int64, due sql.NullInt64) (claimTarget, error) {
	target := claimTarget{id: taskID, due: due}
	err := tx.QueryRowContext(ctx, selectTaskDetail, room, taskID).Scan(&target.body, &target.dueMinutes)
	if errors.Is(err, sql.ErrNoRows) {
		return claimTarget{}, reject("Unknown task in this conversation")
	}
	return target, err
}

// recordTaskClaim inserts the member's accept reply to taskID and records token usage.
func recordTaskClaim(ctx context.Context, scope writeScope, member *participant, taskID int64) (int64, error) {
	body := fmt.Sprintf("Claimed task #%d.", taskID)
	inserted, err := scope.tx.ExecContext(ctx, insertTaskClaim, member.Room, member.ID, body, scope.now,
		kindAccept, nil, taskID, nil)
	if err != nil {
		return 0, err
	}
	messageID, err := inserted.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := recordPostUsage(ctx, scope, member, body); err != nil {
		return 0, err
	}
	return messageID, nil
}

// claimResultValue builds the ordered JSON payload returned by ClaimTask.
func claimResultValue(owner string, target claimTarget, acceptID int64) wire.Value {
	result := wire.NewObject()
	result.Set("claimed", wire.BoolValue(true))
	result.Set("task_id", wire.IntValue(target.id))
	result.Set("message_id", wire.IntValue(acceptID))
	result.Set("owner", wire.TextValue(owner))
	result.Set("body", wire.TextValue(target.body))
	if target.due.Valid {
		result.Set("due", wire.IntValue(target.due.Int64))
	}
	if target.dueMinutes.Valid {
		result.Set("due_minutes", wire.IntValue(target.dueMinutes.Int64))
	}
	return result
}
