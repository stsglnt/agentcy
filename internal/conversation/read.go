package conversation

import (
	"context"
	"database/sql"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/tokens"
	"github.com/witseko/agentcy/internal/wire"
)

// The select list of a member read. The wake column is "?" for a lead or co-lead, who
// wakes for every message, and the wake predicate for everyone else.
const (
	readColumnsStart = `SELECT message.id, participant.label, message.body, message.kind, recipient.label AS "to", message.reply_to, message.due_minutes, participant.role AS author_role, `
	leaderWake       = `?`
	memberWake       = `message.recipient = ? OR message.recipient IS NULL AND message.kind IS NOT ? AND message.kind IS NOT ?`
	// isolatedWake uses the audience assigned when the message was written.
	isolatedWake   = `(message.recipient = ? OR (message.recipient IS NULL AND message.isolated_broadcast != 0))`
	readColumnsEnd = ` AS wake, blocker_task.id IS NOT NULL AS task_blocker
FROM message JOIN participant ON message.author = participant.id LEFT OUTER JOIN participant AS recipient ON message.recipient = recipient.id LEFT OUTER JOIN message AS blocker_task ON message.kind = ? AND blocker_task.id = message.reply_to AND blocker_task.room = message.room AND blocker_task.kind = ? 
WHERE `
	unreadCondition = `message.room = ? AND message.id > ?`
	othersCondition = ` AND (message.author != ? OR message.kind IN (?, ?) OR message.id <= ?)`
	// isolatedWorkerCatchUpFilter shows a non-leader worker in an isolated room its own
	// messages and the ones that wake it; isolatedWorkerReadFilter only the latter.
	isolatedWorkerCatchUpFilter = ` AND ((message.author = ? AND message.id <= ?) OR ` + isolatedWake + `)`
	isolatedWorkerReadFilter    = ` AND ` + isolatedWake
	readOrder                   = ` ORDER BY message.id
 LIMIT ? OFFSET ?`
	selectLaterWake = `SELECT message.id FROM message WHERE `
)

// unreadFilter is the WHERE condition of a read with its arguments: from cursor zero
// the whole transcript, after it only other members' messages plus events and released
// proposals. In isolated mode non-leader workers only see their own lane and leader
// broadcast tasks/events; superseded messages are omitted when scope.omitSuperseded.
func unreadFilter(member *participant, after int64, scope readScope) (string, []any) {
	return messageFilter(member, after, after == 0, scope)
}

// messageFilter is the WHERE condition of messages after a cursor with its arguments.
// catchUp also shows the reader's own messages, as a read from cursor zero and a join do.
func messageFilter(member *participant, after int64, catchUp bool, scope readScope) (string, []any) {
	condition := unreadCondition
	arguments := []any{member.Room, after}
	if !catchUp {
		condition += othersCondition
		arguments = append(arguments, member.ID, eventKind, kindProposal, member.CatchUpThrough)
	}
	if scope.isolated && !canManage(member.Role) {
		if catchUp || after < member.CatchUpThrough {
			through := member.CatchUpThrough
			if catchUp {
				through = wire.MessageRange.Maximum
			}
			condition += isolatedWorkerCatchUpFilter
			arguments = append(arguments, member.ID, through)
		} else {
			condition += isolatedWorkerReadFilter
		}
		arguments = append(arguments, member.ID)
	}
	if scope.omitSuperseded {
		condition += notSupersededFilter
	}
	return condition, arguments
}

// wakeColumn returns the wake select expression and its arguments.
func wakeColumn(member *participant, scope readScope) (string, []any) {
	if isLeader(member.Role) {
		return leaderWake, []any{true}
	}
	if scope.isolated {
		return isolatedWake, []any{member.ID}
	}
	return memberWake, []any{member.ID, kindBlocker, eventKind}
}

// readRows loads one page plus one row of unread messages.
func readRows(ctx context.Context, tx *sql.Tx, member *participant, after int64, scope readScope) ([]messageRow, error) {
	wake, wakeArguments := wakeColumn(member, scope)
	condition, conditionArguments := unreadFilter(member, after, scope)
	query := readColumnsStart + wake + readColumnsEnd + condition + readOrder
	arguments := append([]any{}, wakeArguments...)
	arguments = append(arguments, kindBlocker, kindTask)
	arguments = append(arguments, conditionArguments...)
	arguments = append(arguments, pageSize+1, 0)
	return queryMessageRows(ctx, tx, query, true, arguments...)
}

// laterWake looks past a full page for a message that wakes a member who is not a lead
// or co-lead. A leader wakes for every message, so a full page always wakes it.
func laterWake(ctx context.Context, tx *sql.Tx, member *participant, after, lastID int64, scope readScope) (bool, error) {
	condition, arguments := unreadFilter(member, after, scope)
	wake, wakeArguments := wakeColumn(member, scope)
	query := selectLaterWake + condition + " AND (" + wake + ") AND message.id > ? LIMIT 1"
	arguments = append(arguments, wakeArguments...)
	arguments = append(arguments, lastID)
	return firstValueSet(ctx, tx, query, arguments...)
}

