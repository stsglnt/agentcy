package conversation

import (
	"context"
	"database/sql"

	"github.com/witseko/agentcy/internal/wire"
)

// goalRow is the current goal of one slot, with the names of its member and its author.
// A NULL slot is the team goal.
type goalRow struct {
	slot    sql.NullInt64
	member  sql.NullString
	retired bool
	text    string
	state   string
	author  string
	updated int64
	// message is the ID of the latest goal message, so a note can reply to it.
	message int64
}

// value describes the goal in field order: the member (left out for the team goal), the
// text, the state, the author, the update time and the latest goal message.
func (goal *goalRow) value() wire.Value {
	entry := wire.NewObject()
	if goal.member.Valid {
		entry.Set("member", wire.TextValue(goal.member.String))
	}
	entry.Set("text", wire.TextValue(goal.text))
	entry.Set("state", wire.TextValue(goal.state))
	entry.Set("author", wire.TextValue(goal.author))
	entry.Set("updated", wire.IntValue(goal.updated))
	entry.Set("message", wire.IntValue(goal.message))
	return entry
}

// selectGoals lists the goals of a room: the team goal first, then by slot.
const selectGoals = `SELECT goal.slot, subject.label, subject.retired, goal.body, goal.state, writer.label, goal.updated, goal.message
FROM goal LEFT OUTER JOIN participant AS subject ON subject.id = goal.slot JOIN participant AS writer ON writer.id = goal.author
WHERE goal.room = ? ORDER BY goal.slot IS NOT NULL, goal.slot`

// loadGoals reads every goal of a room.
func loadGoals(ctx context.Context, tx *sql.Tx, room string) ([]goalRow, error) {
	rows, err := tx.QueryContext(ctx, selectGoals, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var goals []goalRow
	for rows.Next() {
		var goal goalRow
		var retired sql.NullBool
		if err := rows.Scan(&goal.slot, &goal.member, &retired, &goal.text, &goal.state, &goal.author, &goal.updated, &goal.message); err != nil {
			return nil, err
		}
		goal.retired = retired.Bool
		goals = append(goals, goal)
	}
	return goals, rows.Err()
}

// findGoal returns the goal of a slot (NULL for the team goal), or nil when it has none.
func findGoal(ctx context.Context, tx *sql.Tx, room string, slot sql.NullInt64) (*goalRow, error) {
	goals, err := loadGoals(ctx, tx, room)
	if err != nil {
		return nil, err
	}
	for index := range goals {
		if goals[index].slot == slot {
			return &goals[index], nil
		}
	}
	return nil, nil
}

// goalsValue builds the goals a reader sees: team, and for a lead, a co-lead or the human
// members (a list with every goal of a member that is not retired); for a worker mine
// (its own goal) only. It is empty when the reader sees no goal.
func goalsValue(goals []goalRow, reader int64, role int64) wire.Value {
	result := wire.NewObject()
	var members []wire.Value
	for index := range goals {
		goal := &goals[index]
		switch {
		case !goal.slot.Valid:
			result.Set("team", goal.value())
		case canManage(role):
			if !goal.retired {
				members = append(members, goal.value())
			}
		case goal.slot.Int64 == reader:
			result.Set("mine", goal.value())
		}
	}
	if len(members) > 0 {
		result.Set("members", wire.ListValue(members))
	}
	return result
}

// setGoalsField adds goals to a join result or a read from cursor zero when the reader
// sees any goal.
func setGoalsField(ctx context.Context, tx *sql.Tx, room string, reader, role int64, result wire.Value) error {
	goals, err := loadGoals(ctx, tx, room)
	if err != nil {
		return err
	}
	if visible := goalsValue(goals, reader, role); len(visible.Keys()) > 0 {
		result.Set("goals", visible)
	}
	return nil
}

// goalsBySlot indexes the goals that a status shows by slot, with the team goal under the
// zero slot. In an isolated conversation a worker sees only the team goal and its own.
func goalsBySlot(goals []goalRow, reader *participant, isolated bool) map[int64]*goalRow {
	visible := map[int64]*goalRow{}
	for index := range goals {
		goal := &goals[index]
		if isolated && !canManage(reader.Role) && goal.slot.Valid && goal.slot.Int64 != reader.ID {
			continue
		}
		visible[goal.slot.Int64] = goal
	}
	return visible
}

// statusGoalFields adds goal and goal_state to a status object when the goal exists.
func statusGoalFields(entry wire.Value, goal *goalRow) {
	if goal == nil {
		return
	}
	entry.Set("goal", wire.TextValue(goal.text))
	entry.Set("goal_state", wire.TextValue(goal.state))
}
