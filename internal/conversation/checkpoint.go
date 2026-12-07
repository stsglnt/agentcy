package conversation

import (
	"context"
	"database/sql"

	"github.com/witseko/agentcy/internal/wire"
)

// A checkpoint is a note without 'to' that a member posts with checkpoint=true. The core
// keeps the latest one per slot, across a reinvite and a relaunch, so that the next chat
// of the slot starts from it instead of reading the transcript from cursor zero.

// checkpointKindError rejects checkpoint=true on any other message.
const checkpointKindError = "Only a kind='note' without 'to' can be a checkpoint"

// validateCheckpoint rejects checkpoint=true on a message that is not a note without 'to'.
func validateCheckpoint(submission submissionRequest) error {
	if !submission.checkpoint {
		return nil
	}
	if submission.kind != "note" || submission.to != nil {
		return reject(checkpointKindError)
	}
	return nil
}

// updateCheckpoint moves a slot's checkpoint forward only, so a late retry of an older
// checkpoint post cannot replace a newer one.
const updateCheckpoint = `UPDATE participant SET checkpoint = ? WHERE id = ? AND (checkpoint IS NULL OR checkpoint < ?)`

// checkpointReplacementError rejects a question or finding that supersedes a checkpoint.
const checkpointReplacementError = "Only a kind='note' can replace your checkpoint"

const selectCheckpoint = `SELECT participant.checkpoint FROM participant WHERE participant.id = ?`

// checkCheckpointReplacement rejects a post that supersedes the author's checkpoint
// unless it is a note, so the checkpoint stays a note without 'to'. supersedes already
// keeps the recipient, so a replacement of a checkpoint has no 'to'.
func checkCheckpointReplacement(ctx context.Context, tx *sql.Tx, author int64, submission submissionRequest) error {
	if submission.supersedes == nil || submission.kind == "note" {
		return nil
	}
	checkpoint, err := firstInteger(ctx, tx, selectCheckpoint, author)
	if err != nil {
		return err
	}
	if checkpoint.Valid && checkpoint.Int64 == *submission.supersedes {
		return reject(checkpointReplacementError)
	}
	return nil
}

// replaceCheckpoint moves a slot's checkpoint to a note that supersedes it.
const replaceCheckpoint = `UPDATE participant SET checkpoint = ? WHERE id = ? AND checkpoint = ?`

// advanceCheckpoint updates the recovery pointer for a newly inserted message.
func advanceCheckpoint(ctx context.Context, tx *sql.Tx, author, message int64, content postContent) error {
	if content.checkpoint {
		_, err := tx.ExecContext(ctx, updateCheckpoint, message, author, message)
		return err
	}
	if content.supersedes.Valid {
		_, err := tx.ExecContext(ctx, replaceCheckpoint, message, author, content.supersedes.Int64)
		return err
	}
	return nil
}

// messagesByIDCondition selects messages of a room by ID. The caller appends one
// placeholder per ID and the closing parenthesis.
const messagesByIDCondition = `message.room = ? AND message.id IN (`

// messagesByID loads the messages of room with the given IDs, in ID order, with their
// files; now decides which files have expired.
func messagesByID(ctx context.Context, tx *sql.Tx, room string, ids []int64, now int64) ([]messageRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	arguments := []any{room}
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	query := selectInitialMessagesPrefix + messagesByIDCondition + placeholders(len(ids)) + ") ORDER BY message.id"
	rows, err := queryMessageRows(ctx, tx, query, false, arguments...)
	if err != nil {
		return nil, err
	}
	return rows, attachFiles(ctx, tx, rows, now)
}

// rejoinContext is what a slot that joins from its checkpoint gets besides its first
// page: the checkpoint note and the messages of its open tasks that the page does not
// hold.
type rejoinContext struct {
	checkpoint messageRow
	openTasks  []messageRow
	moreTasks  bool
}

// loadRejoinContext loads the checkpoint of a joining slot. It returns nil when the slot
// has no checkpoint or its message no longer exists.
func loadRejoinContext(ctx context.Context, tx *sql.Tx, member joinedMember, now int64) (*rejoinContext, error) {
	if member.checkpoint == 0 {
		return nil, nil
	}
	rows, err := messagesByID(ctx, tx, member.room, []int64{member.checkpoint}, now)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rejoinContext{checkpoint: rows[0]}, nil
}

// loadOpenTasks loads a bounded preview of the slot's open tasks outside its first page.
func (rejoin *rejoinContext) loadOpenTasks(ctx context.Context, tx *sql.Tx, member joinedMember, page []messageRow, now int64) error {
	onPage := map[int64]bool{}
	for _, row := range page {
		onPage[row.ID] = true
	}
	byOwner, err := openTasks(ctx, tx, member.room, now)
	if err != nil {
		return err
	}
	var missing []int64
	for _, task := range byOwner[member.id] {
		if !onPage[task.id] {
			missing = append(missing, task.id)
		}
	}
	rejoin.moreTasks = len(missing) > pageSize
	rejoin.openTasks, err = messagesByID(ctx, tx, member.room, missing[:min(len(missing), pageSize)], now)
	return err
}

// set adds checkpoint and, when there are any, open_tasks to a join result, and returns
// their bodies for the read estimate.
func (rejoin *rejoinContext) set(result wire.Value) []string {
	result.Set("checkpoint", rejoin.checkpoint.fields())
	bodies := []string{rejoin.checkpoint.Body}
	if len(rejoin.openTasks) == 0 {
		return bodies
	}
	tasks := make([]wire.Value, 0, len(rejoin.openTasks))
	for _, row := range rejoin.openTasks {
		tasks = append(tasks, row.fields())
		bodies = append(bodies, row.Body)
	}
	result.Set("open_tasks", wire.ListValue(tasks))
	if rejoin.moreTasks {
		result.Set("more_open_tasks", wire.BoolValue(true))
	}
	return bodies
}

// ownsOpenTask reports whether the member currently owns the open task with this ID.
func ownsOpenTask(ctx context.Context, tx *sql.Tx, member *participant, id int64) (bool, error) {
	room, err := roomState(ctx, tx, member.Room)
	if err != nil {
		return false, err
	}
	task := room.board.tasks[id]
	return task != nil && !task.done && task.owner.Valid && task.owner.Int64 == member.ID, nil
}

// readAssignedTask returns one open assignment to its current owner, including a task
// they inherited from another lane. It cannot retrieve unrelated transcript messages.
func readAssignedTask(ctx context.Context, scope writeScope, member *participant, id int64) (wire.Value, error) {
	owns, err := ownsOpenTask(ctx, scope.tx, member, id)
	if err != nil {
		return wire.Value{}, err
	}
	if !owns {
		return wire.Value{}, reject("Unknown open task assigned to you")
	}
	rows, err := messagesByID(ctx, scope.tx, member.Room, []int64{id}, scope.now)
	if err != nil {
		return wire.Value{}, err
	}
	if len(rows) == 0 {
		return wire.Value{}, reject("Unknown open task assigned to you")
	}
	if err := recordReadUsage(ctx, scope, member, []string{rows[0].Body}, ""); err != nil {
		return wire.Value{}, err
	}
	return singleField("task", rows[0].fields()), nil
}