// readPage returns the full view from cursor zero, and only other members' new messages
// after it, without recording usage (read in repository.py with record_usage=False). It
// also returns the page's typed readiness metadata and message bodies for usage estimation.
// now decides which attached files have expired.
func readPage(ctx context.Context, tx *sql.Tx, member *participant, after, now int64) (core.WaitPage, []string, error) {
	scope, err := loadReadScope(ctx, tx, member.Room, after)
	if err != nil {
		return core.WaitPage{}, nil, err
	}
	rows, err := readRows(ctx, tx, member, after, scope)
	if err != nil {
		return core.WaitPage{}, nil, err
	}
	if err := attachFiles(ctx, tx, rows, now); err != nil {
		return core.WaitPage{}, nil, err
	}
	messages, bodies := messagePage(rows)
	more := len(rows) > pageSize
	hasWake, err := pageHasWake(ctx, tx, member, after, rows, more, scope)
	if err != nil {
		return core.WaitPage{}, nil, err
	}
	cursor := after
	if len(messages) > 0 {
		cursor = rows[len(messages)-1].ID
	}
	result := wire.NewObject()
	result.Set("messages", wire.ListValue(messages))
	result.Set("more", wire.BoolValue(more))
	result.Set("cursor", wire.IntValue(cursor))
	result.Set("wake", wire.BoolValue(hasWake))
	roundFields(result, member.Round, member.RoundDeadline)
	if blockers := taskBlockers(rows[:len(messages)]); len(blockers) > 0 {
		result.Set("_task_blockers", wire.ListValue(blockers))
	}
	if len(messages) > 0 {
		// The shim titles a new task's session with the conversation ID and strips this field.
		result.Set("_conversation", wire.TextValue(member.Room))
	}
	if err := catchUpFields(ctx, tx, member, after, result); err != nil {
		return core.WaitPage{}, nil, err
	}
	if scope.isolated {
		result.Set("isolated", wire.BoolValue(true))
	}
	closed := !member.Open
	if closed {
		result.Set("closed", wire.BoolValue(true))
	}
	paused := member.paused()
	if paused {
		result.Set("paused", wire.BoolValue(true))
	}
	if member.Retired {
		result.Set("retired", wire.BoolValue(true))
	}
	var roundDeadline *int64
	if member.Round.Valid && member.RoundDeadline.Valid {
		deadline := member.RoundDeadline.Int64
		roundDeadline = &deadline
	}
	return core.WaitPage{
		Page:          result,
		Ready:         closed || paused || member.Retired || hasWake,
		HasMessages:   len(messages) > 0,
		EndsSettle:    closed || paused || member.Retired || more,
		RoundDeadline: roundDeadline,
		Filter:        newReaderFilter(member, after, scope.isolated),
	}, bodies, nil
}

// pageHasWake reports whether any row on the page, or any unread row past a full page,
// wakes the reader.
func pageHasWake(ctx context.Context, tx *sql.Tx, member *participant, after int64, rows []messageRow, more bool, scope readScope) (bool, error) {
	for _, row := range rows {
		if row.Wake {
			return true, nil
		}
	}
	if !more {
		return false, nil
	}
	return laterWake(ctx, tx, member, after, rows[len(rows)-1].ID, scope)
}

// taskBlockers lists the IDs of blockers that reply to a task. The shim reads this
// internal key to explain blocked tasks.
func taskBlockers(rows []messageRow) []wire.Value {
	var blockers []wire.Value
	for _, row := range rows {
		if row.TaskBlocker {
			blockers = append(blockers, wire.IntValue(row.ID))
		}
	}
	return blockers
}

// catchUpFields adds the brief, the goals, the role and the roster to a read from cursor zero.
func catchUpFields(ctx context.Context, tx *sql.Tx, member *participant, after int64, result wire.Value) error {
	if after != 0 {
		return nil
	}
	members, err := roster(ctx, tx, member.Room)
	if err != nil {
		return err
	}
	result.Set("brief", wire.TextValue(member.Brief))
	if err := setGoalsField(ctx, tx, member.Room, member.ID, member.Role, result); err != nil {
		return err
	}
	result.Set("role", wire.TextValue(roleLabel(member.Role)))
	result.Set("roster", members)
	return nil
}

// recordReadUsage records the estimated input tokens of a page delivered to a member
// other than the human. brief is "" unless the page carries it.
func recordReadUsage(ctx context.Context, scope writeScope, member *participant, bodies []string, brief string) error {
	readTokens := tokens.EstimateRead(bodies, brief)
	if readTokens <= 0 || member.Role == roleHuman {
		return nil
	}
	snapshot, err := tokens.AddEstimated(ctx, scope.tx, member.Room, member.ID, readTokens, 0, scope.now)
	if err != nil {
		return err
	}
	return scope.book.sync(ctx, scope.workspace, snapshot)
}

// read is a member read that records the usage of the page it returns in scope's store.
func read(ctx context.Context, scope writeScope, member *participant, request *wire.Read) (wire.Value, error) {
	if request.TaskID != nil {
		return readAssignedTask(ctx, scope, member, *request.TaskID)
	}
	page, bodies, err := readPage(ctx, scope.tx, member, request.After, scope.now)
	if err != nil {
		return wire.Value{}, err
	}
	brief := ""
	if request.After == 0 {
		brief = member.Brief
	}
	if err := recordReadUsage(ctx, scope, member, bodies, brief); err != nil {
		return wire.Value{}, err
	}
	return page.Page, nil
}
