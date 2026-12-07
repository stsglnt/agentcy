package conversation

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/witseko/agentcy/internal/tokens"
	"github.com/witseko/agentcy/internal/wire"
)

const selectInitialMessagesPrefix = `SELECT message.id, participant.label, message.body, message.kind, recipient.label AS "to", message.reply_to, message.due_minutes, participant.role AS author_role
FROM message JOIN participant ON message.author = participant.id LEFT OUTER JOIN participant AS recipient ON message.recipient = recipient.id 
WHERE `

// joinedMember is the new member that initialMessages records the first read for.
// checkpoint is the message ID of the slot's checkpoint, 0 when it has none.
type joinedMember struct {
	room       string
	id         int64
	role       int64
	workspace  string
	brief      string
	checkpoint int64
}

// initialMessages loads the first page of existing messages on join and records the
// estimated input tokens of the brief and that page once. A slot that joins from its
// checkpoint gets checkpoint and open_tasks first, and a page that starts after the
// checkpoint and still shows its own messages, which the new chat has not seen;
// open_tasks previews the slot's open tasks that are not on that page. It sets messages,
// cursor and more on result, in that order.
func initialMessages(ctx context.Context, tx *sql.Tx, book *usageBook, member joinedMember, result wire.Value, now int64) error {
	rejoin, err := loadRejoinContext(ctx, tx, member, now)
	if err != nil {
		return err
	}
	if rejoin == nil {
		member.checkpoint = 0
	}
	scope, err := loadReadScope(ctx, tx, member.room, member.checkpoint)
	if err != nil {
		return err
	}
	query, arguments := initialMessagesQuery(member, scope)
	rows, err := queryMessageRows(ctx, tx, query, false, arguments...)
	if err != nil {
		return err
	}
	if err := attachFiles(ctx, tx, rows, now); err != nil {
		return err
	}
	messages, bodies := messagePage(rows)
	if rejoin != nil {
		if err := rejoin.loadOpenTasks(ctx, tx, member, rows[:len(messages)], now); err != nil {
			return err
		}
		bodies = append(bodies, rejoin.set(result)...)
		if len(rows) > pageSize {
			last, err := lastRoomMessage(ctx, tx, member.room)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE participant SET catch_up_through = ? WHERE id = ?", last, member.id); err != nil {
				return err
			}
		}
	}
	if err := recordJoinUsage(ctx, tx, book, member, bodies, now); err != nil {
		return err
	}
	cursor := member.checkpoint
	if len(messages) > 0 {
		cursor = rows[len(messages)-1].ID
	}
	result.Set("messages", wire.ListValue(messages))
	result.Set("cursor", wire.IntValue(cursor))
	result.Set("more", wire.BoolValue(len(rows) > pageSize))
	if scope.isolated {
		result.Set("isolated", wire.BoolValue(true))
	}
	return nil
}

// recordJoinUsage records the estimated input tokens of the brief and the bodies that a
// join delivers.
func recordJoinUsage(ctx context.Context, tx *sql.Tx, book *usageBook, member joinedMember, bodies []string, now int64) error {
	readTokens := tokens.EstimateRead(bodies, member.brief)
	if readTokens <= 0 {
		return nil
	}
	snapshot, err := tokens.AddEstimated(ctx, tx, member.room, member.id, readTokens, 0, now)
	if err != nil {
		return err
	}
	return book.sync(ctx, member.workspace, snapshot)
}

// initialMessagesQuery builds the join-time message query honoring isolated visibility
// and supersedes compaction. It reads from the member's checkpoint, or from cursor zero,
// and shows the member's own messages either way.
func initialMessagesQuery(member joinedMember, scope readScope) (string, []any) {
	reader := participant{Room: member.room, ID: member.id, Role: member.role}
	filter, arguments := messageFilter(&reader, member.checkpoint, true, scope)
	return selectInitialMessagesPrefix + filter + readOrder, append(arguments, pageSize+1, 0)
}

