package tokens

import (
	"context"
	"database/sql"
	"errors"
)

// SlotSnapshot is one slot's effective token totals with its bound model, ready to be
// copied into the user-level ledger. Model is nil when the slot has none. InputTokens and
// OutputTokens leave out cache tokens, because budgets count input and output only.
type SlotSnapshot struct {
	Room         string
	Slot         int64
	Model        *string
	InputTokens  int64
	OutputTokens int64
	Source       string
	Updated      int64
}

// SlotUsage is one slot's model, budget override and token totals in a conversation, as
// BuildMemberUsage and SumConversationUsage read them (one value of Python's room_usage).
// EstimatedTokens is the bridge estimate and ActualTokens the exact reported or plugin
// total, nil while the estimate is the effective count. InputTokens is uncached input;
// ConversationTokens adds output and both cache counts. HasExact is true once any exact
// usage arrived, even when the larger estimate is the effective count. ContextTokens is
// the context fill at the latest report, nil when none was reported, and ContextWindow
// the reported window size, 0 when unknown. The totals cover every chat the slot held;
// CurrentChat returns them for the slot's current chat only.
type SlotUsage struct {
	Slot                int64
	Model               *string
	TokenBudget         *int64
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	ConversationTokens  int64
	EstimatedTokens     int64
	ActualTokens        *int64
	Source              string
	HasUsage            bool
	HasExact            bool
	ContextTokens       *int64
	ContextWindow       int64
	// counts are the raw counters the totals come from, kept for CurrentChat.
	counts usageCounts
}

// ExactUsage is cumulative usage of one provider session, reported by a participant or a
// fresh-run plugin. InputTokens is uncached input. Session names the provider session the
// counts belong to; an empty Session uses defaultSession. A non-nil Model also binds the
// slot to that model.
type ExactUsage struct {
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	Source              string
	Session             string
	Model               *string
}

// defaultSession is the session key of exact usage reported without one.
const defaultSession = "default"

// usageCounts are a slot's estimated counters from participant_usage and its exact
// counters summed over session_usage. The exact counters are null without sessions.
// The previous counters are the part of each counter that earlier chats of the slot
// spent, as ResetSeatUsage saved them at the latest reinvite.
type usageCounts struct {
	estimatedInput      int64
	estimatedOutput     int64
	reportedInput       sql.NullInt64
	reportedOutput      sql.NullInt64
	reportedCacheRead   sql.NullInt64
	reportedCacheCreate sql.NullInt64
	reportedSource      sql.NullString
	previous            previousCounts
}

// previousCounts are the counters of the earlier chats of a slot.
type previousCounts struct {
	estimatedInput  int64
	estimatedOutput int64
	input           int64
	output          int64
	cacheRead       int64
	cacheCreation   int64
}

// currentChat returns the counts without the part that earlier chats spent.
func (counts usageCounts) currentChat() usageCounts {
	current := counts
	current.estimatedInput -= counts.previous.estimatedInput
	current.estimatedOutput -= counts.previous.estimatedOutput
	current.reportedInput.Int64 -= counts.previous.input
	current.reportedOutput.Int64 -= counts.previous.output
	current.reportedCacheRead.Int64 -= counts.previous.cacheRead
	current.reportedCacheCreate.Int64 -= counts.previous.cacheCreation
	current.previous = previousCounts{}
	return current
}

// effectiveCounts are the token counts a slot shows, with their source.
type effectiveCounts struct {
	input         int64
	output        int64
	cacheRead     int64
	cacheCreation int64
	source        string
	hasExact      bool
}

// effectiveTotals returns the exact counts when their total (cache included) is at least
// the estimated total, and the estimate otherwise: the estimate is a lower bound.
func effectiveTotals(counts usageCounts) effectiveCounts {
	estimated := effectiveCounts{
		input:    counts.estimatedInput,
		output:   counts.estimatedOutput,
		source:   SourceEstimated,
		hasExact: counts.reportedInput.Valid,
	}
	if !counts.reportedInput.Valid {
		return estimated
	}
	exact := effectiveCounts{
		input:         counts.reportedInput.Int64,
		output:        counts.reportedOutput.Int64,
		cacheRead:     counts.reportedCacheRead.Int64,
		cacheCreation: counts.reportedCacheCreate.Int64,
		source:        counts.reportedSource.String,
		hasExact:      true,
	}
	exactTotal := exact.input + exact.output + exact.cacheRead + exact.cacheCreation
	if exactTotal >= estimated.input+estimated.output {
		return exact
	}
	return estimated
}

