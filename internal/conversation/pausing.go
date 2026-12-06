package conversation

import (
	"context"
	"database/sql"
	"errors"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/fresh"
	"github.com/witseko/agentcy/internal/progress"
	"github.com/witseko/agentcy/internal/wire"
)

// This file pauses and resumes an open conversation. A pause stops the members' writes,
// stops the running fresh runs and stops the task clocks; a resume starts the clocks
// again and relaunches the fresh runs that the pause stopped.

const (
	selectPausedAt  = `SELECT conversation.paused_at FROM conversation WHERE conversation.id = ?`
	setPausedAt     = `UPDATE conversation SET paused_at=? WHERE conversation.id = ?`
	insertPause     = `INSERT INTO conversation_pause (room, started, ended) VALUES (?, ?, ?)`
	markPausedRuns  = `UPDATE assignment SET paused=1 WHERE assignment.room = ? AND assignment.state IN (?, ?, ?)`
	clearPausedRuns = `UPDATE assignment SET paused=0 WHERE assignment.room = ? AND assignment.paused = 1`
	selectPauses    = `SELECT conversation_pause.started, conversation_pause.ended FROM conversation_pause WHERE conversation_pause.room = ? ORDER BY conversation_pause.started`
)

const selectPausedRuns = `SELECT participant.label, assignment.plugin, assignment.state
FROM assignment JOIN participant ON participant.id = assignment.slot
WHERE assignment.room = ? AND assignment.paused = 1 ORDER BY participant.id`

// stoppedRun is a fresh run that a pause marked, as the resume reads it.
type stoppedRun struct {
	name   string
	plugin string
	state  string
}

// checkPauseAuthority refuses a retired member, a worker, and a closed conversation.
func checkPauseAuthority(member *participant) error {
	if member.Retired {
		return reject(retiredError)
	}
	if !canManage(member.Role) {
		return reject("Only a lead or co-lead can pause or resume the conversation")
	}
	if !member.Open {
		return reject(conversationClosed)
	}
	return nil
}

// checkNotPaused refuses a write of a chat while the conversation is paused. The human
// may still write.
func checkNotPaused(member *participant) error {
	if member.paused() && member.Role != roleHuman {
		return reject(conversationPaused)
	}
	return nil
}

// pauseConversation pauses an open conversation as a lead, co-lead or the human, with an
// optional note. It marks the pending fresh runs, which the worker then cancels.
// Repeating it is safe.
func pauseConversation(ctx context.Context, tx *sql.Tx, member *participant, note *string, now int64) (wire.Value, error) {
	if err := checkPauseAuthority(member); err != nil {
		return wire.Value{}, err
	}
	paused := singleField("paused", wire.BoolValue(true))
	if member.paused() {
		return paused, nil
	}
	if note != nil {
		if err := insertNote(ctx, tx, member.Room, member.ID, *note, now); err != nil {
			return wire.Value{}, err
		}
	}
	if err := recordEvent(ctx, tx, member.Room, member.ID, member.Label+" paused the conversation.", now); err != nil {
		return wire.Value{}, err
	}
	if _, err := tx.ExecContext(ctx, setPausedAt, now, member.Room); err != nil {
		return wire.Value{}, err
	}
	pending := progress.PendingStates
	_, err := tx.ExecContext(ctx, markPausedRuns, member.Room, pending[0], pending[1], pending[2])
	return paused, err
}

// resumeConversation resumes a paused conversation as a lead, co-lead or the human, with
// an optional note, and returns the fresh runs that the pause cancelled, which the caller
// relaunches. A marked run that is still pending simply goes on. Repeating it is safe.
func resumeConversation(ctx context.Context, tx *sql.Tx, member *participant, note *string, now int64) (wire.Value, []stoppedRun, error) {
	if err := checkPauseAuthority(member); err != nil {
		return wire.Value{}, nil, err
	}
	resumed := singleField("resumed", wire.BoolValue(true))
	if !member.paused() {
		return resumed, nil, nil
	}
	if err := endPause(ctx, tx, member.Room, member.PausedAt.Int64, now); err != nil {
		return wire.Value{}, nil, err
	}
	if note != nil {
		if err := insertNote(ctx, tx, member.Room, member.ID, *note, now); err != nil {
			return wire.Value{}, nil, err
		}
	}
	if err := recordEvent(ctx, tx, member.Room, member.ID, member.Label+" resumed the conversation.", now); err != nil {
		return wire.Value{}, nil, err
	}
	runs, err := takeStoppedRuns(ctx, tx, member.Room)
	return resumed, runs, err
}

// endPause records the current pause as finished and lets the conversation run.
func endPause(ctx context.Context, tx *sql.Tx, room string, started, now int64) error {
	if _, err := tx.ExecContext(ctx, insertPause, room, started, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, setPausedAt, nil, room)
	return err
}