// queryMessageRows runs a message query. withFlags tells whether it also selects the
// wake and task_blocker columns of a member read.
func queryMessageRows(ctx context.Context, tx *sql.Tx, query string, withFlags bool, arguments ...any) ([]messageRow, error) {
	rows, err := tx.QueryContext(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []messageRow
	for rows.Next() {
		var row messageRow
		targets := []any{&row.ID, &row.Label, &row.Body, &row.Kind, &row.To, &row.ReplyTo, &row.DueMinutes, &row.AuthorRole}
		var wake sql.NullBool
		if withFlags {
			targets = append(targets, &wake, &row.TaskBlocker)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row.Wake = wake.Valid && wake.Bool
		result = append(result, row)
	}
	return result, rows.Err()
}

const selectOpenRoomByInvite = `SELECT conversation.id, conversation.brief, conversation.round, conversation.round_deadline 
FROM conversation 
WHERE conversation.open_invite_hash = ? AND conversation.open = ?`

const selectMemberLabels = `SELECT participant.label 
FROM participant 
WHERE participant.room = ? AND participant.role != ?`

// joinOpen joins an open conversation of the store of key workspace through its reusable
// open-invite code. It returns found false when no open conversation has that code.
func joinOpen(ctx context.Context, tx *sql.Tx, book *usageBook, workspace string, request *wire.Join, codeDigest string, now int64) (wire.Value, bool, error) {
	var room, brief string
	var round sql.NullString
	var roundDeadline sql.NullInt64
	err := tx.QueryRowContext(ctx, selectOpenRoomByInvite, codeDigest, 1).Scan(&room, &brief, &round, &roundDeadline)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Value{}, false, nil
	}
	if err != nil {
		return wire.Value{}, false, err
	}
	labels, err := collectStrings(ctx, tx, selectMemberLabels, room, roleHuman)
	if err != nil {
		return wire.Value{}, false, err
	}
	if len(labels) >= maxParticipants {
		return wire.Value{}, false, rejectf(participantCapTemplate, maxParticipants)
	}
	label, err := resolveOpenName(labels, request.Name)
	if err != nil {
		return wire.Value{}, false, err
	}
	token := newParticipantToken()
	slot := teamSlot{label: label, role: roleWorker, model: request.Model, tokenBudget: request.TokenBudget}
	memberID, err := insertMember(ctx, tx, room, slot, token)
	if err != nil {
		return wire.Value{}, false, err
	}
	if err := recordEvent(ctx, tx, room, memberID, label+" joined via the open invite.", now); err != nil {
		return wire.Value{}, false, err
	}
	result, err := joinResult(ctx, tx, joinedSlot{room: room, id: memberID, label: label, role: roleWorker, brief: brief, token: token})
	if err != nil {
		return wire.Value{}, false, err
	}
	member := joinedMember{room: room, id: memberID, role: roleWorker, workspace: workspace, brief: brief}
	if err := initialMessages(ctx, tx, book, member, result, now); err != nil {
		return wire.Value{}, false, err
	}
	roundFields(result, round, roundDeadline)
	return result, true, nil
}

// joinedSlot is what a join result starts with.
type joinedSlot struct {
	room  string
	id    int64
	label string
	role  int64
	brief string
	token string
}

// joinResult starts a join result with the conversation, its project folder when stored,
// the member, the roster, the brief, the goals the member sees and the token.
func joinResult(ctx context.Context, tx *sql.Tx, slot joinedSlot) (wire.Value, error) {
	members, err := roster(ctx, tx, slot.room)
	if err != nil {
		return wire.Value{}, err
	}
	result := wire.NewObject()
	result.Set("conversation", wire.TextValue(slot.room))
	if err := setStoredDirectory(ctx, tx, slot.room, result); err != nil {
		return wire.Value{}, err
	}
	result.Set("participant", wire.TextValue(slot.label))
	result.Set("role", wire.TextValue(roleLabel(slot.role)))
	result.Set("roster", members)
	result.Set("brief", wire.TextValue(slot.brief))
	if err := setGoalsField(ctx, tx, slot.room, slot.id, slot.role, result); err != nil {
		return wire.Value{}, err
	}
	result.Set("token", wire.TextValue(slot.token))
	return result, nil
}

// resolveOpenName picks a unique worker label, honoring an optional requested name with a
// numeric suffix when it is taken, or "Worker N" without one.
func resolveOpenName(existing []string, requested *string) (string, error) {
	taken := map[string]bool{}
	for _, label := range existing {
		taken[foldCase(label)] = true
	}
	if requested == nil {
		for number := 1; ; number++ {
			candidate := "Worker " + strconv.Itoa(number)
			if !taken[foldCase(candidate)] {
				return candidate, nil
			}
		}
	}
	if err := checkName(*requested); err != nil {
		return "", err
	}
	if !taken[foldCase(*requested)] {
		return *requested, nil
	}
	for suffix := 2; ; suffix++ {
		tag := " " + strconv.Itoa(suffix)
		base := pythonRightStrip(firstCodePoints(*requested, maxLabelLength-len(tag)))
		candidate := base + tag
		if !taken[foldCase(candidate)] {
			return candidate, nil
		}
	}
}

const selectInvitedSlot = `SELECT participant.id, participant.room, participant.label, participant.role, participant.invite_hash, participant.expires, participant.token_hash, participant.seen, participant.retired, participant.model, participant.token_budget, participant.checkpoint, conversation.brief, conversation.round, conversation.round_deadline 
FROM participant JOIN conversation ON conversation.id = participant.room 
WHERE participant.invite_hash = ? AND conversation.open = ?`

// invitedSlot is the slot behind a single-use join code.
type invitedSlot struct {
	id            int64
	room          string
	label         string
	role          int64
	expires       sql.NullInt64
	tokenHash     sql.NullString
	retired       bool
	checkpoint    sql.NullInt64
	brief         string
	round         sql.NullString
	roundDeadline sql.NullInt64
}

// findInvitedSlot loads the slot of a code digest in an open conversation.
func findInvitedSlot(ctx context.Context, tx *sql.Tx, codeDigest string) (*invitedSlot, error) {
	slot := &invitedSlot{}
	var inviteHash, model sql.NullString
	var seen, budget sql.NullInt64
	err := tx.QueryRowContext(ctx, selectInvitedSlot, codeDigest, 1).Scan(
		&slot.id, &slot.room, &slot.label, &slot.role, &inviteHash, &slot.expires,
		&slot.tokenHash, &seen, &slot.retired, &model, &budget, &slot.checkpoint, &slot.brief, &slot.round,
		&slot.roundDeadline)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return slot, nil
}

// join consumes a single-use slot invite or joins through a room's shared open invite in
// the store of key workspace, which the caller found from the code's tag.
func join(ctx context.Context, tx *sql.Tx, book *usageBook, workspace string, request *wire.Join, now int64) (wire.Value, error) {
	codeDigest := digest(request.Code)
	slot, err := findInvitedSlot(ctx, tx, codeDigest)
	if err != nil {
		return wire.Value{}, err
	}
	if slot == nil {
		opened, found, err := joinOpen(ctx, tx, book, workspace, request, codeDigest, now)
		if err != nil || found {
			return opened, err
		}
		return wire.Value{}, reject(invalidInvitation)
	}
	// Python compares expires <= time.time() and would raise on a NULL expiry; a slot
	// without one is refused as expired here.
	if slot.retired || !slot.expires.Valid || slot.expires.Int64 <= now {
		return wire.Value{}, reject(invalidInvitation)
	}
	if slot.tokenHash.Valid && slot.tokenHash.String != "" {
		return wire.Value{}, rejectf("Invitation slot already taken: %s", slot.label)
	}
	token := newParticipantToken()
	if err := claimSlot(ctx, tx, slot.id, token, request); err != nil {
		return wire.Value{}, err
	}
	result, err := joinResult(ctx, tx, joinedSlot{room: slot.room, id: slot.id, label: slot.label, role: slot.role, brief: slot.brief, token: token})
	if err != nil {
		return wire.Value{}, err
	}
	member := joinedMember{room: slot.room, id: slot.id, role: slot.role, workspace: workspace, brief: slot.brief, checkpoint: slot.checkpoint.Int64}
	if err := initialMessages(ctx, tx, book, member, result, now); err != nil {
		return wire.Value{}, err
	}
	roundFields(result, slot.round, slot.roundDeadline)
	if len(result.Compact())+replyEnvelopeBytes > wire.MaxResponseBytes {
		return wire.Value{}, reject("Join response exceeds the reply limit")
	}
	return result, nil
}

// claimSlot gives a slot its token and the joining chat's optional model and budget.
func claimSlot(ctx context.Context, tx *sql.Tx, slot int64, token string, request *wire.Join) error {
	query := "UPDATE participant SET token_hash=?, catch_up_through=0"
	arguments := []any{digest(token)}
	if request.Model != nil {
		query += ", model=?"
		arguments = append(arguments, *request.Model)
	}
	if request.TokenBudget != nil {
		query += ", token_budget=?"
		arguments = append(arguments, *request.TokenBudget)
	}
	query += " WHERE participant.id = ?"
	_, err := tx.ExecContext(ctx, query, append(arguments, slot)...)
	return err
}
