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
	// isolatedWake wakes a non-leader worker in an isolated room for a message addressed
	// to it, or an unaddressed task or event from a leader or the human. Its arguments
	// come from isolatedWakeArguments.
	isolatedWake   = `(message.recipient = ? OR (message.recipient IS NULL AND participant.role IN (?, ?, ?) AND message.kind IN (?, ?)))`
	readColumnsEnd = ` AS wake, blocker_task.id IS NOT NULL AS task_blocker 
FROM message JOIN participant ON message.author = participant.id LEFT OUTER JOIN participant AS recipient ON message.recipient = recipient.id LEFT OUTER JOIN message AS blocker_task ON message.kind = ? AND blocker_task.id = message.reply_to AND blocker_task.room = message.room AND blocker_task.kind = ? 
WHERE `
	unreadCondition = `message.room = ? AND message.id > ?`
	othersCondition = ` AND (message.author != ? OR message.kind IN (?, ?))`
	// isolatedWorkerCatchUpFilter shows a non-leader worker in an isolated room its own
	// messages and the ones that wake it; isolatedWorkerReadFilter only the latter.
	isolatedWorkerCatchUpFilter = ` AND (message.author = ? OR ` + isolatedWake + `)`
	isolatedWorkerReadFilter    = ` AND ` + isolatedWake
	notSupersededFilter         = ` AND NOT EXISTS (SELECT 1 FROM message AS superseding WHERE superseding.room = message.room AND superseding.supersedes = message.id)`
	readOrder                   = ` ORDER BY message.id
 LIMIT ? OFFSET ?`
	memberWakeFilter   = ` AND (message.recipient = ? OR message.recipient IS NULL AND message.kind IS NOT ? AND message.kind IS NOT ?)`
	selectLaterWakeKey = `SELECT message.id 
FROM message 
WHERE `
	selectLaterWakeJoined = `SELECT message.id
FROM message JOIN participant ON message.author = participant.id
WHERE `
)

// isolatedWakeArguments returns the arguments of isolatedWake for the worker memberID.
func isolatedWakeArguments(memberID int64) []any {
	return []any{memberID, roleLead, roleCoLead, roleHuman, kindTask, eventKind}
}

// unreadFilter is the WHERE condition of a read with its arguments: from cursor zero
// the whole transcript, after it only other members' messages plus events and released
// proposals. In isolated mode non-leader workers only see their own lane and leader
// broadcast tasks/events; superseded messages are omitted when scope.omitSuperseded.
func unreadFilter(member *participant, after int64, scope readScope) (string, []any) {
	condition := unreadCondition
	arguments := []any{member.Room, after}
	if after != 0 {
		condition += othersCondition
		arguments = append(arguments, member.ID, eventKind, kindProposal)
	}
	if scope.isolated && !canManage(member.Role) {
		if after == 0 {
			condition += isolatedWorkerCatchUpFilter
			arguments = append(arguments, member.ID)
		} else {
			condition += isolatedWorkerReadFilter
		}
		arguments = append(arguments, isolatedWakeArguments(member.ID)...)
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
		return isolatedWake, isolatedWakeArguments(member.ID)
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
	if scope.isolated {
		query := selectLaterWakeJoined + condition + isolatedWorkerReadFilter + " AND message.id > ?\n LIMIT ? OFFSET ?"
		arguments = append(arguments, isolatedWakeArguments(member.ID)...)
		arguments = append(arguments, lastID, 1, 0)
		return firstValueSet(ctx, tx, query, arguments...)
	}
	query := selectLaterWakeKey + condition + memberWakeFilter + " AND message.id > ?\n LIMIT ? OFFSET ?"
	arguments = append(arguments, member.ID, kindBlocker, eventKind, lastID, 1, 0)
	return firstValueSet(ctx, tx, query, arguments...)
}

// readPage returns the full view from cursor zero, and only other members' new messages
// after it, without recording usage (read in repository.py with record_usage=False). It
// also returns the page's typed readiness metadata and message bodies for usage estimation.
// A page of an isolated room ends with the kb_deltas from deltas.
func readPage(ctx context.Context, tx *sql.Tx, member *participant, after int64, deltas kbDeltas) (core.WaitPage, []string, error) {
	scope, err := loadReadScope(ctx, tx, member.Room, after)
	if err != nil {
		return core.WaitPage{}, nil, err
	}
	rows, err := readRows(ctx, tx, member, after, scope)
	if err != nil {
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
	if member.Retired {
		result.Set("retired", wire.BoolValue(true))
	}
	if scope.isolated {
		if err := deltas.attach(ctx, tx, member, after == 0, result); err != nil {
			return core.WaitPage{}, nil, err
		}
	}
	var roundDeadline *int64
	if member.Round.Valid && member.RoundDeadline.Valid {
		deadline := member.RoundDeadline.Int64
		roundDeadline = &deadline
	}
	return core.WaitPage{
		Page:          result,
		Ready:         closed || member.Retired || hasWake,
		HasMessages:   len(messages) > 0,
		EndsSettle:    closed || member.Retired || more,
		RoundDeadline: roundDeadline,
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

// catchUpFields adds the brief, the role and the roster to a read from cursor zero.
func catchUpFields(ctx context.Context, tx *sql.Tx, member *participant, after int64, result wire.Value) error {
	if after != 0 {
		return nil
	}
	members, err := roster(ctx, tx, member.Room)
	if err != nil {
		return err
	}
	result.Set("brief", wire.TextValue(member.Brief))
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

// read is a member read that records the usage and the delivered kb_deltas of the page
// it returns.
func (handler *Handler) read(ctx context.Context, tx *sql.Tx, member *participant, request *wire.Read, now int64) (wire.Value, error) {
	page, bodies, err := readPage(ctx, tx, member, request.After, handler.kbDeltas(request.Workspace))
	if err != nil {
		return wire.Value{}, err
	}
	brief := ""
	if request.After == 0 {
		brief = member.Brief
	}
	scope := writeScope{tx: tx, book: handler.book, workspace: request.Workspace, now: now}
	if err := recordReadUsage(ctx, scope, member, bodies, brief); err != nil {
		return wire.Value{}, err
	}
	return page.Page, recordKBDelivery(ctx, tx, member.ID, page.Page)
}