// takeStoppedRuns clears the pause marks of a room and returns the marked runs that were
// cancelled.
func takeStoppedRuns(ctx context.Context, tx *sql.Tx, room string) ([]stoppedRun, error) {
	rows, err := tx.QueryContext(ctx, selectPausedRuns, room)
	if err != nil {
		return nil, err
	}
	var stopped []stoppedRun
	for rows.Next() {
		var run stoppedRun
		if err := rows.Scan(&run.name, &run.plugin, &run.state); err != nil {
			rows.Close()
			return nil, err
		}
		if run.state == fresh.StateCancelled {
			stopped = append(stopped, run)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, clearPausedRuns, room)
	return stopped, err
}

// resumeStep is the write of one resume: it returns the result, the room, the author of
// relaunch failure events, and the runs to relaunch.
type resumeStep func(ctx context.Context, tx *sql.Tx) (wire.Value, string, int64, []stoppedRun, error)

// relaunchRun starts a new fresh run in the slot of a stopped run.
type relaunchRun func(ctx context.Context, run stoppedRun) (core.Outcome, error)

// resume commits a resume and then relaunches the runs that the pause stopped. A failed
// relaunch does not undo the resume: the core records it as an event, so the team and the
// human see which slot needs a manual relaunch.
func (handler *Handler) resume(ctx context.Context, workspace string, step resumeStep, relaunch relaunchRun, now int64) (core.Outcome, error) {
	var room string
	var actor int64
	var runs []stoppedRun
	result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		value, resumedRoom, author, stopped, stepErr := step(ctx, tx)
		room, actor, runs = resumedRoom, author, stopped
		return value, stepErr
	})
	if err != nil {
		return core.Outcome{}, err
	}
	changed := core.Room{Workspace: workspace, Conversation: room}
	outcome := core.Outcome{Result: result, Notify: []core.Room{changed}}
	relaunched := []wire.Value{}
	for _, run := range runs {
		launched, launchErr := relaunch(ctx, run)
		if launchErr != nil {
			if err := handler.recordRelaunchFailure(ctx, workspace, room, actor, run, launchErr, now); err != nil {
				return core.Outcome{}, err
			}
			continue
		}
		relaunched = append(relaunched, wire.TextValue(run.name))
		outcome.RevokeSessions = append(outcome.RevokeSessions, launched.RevokeSessions...)
	}
	if len(runs) > 0 {
		outcome.Result.Set("relaunched", wire.ListValue(relaunched))
	}
	return outcome, nil
}

// recordRelaunchFailure adds the event of a fresh run that the resume could not relaunch.
// Only a refusal's text reaches the event; another error stays out of the conversation.
func (handler *Handler) recordRelaunchFailure(ctx context.Context, workspace, room string, actor int64, run stoppedRun, cause error, now int64) error {
	reason := "an internal error"
	var refusal *core.Rejection
	if errors.As(cause, &refusal) {
		reason = refusal.Message
	}
	body := "The resume could not relaunch the fresh run for " + run.name + ": " + reason + ". Relaunch it by hand."
	_, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return wire.Value{}, recordEvent(ctx, tx, room, actor, body, now)
	})
	return err
}

// memberResume resumes the conversation of a lead or co-lead and relaunches the stopped
// fresh runs with the caller's own authority.
func (handler *Handler) memberResume(ctx context.Context, workspace string, request *wire.Resume, now int64) (core.Outcome, error) {
	step := func(ctx context.Context, tx *sql.Tx) (wire.Value, string, int64, []stoppedRun, error) {
		member, err := refreshParticipant(ctx, tx, request.Token, false, now)
		if err != nil {
			return wire.Value{}, "", 0, nil, err
		}
		value, runs, err := resumeConversation(ctx, tx, member, request.Note, now)
		return value, member.Room, member.ID, runs, err
	}
	relaunch := func(ctx context.Context, run stoppedRun) (core.Outcome, error) {
		return handler.launch(ctx, workspace, &wire.Launch{
			Workspace: workspace, Token: request.Token, Name: run.name, Plugin: run.plugin, Relaunch: true,
		}, now)
	}
	return handler.resume(ctx, workspace, step, relaunch, now)
}

// operatorResume resumes a conversation for the human and relaunches the stopped fresh
// runs as the human.
func (handler *Handler) operatorResume(ctx context.Context, workspace string, request *wire.OperatorResume, now int64) (core.Outcome, error) {
	step := func(ctx context.Context, tx *sql.Tx) (wire.Value, string, int64, []stoppedRun, error) {
		human, err := writingActor(ctx, tx, request.Conversation)
		if err != nil {
			return wire.Value{}, "", 0, nil, err
		}
		value, runs, err := resumeConversation(ctx, tx, &human.participant, request.Note, now)
		return value, request.Conversation, human.ID, runs, err
	}
	relaunch := func(ctx context.Context, run stoppedRun) (core.Outcome, error) {
		return handler.operatorLaunch(ctx, workspace, &wire.OperatorLaunch{
			ConversationHeader: request.ConversationHeader, Name: run.name, Plugin: run.plugin, Relaunch: true,
		}, now)
	}
	return handler.resume(ctx, workspace, step, relaunch, now)
}

// pauseWindow is one pause of a conversation. end is the current time for a pause that
// has not ended.
type pauseWindow struct {
	start int64
	end   int64
}

// roomPauses reads the pauses of a room in time order, the current one last.
func roomPauses(ctx context.Context, tx *sql.Tx, room string, now int64) ([]pauseWindow, error) {
	var pausedAt sql.NullInt64
	if err := tx.QueryRowContext(ctx, selectPausedAt, room).Scan(&pausedAt); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, selectPauses, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var windows []pauseWindow
	for rows.Next() {
		var window pauseWindow
		if err := rows.Scan(&window.start, &window.end); err != nil {
			return nil, err
		}
		windows = append(windows, window)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if pausedAt.Valid {
		windows = append(windows, pauseWindow{start: pausedAt.Int64, end: max(now, pausedAt.Int64)})
	}
	return windows, nil
}

// pausedDue moves a task's due time later by the paused time between its start and its
// due time, so the task clock runs only while the conversation runs. A pause that begins
// after the moved due time does not count, so an overdue task stays overdue.
func pausedDue(due sql.NullInt64, start int64, windows []pauseWindow) sql.NullInt64 {
	if !due.Valid {
		return due
	}
	deadline := due.Int64
	for _, window := range windows {
		if window.end <= start || window.start >= deadline {
			continue
		}
		deadline += window.end - max(window.start, start)
	}
	return sql.NullInt64{Int64: deadline, Valid: true}
}