// slotSessionTotals sums each slot's session_usage rows and takes the source of its most
// recently updated session. It is joined as "reported" on the slot.
const slotSessionTotals = `
LEFT OUTER JOIN (
	SELECT session_usage.slot AS slot, sum(session_usage.input_tokens) AS input_tokens,
		sum(session_usage.output_tokens) AS output_tokens,
		sum(session_usage.cache_read_tokens) AS cache_read_tokens,
		sum(session_usage.cache_creation_tokens) AS cache_creation_tokens,
		(SELECT latest.source FROM session_usage AS latest WHERE latest.slot = session_usage.slot
			ORDER BY latest.updated DESC, latest.rowid DESC LIMIT 1) AS source
	FROM session_usage GROUP BY session_usage.slot
) AS reported ON reported.slot = participant.id`

const selectSlotSnapshot = `
SELECT participant_usage.room, participant_usage.slot, participant_usage.estimated_input,
	participant_usage.estimated_output, reported.input_tokens, reported.output_tokens,
	reported.cache_read_tokens, reported.cache_creation_tokens, reported.source,
	participant_usage.updated, participant.model
FROM participant_usage JOIN participant ON participant.id = participant_usage.slot` + slotSessionTotals + `
WHERE participant_usage.slot = ?`

// ReadSlotSnapshot returns one slot's effective usage and bound model, or nil when the
// slot has no usage row.
func ReadSlotSnapshot(ctx context.Context, tx *sql.Tx, slot int64) (*SlotSnapshot, error) {
	var snapshot SlotSnapshot
	var counts usageCounts
	var model sql.NullString
	err := tx.QueryRowContext(ctx, selectSlotSnapshot, slot).Scan(
		&snapshot.Room, &snapshot.Slot, &counts.estimatedInput, &counts.estimatedOutput,
		&counts.reportedInput, &counts.reportedOutput, &counts.reportedCacheRead,
		&counts.reportedCacheCreate, &counts.reportedSource, &snapshot.Updated, &model)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	effective := effectiveTotals(counts)
	snapshot.InputTokens, snapshot.OutputTokens, snapshot.Source = effective.input, effective.output, effective.source
	if model.Valid {
		snapshot.Model = &model.String
	}
	return &snapshot, nil
}

const upsertEstimated = `
INSERT INTO participant_usage (slot, room, estimated_input, estimated_output, source, updated)
VALUES (?, ?, ?, ?, 'estimated', ?)
ON CONFLICT (slot) DO UPDATE SET
	estimated_input = participant_usage.estimated_input + ?,
	estimated_output = participant_usage.estimated_output + ?,
	updated = ?`

// AddEstimated adds bridge-estimated input and output tokens to a slot and returns its
// snapshot. It does nothing and returns nil when both counts are zero or less.
func AddEstimated(ctx context.Context, tx *sql.Tx, room string, slot, inputTokens, outputTokens, now int64) (*SlotSnapshot, error) {
	if inputTokens <= 0 && outputTokens <= 0 {
		return nil, nil
	}
	_, err := tx.ExecContext(ctx, upsertEstimated, slot, room, inputTokens, outputTokens, now, inputTokens, outputTokens, now)
	if err != nil {
		return nil, err
	}
	return ReadSlotSnapshot(ctx, tx, slot)
}

// touchUsageRow makes sure the slot has a participant_usage row, which marks it as having
// usage and holds its estimate and last update time.
const touchUsageRow = `
INSERT INTO participant_usage (slot, room, estimated_input, estimated_output, source, updated)
VALUES (?, ?, 0, 0, ?, ?)
ON CONFLICT (slot) DO UPDATE SET updated = excluded.updated`

