package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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
	selectTaskExists   = `SELECT 1 FROM message WHERE message.room = ? AND message.id = ? AND message.kind = ? LIMIT 1`
	selectTaskDetail   = `SELECT body, created, due_minutes FROM message WHERE room = ? AND id = ? AND kind = ?`
	selectClaimReceipt = `SELECT submission.claim_selector, message.id, message.reply_to
FROM submission LEFT JOIN message ON message.id = submission.message_id
WHERE submission.author = ? AND submission."key" = ?`
	insertClaimReceipt = `INSERT INTO submission (author, "key", message_id, claim_selector) VALUES (?, ?, ?, ?)`
)

// claimTask records an accept event and its receipt in the participant's write transaction.
func claimTask(ctx context.Context, scope writeScope, member *participant, request *wire.ClaimTask) (wire.Value, error) {
	if err := checkClaimEligibility(member); err != nil {
		return wire.Value{}, err
	}
	var selector int64
	if request.TaskID != nil {
		selector = *request.TaskID
		if selector <= 0 {
			return wire.Value{}, reject("Task ID must be a positive integer")
		}
	}
	previous, found, err := replayClaim(ctx, scope.tx, member, request.SubmissionID, selector)
	if err != nil || found {
		return previous, err
	}
	target, err := selectClaimableTask(ctx, scope.tx, member.Room, selector)
	if err != nil {
		return wire.Value{}, err
	}
	messageID, err := recordMessage(ctx, scope, member, postContent{
		body:    fmt.Sprintf("Claimed task #%d.", target.id),
		kind:    sql.NullString{String: kindAccept, Valid: true},
		replyTo: sql.NullInt64{Int64: target.id, Valid: true},
	})
	if err != nil {
		return wire.Value{}, err
	}
	if _, err := scope.tx.ExecContext(ctx, insertClaimReceipt, member.ID, request.SubmissionID, messageID.Int64, selector); err != nil {
		return wire.Value{}, err
	}
	return claimResultValue(member.Label, target, messageID.Int64), nil
}

// replayClaim looks up the original claim before selecting another task from the pool.
func replayClaim(ctx context.Context, tx *sql.Tx, member *participant, submissionID string, selector int64) (wire.Value, bool, error) {
	var savedSelector, messageID, taskID sql.NullInt64
	err := tx.QueryRowContext(ctx, selectClaimReceipt, member.ID, submissionID).Scan(&savedSelector, &messageID, &taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Value{}, false, nil
	}
	if err != nil {
		return wire.Value{}, false, err
	}
	if !savedSelector.Valid || savedSelector.Int64 != selector {
		return wire.Value{}, false, reject(submissionIDReused)
	}
	target, err := loadClaimTarget(ctx, tx, member.Room, taskID.Int64)
	if err != nil {
		return wire.Value{}, false, err
	}
	return claimResultValue(member.Label, target, messageID.Int64), true, nil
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
	if err := checkNotPaused(member); err != nil {
		return err
	}
	if member.Role == roleHuman {
		return rejectf("The %s cannot own a task", roleLabel(roleHuman))
	}
	return nil
}

// selectClaimableTask resolves a specific task or the earliest open pool task when selector is zero.
func selectClaimableTask(ctx context.Context, tx *sql.Tx, room string, selector int64) (claimTarget, error) {
	state, err := roomState(ctx, tx, room)
	if err != nil {
		return claimTarget{}, err
	}
	if selector != 0 {
		if err := resolveExplicitClaim(ctx, tx, room, state.board, selector); err != nil {
			return claimTarget{}, err
		}
		return loadClaimTarget(ctx, tx, room, selector)
	}
	taskID := firstUnownedTask(state.board)
	if taskID == 0 {
		return claimTarget{}, reject("No open unassigned tasks to claim")
	}
	return loadClaimTarget(ctx, tx, room, taskID)
}

// resolveExplicitClaim validates that taskID is an open unowned task on board.
func resolveExplicitClaim(ctx context.Context, tx *sql.Tx, room string, board *taskBoard, taskID int64) error {
	state := board.tasks[taskID]
	if state == nil {
		exists, err := firstValueSet(ctx, tx, selectTaskExists, room, taskID, kindTask)
		if err != nil {
			return err
		}
		if !exists {
			return reject("Unknown task in this conversation")
		}
		return reject("Task is already closed")
	}
	if state.done {
		return reject("Task is already closed")
	}
	if state.owner.Valid {
		return reject("Task is already claimed")
	}
	return nil
}

// firstUnownedTask returns the oldest unfinished task on board without an owner.
func firstUnownedTask(board *taskBoard) int64 {
	for _, id := range board.order {
		state := board.tasks[id]
		if state != nil && !state.done && !state.owner.Valid {
			return id
		}
	}
	return 0
}

// loadClaimTarget reads the body and due_minutes of a resolved pool task.
func loadClaimTarget(ctx context.Context, tx *sql.Tx, room string, taskID int64) (claimTarget, error) {
	target := claimTarget{id: taskID}
	var created int64
	err := tx.QueryRowContext(ctx, selectTaskDetail, room, taskID, kindTask).Scan(&target.body, &created, &target.dueMinutes)
	if errors.Is(err, sql.ErrNoRows) {
		return claimTarget{}, reject("Unknown task in this conversation")
	}
	target.due = taskDeadline(created, target.dueMinutes)
	return target, err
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
