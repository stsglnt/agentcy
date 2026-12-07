package conversation

import (
	"context"
	"database/sql"
	"slices"

	"github.com/witseko/agentcy/internal/wire"
)

// A goal states an outcome that lasts longer than a task. A conversation has at most one
// team goal and one goal for each member. Only a lead, a co-lead or the human changes a
// goal, with set_goal or operator_set_goal. Each change writes the goal row and a goal
// message in one transaction, so the transcript keeps every revision and its author.

// kindGoal is the kind of the message that records a goal change. Only the goal rules
// write it, because wire.PostKinds does not list it.
const kindGoal = "goal"

// The states of a goal. The core tracks no other progress.
const (
	goalActive  = "active"
	goalMet     = "met"
	goalDropped = "dropped"
)

// goalClearedBody is the body of the goal message that clears a goal.
const goalClearedBody = "cleared"

// goalChange is one validated set_goal or operator_set_goal request. A nil member is the
// team goal, an empty text clears the goal, and a nil state means active.
type goalChange struct {
	member *string
	text   string
	state  *string
}

// goalSubject resolves the slot that a goal belongs to: NULL for the team goal, else a
// joined or invited member of the conversation, never the human and never a retired one.
func goalSubject(ctx context.Context, tx *sql.Tx, room string, member *string) (sql.NullInt64, string, error) {
	if member == nil {
		return sql.NullInt64{}, "", nil
	}
	slots, err := roomSlots(ctx, tx, selectRoomSlots, room)
	if err != nil {
		return sql.NullInt64{}, "", err
	}
	target := findSlot(slots, *member)
	switch {
	case target == nil:
		return sql.NullInt64{}, "", reject(unknownParticipant)
	case target.role == roleHuman:
		return sql.NullInt64{}, "", rejectf("Cannot set a goal for %s", humanLabel)
	case target.retired:
		return sql.NullInt64{}, "", rejectf("Participant is retired: %s", target.label)
	}
	return sql.NullInt64{Int64: target.id, Valid: true}, target.label, nil
}

// setGoal sets, changes or clears a goal as actor and returns the result. A change that
// leaves the goal as it is, such as a retry, writes no message. The last change wins,
// whoever made the earlier one.
func setGoal(ctx context.Context, scope writeScope, actor *participant, change goalChange) (wire.Value, error) {
	if err := checkManager(actor, "Only a lead, co-lead or the human can set goals"); err != nil {
		return wire.Value{}, err
	}
	if err := checkNotPaused(actor); err != nil {
		return wire.Value{}, err
	}
	state := goalActive
	if change.state != nil {
		state = *change.state
	}
	if !slices.Contains(wire.GoalStates, state) {
		return wire.Value{}, reject("Invalid goal state")
	}
	subject, label, err := goalSubject(ctx, scope.tx, actor.Room, change.member)
	if err != nil {
		return wire.Value{}, err
	}
	current, err := findGoal(ctx, scope.tx, actor.Room, subject)
	if err != nil {
		return wire.Value{}, err
	}
	if change.text == "" {
		return clearGoal(ctx, scope, actor, subject, current)
	}
	if current != nil && current.text == change.text && current.state == state {
		return goalResult(current.message, current), nil
	}
	messageID, err := writeGoalMessage(ctx, scope, actor, subject, state+": "+change.text)
	if err != nil {
		return wire.Value{}, err
	}
	next := &goalRow{
		slot: subject, member: sql.NullString{String: label, Valid: subject.Valid},
		text: change.text, state: state, author: actor.Label, updated: scope.now, message: messageID,
	}
	if err := saveGoal(ctx, scope.tx, actor, subject, next, current != nil); err != nil {
		return wire.Value{}, err
	}
	return goalResult(messageID, next), nil
}

// clearGoal removes a goal and records the clearing. Clearing a goal that is not set
// changes nothing, so a retry succeeds.
func clearGoal(ctx context.Context, scope writeScope, actor *participant, subject sql.NullInt64, current *goalRow) (wire.Value, error) {
	result := singleField("cleared", wire.BoolValue(true))
	if current == nil {
		return result, nil
	}
	messageID, err := writeGoalMessage(ctx, scope, actor, subject, goalClearedBody)
	if err != nil {
		return wire.Value{}, err
	}
	if _, err := scope.tx.ExecContext(ctx, deleteGoal, actor.Room, subject); err != nil {
		return wire.Value{}, err
	}
	result.Set("message_id", wire.IntValue(messageID))
	return result, nil
}

// writeGoalMessage stores a goal message from actor to the goal's member. A team goal has
// no addressee, and in an isolated conversation it reaches every worker.
func writeGoalMessage(ctx context.Context, scope writeScope, actor *participant, subject sql.NullInt64, body string) (int64, error) {
	number, err := recordMessage(ctx, scope, actor, postContent{
		body: body, kind: sql.NullString{String: kindGoal, Valid: true}, recipient: subject,
	})
	return number.Int64, err
}

const (
	insertGoal = `INSERT INTO goal (room, slot, body, state, author, message, updated) VALUES (?, ?, ?, ?, ?, ?, ?)`
	updateGoal = `UPDATE goal SET body = ?, state = ?, author = ?, message = ?, updated = ? WHERE room = ? AND slot IS ?`
	deleteGoal = `DELETE FROM goal WHERE room = ? AND slot IS ?`
)

// saveGoal stores the current goal of a slot: it replaces the row when one exists.
func saveGoal(ctx context.Context, tx *sql.Tx, actor *participant, subject sql.NullInt64, next *goalRow, exists bool) error {
	var err error
	if exists {
		_, err = tx.ExecContext(ctx, updateGoal, next.text, next.state, actor.ID, next.message, next.updated, actor.Room, subject)
	} else {
		_, err = tx.ExecContext(ctx, insertGoal, actor.Room, subject, next.text, next.state, actor.ID, next.message, next.updated)
	}
	return err
}

// goalResult is the answer of a set_goal that left a goal in place.
func goalResult(messageID int64, goal *goalRow) wire.Value {
	result := singleField("message_id", wire.IntValue(messageID))
	result.Set("goal", goal.value())
	return result
}