// upsertSessionUsage keeps the largest count of each column, so a lower report in the
// same session never shrinks it.
const upsertSessionUsage = `
INSERT INTO session_usage (slot, session, room, input_tokens, output_tokens,
	cache_read_tokens, cache_creation_tokens, source, updated)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (slot, session) DO UPDATE SET
	input_tokens = max(session_usage.input_tokens, excluded.input_tokens),
	output_tokens = max(session_usage.output_tokens, excluded.output_tokens),
	cache_read_tokens = max(session_usage.cache_read_tokens, excluded.cache_read_tokens),
	cache_creation_tokens = max(session_usage.cache_creation_tokens, excluded.cache_creation_tokens),
	source = excluded.source,
	updated = excluded.updated`

// resetSeatUsage saves the slot's current counters as the counters of its earlier
// chats. The estimated counters and session_usage rows stay, so the slot snapshot, the
// ledger and the conversation total keep counting them.
const resetSeatUsage = `
UPDATE participant_usage SET
	previous_estimated_input = estimated_input,
	previous_estimated_output = estimated_output,
	previous_input_tokens = coalesce((SELECT sum(input_tokens) FROM session_usage WHERE session_usage.slot = participant_usage.slot), 0),
	previous_output_tokens = coalesce((SELECT sum(output_tokens) FROM session_usage WHERE session_usage.slot = participant_usage.slot), 0),
	previous_cache_read_tokens = coalesce((SELECT sum(cache_read_tokens) FROM session_usage WHERE session_usage.slot = participant_usage.slot), 0),
	previous_cache_creation_tokens = coalesce((SELECT sum(cache_creation_tokens) FROM session_usage WHERE session_usage.slot = participant_usage.slot), 0)
WHERE participant_usage.slot = ?`

// ResetSeatUsage starts the slot's per-seat usage from zero for a new chat on the seat.
// The conversation total and the ledger still count what earlier chats spent.
func ResetSeatUsage(ctx context.Context, tx *sql.Tx, slot int64) error {
	_, err := tx.ExecContext(ctx, resetSeatUsage, slot)
	return err
}

// RecordExact stores exact cumulative usage of one session of a slot and returns the
// slot's snapshot. Sessions of a slot add up; within a session each count keeps its
// largest reported value.
func RecordExact(ctx context.Context, tx *sql.Tx, room string, slot int64, usage ExactUsage, now int64) (*SlotSnapshot, error) {
	if usage.Model != nil {
		if err := setParticipantModel(ctx, tx, slot, *usage.Model); err != nil {
			return nil, err
		}
	}
	session := usage.Session
	if session == "" {
		session = defaultSession
	}
	if _, err := tx.ExecContext(ctx, touchUsageRow, slot, room, usage.Source, now); err != nil {
		return nil, err
	}
	_, err := tx.ExecContext(ctx, upsertSessionUsage,
		slot, session, room, usage.InputTokens, usage.OutputTokens,
		usage.CacheReadTokens, usage.CacheCreationTokens, usage.Source, now)
	if err != nil {
		return nil, err
	}
	return ReadSlotSnapshot(ctx, tx, slot)
}

// SetMemberBudget updates a participant's model and per-conversation starting budget,
// each only when given, and returns the slot's snapshot.
func SetMemberBudget(ctx context.Context, tx *sql.Tx, slot int64, model *string, tokenBudget *int64) (*SlotSnapshot, error) {
	if model != nil {
		if err := setParticipantModel(ctx, tx, slot, *model); err != nil {
			return nil, err
		}
	}
	if tokenBudget != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE participant SET token_budget = ? WHERE id = ?", *tokenBudget, slot); err != nil {
			return nil, err
		}
	}
	return ReadSlotSnapshot(ctx, tx, slot)
}

// setParticipantModel binds a participant to a model.
func setParticipantModel(ctx context.Context, tx *sql.Tx, slot int64, model string) error {
	_, err := tx.ExecContext(ctx, "UPDATE participant SET model = ? WHERE id = ?", model, slot)
	return err
}

const selectRoomUsage = `
SELECT participant.id, participant.model, participant.token_budget, assignment.plugin,
	participant_usage.estimated_input, participant_usage.estimated_output,
	participant_usage.source, reported.input_tokens, reported.output_tokens,
	reported.cache_read_tokens, reported.cache_creation_tokens, reported.source,
	participant.context_tokens, participant.context_window,
	participant_usage.previous_estimated_input, participant_usage.previous_estimated_output,
	participant_usage.previous_input_tokens, participant_usage.previous_output_tokens,
	participant_usage.previous_cache_read_tokens, participant_usage.previous_cache_creation_tokens
FROM participant
LEFT OUTER JOIN participant_usage ON participant_usage.slot = participant.id
LEFT OUTER JOIN assignment ON assignment.slot = participant.id` + slotSessionTotals + `
WHERE participant.room = ?`

// RoomUsage returns the usage of every slot of a conversation, in the order SQLite gives
// (Python's room_usage has no ORDER BY either; callers look slots up by number).
func RoomUsage(ctx context.Context, tx *sql.Tx, room string) ([]SlotUsage, error) {
	rows, err := tx.QueryContext(ctx, selectRoomUsage, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	slots := []SlotUsage{}
	for rows.Next() {
		slot, err := scanSlotUsage(rows)
		if err != nil {
			return nil, err
		}
		slots = append(slots, slot)
	}
	return slots, rows.Err()
}

// scanSlotUsage reads one row of selectRoomUsage.
func scanSlotUsage(rows *sql.Rows) (SlotUsage, error) {
	var slot SlotUsage
	var model, plugin, source sql.NullString
	var budget, estimatedInput, estimatedOutput, contextTokens, contextWindow sql.NullInt64
	var counts usageCounts
	var previous [6]sql.NullInt64
	err := rows.Scan(&slot.Slot, &model, &budget, &plugin, &estimatedInput, &estimatedOutput, &source,
		&counts.reportedInput, &counts.reportedOutput, &counts.reportedCacheRead,
		&counts.reportedCacheCreate, &counts.reportedSource, &contextTokens, &contextWindow,
		&previous[0], &previous[1], &previous[2], &previous[3], &previous[4], &previous[5])
	if err != nil {
		return slot, err
	}
	if contextTokens.Valid {
		slot.ContextTokens = &contextTokens.Int64
	}
	slot.ContextWindow = contextWindow.Int64
	// Python: row["model"] or row["plugin"].
	if model.Valid && model.String != "" {
		slot.Model = &model.String
	} else if plugin.Valid {
		slot.Model = &plugin.String
	}
	if budget.Valid {
		slot.TokenBudget = &budget.Int64
	}
	slot.Source = SourceEstimated
	slot.HasUsage = source.Valid
	if !slot.HasUsage {
		return slot, nil
	}
	counts.estimatedInput, counts.estimatedOutput = estimatedInput.Int64, estimatedOutput.Int64
	counts.previous = previousCounts{
		estimatedInput: previous[0].Int64, estimatedOutput: previous[1].Int64,
		input: previous[2].Int64, output: previous[3].Int64,
		cacheRead: previous[4].Int64, cacheCreation: previous[5].Int64,
	}
	slot.counts = counts
	setTotals(&slot, counts)
	return slot, nil
}

// CurrentChat returns the slot's usage without what its earlier chats spent: the usage of
// the chat that holds the seat now.
func (slot SlotUsage) CurrentChat() SlotUsage {
	if !slot.HasUsage {
		return slot
	}
	current := slot
	current.ActualTokens = nil
	setTotals(&current, slot.counts.currentChat())
	return current
}

// setTotals fills the token totals of a slot that has usage from its counters.
func setTotals(slot *SlotUsage, counts usageCounts) {
	effective := effectiveTotals(counts)
	slot.InputTokens, slot.OutputTokens, slot.Source = effective.input, effective.output, effective.source
	slot.CacheReadTokens, slot.CacheCreationTokens = effective.cacheRead, effective.cacheCreation
	slot.HasExact = effective.hasExact
	slot.ConversationTokens = slot.InputTokens + slot.OutputTokens + slot.CacheReadTokens + slot.CacheCreationTokens
	slot.EstimatedTokens = counts.estimatedInput + counts.estimatedOutput
	if slot.Source != SourceEstimated {
		actual := slot.ConversationTokens
		slot.ActualTokens = &actual
	}
}
