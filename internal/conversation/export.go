package conversation

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/export"
	"github.com/witseko/agentcy/internal/wire"
)

// replyEnvelopeBytes is the size of the reply line around its result: `{"result":` before
// it and `}` plus the newline after it, as the daemon writes it.
const replyEnvelopeBytes = len(`{"result":`) + len("}\n")

// exportTooLarge is the rejection of an export whose reply would pass the socket's reply
// cap, which the daemon would otherwise replace with a generic failure.
var exportTooLarge = fmt.Sprintf("The export exceeds the %d MiB operator reply limit", wire.MaxResponseBytes/(1024*1024))

// memberExportTooLarge is the rejection of a member export whose reply would pass the
// socket's reply cap.
var memberExportTooLarge = fmt.Sprintf("The export exceeds the %d MiB reply limit. Retry without include_transcript, or ask your user to run `agentcy export CONVERSATION_ID --out DIR`.", wire.MaxResponseBytes/(1024*1024))

// operatorExport renders one conversation of any state as an OKF bundle and returns its
// files. The human sees every published message; held sealed proposals are not messages,
// so they never reach the bundle.
func (handler *Handler) operatorExport(ctx context.Context, tx *sql.Tx, workspace string, request *wire.OperatorExport, now int64) (wire.Value, error) {
	human, err := humanActor(ctx, tx, request.Conversation)
	if err != nil {
		return wire.Value{}, err
	}
	result, err := handler.renderExport(ctx, tx, workspace, human, nil, true, now)
	if err != nil {
		return wire.Value{}, err
	}
	if request.Stream {
		return result, nil
	}
	return boundedExport(result, exportTooLarge)
}

// memberExport serves the export_conversation tool. A request with a token exports the
// caller's own conversation in any state, with what the caller's reads show. A request
// without a token exports a closed conversation, as read_closed does, and an open or
// unknown one gets the same error.
func (handler *Handler) memberExport(ctx context.Context, workspace string, request *wire.ExportConversation, now int64) (core.Outcome, error) {
	if request.Token != nil {
		result, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			member, err := authenticate(ctx, tx, *request.Token)
			if err != nil {
				return wire.Value{}, err
			}
			if member.Room != request.Conversation {
				return wire.Value{}, reject(unknownConversation)
			}
			human, err := humanActor(ctx, tx, member.Room)
			if err != nil {
				return wire.Value{}, err
			}
			return handler.exportResult(ctx, tx, workspace, human, member, request.IncludeTranscript, now, memberExportTooLarge)
		})
		return core.Outcome{Result: result}, err
	}
	workspace = handler.closedWorkspace(ctx, workspace, request.Conversation, request.All)
	if !handler.stores.Exists(workspace) {
		return core.Outcome{}, reject(unknownClosed)
	}
	result, err := handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		closed, err := firstValueSet(ctx, tx, selectClosedConversation, request.Conversation)
		if err != nil {
			return wire.Value{}, err
		}
		if !closed {
			return wire.Value{}, reject(unknownClosed)
		}
		human, err := humanActor(ctx, tx, request.Conversation)
		if err != nil {
			return wire.Value{}, err
		}
		return handler.exportResult(ctx, tx, workspace, human, nil, request.IncludeTranscript, now, memberExportTooLarge)
	})
	return core.Outcome{Result: result}, err
}

const selectClosedConversation = `SELECT 1 FROM conversation WHERE conversation.id = ? AND conversation.open = 0`

// exportResult renders a conversation as seen by viewer and returns its files, or rejects
// with tooLarge when the reply would pass the reply cap. A nil viewer sees every published
// message. Without includeTranscript the bundle leaves out references/transcript.md.
func (handler *Handler) exportResult(ctx context.Context, tx *sql.Tx, workspace string, human *humanRoom, viewer *participant, includeTranscript bool, now int64, tooLarge string) (wire.Value, error) {
	result, err := handler.renderExport(ctx, tx, workspace, human, viewer, includeTranscript, now)
	if err != nil {
		return wire.Value{}, err
	}
	return boundedExport(result, tooLarge)
}

// renderExport turns one read transaction into the full export payload.
func (handler *Handler) renderExport(ctx context.Context, tx *sql.Tx, workspace string, human *humanRoom, viewer *participant, includeTranscript bool, now int64) (wire.Value, error) {
	data, err := handler.exportData(ctx, tx, workspace, human, viewer)
	if err != nil {
		return wire.Value{}, err
	}
	data.Exporter = export.ExporterActor(handler.version)
	data.OmitTranscript = !includeTranscript
	files := export.Render(data, now)
	values := make([]wire.Value, 0, len(files))
	for _, file := range files {
		entry := wire.NewObject()
		entry.Set("path", wire.TextValue(file.Path))
		entry.Set("content", wire.TextValue(file.Content))
		values = append(values, entry)
	}
	result := singleField("conversation", wire.TextValue(human.Room))
	result.Set("files", wire.ListValue(values))
	return result, nil
}

// boundedExport enforces the limit for the original single-line protocol.
func boundedExport(result wire.Value, tooLarge string) (wire.Value, error) {
	if len(result.Compact())+replyEnvelopeBytes > wire.MaxResponseBytes {
		return wire.Value{}, reject(tooLarge)
	}
	return result, nil
}

// exportData reads the conversation, its participants, its published messages with the
// metadata of their shared files, and its tasks for the renderer. A nil viewer sees
// everything. A viewer that cannot manage an isolated conversation sees what its own reads
// return, and the tasks come only from those messages.
func (handler *Handler) exportData(ctx context.Context, tx *sql.Tx, workspace string, human *humanRoom, viewer *participant) (export.Conversation, error) {
	room := human.Room
	titleSource := human.Brief
	if human.title.Valid && human.title.String != "" {
		titleSource = human.title.String
	}
	data := export.Conversation{
		ID: room, Title: sessionTitle(titleSource), Brief: human.Brief,
		State: exportState(human), Created: human.created.Int64,
		ClosedAt: human.closedAt.Int64, CloseSummaryID: human.closeSummary.Int64,
	}
	var err error
	if data.Participants, err = exportParticipants(ctx, tx, room); err != nil {
		return export.Conversation{}, err
	}
	if data.Messages, err = exportMessages(ctx, tx, room, viewer); err != nil {
		return export.Conversation{}, err
	}
	if data.Tasks, err = exportTasks(ctx, tx, room, visibleMessageIDs(data.Messages, viewer)); err != nil {
		return export.Conversation{}, err
	}
	if data.Concepts, err = handler.exportConcepts(ctx, tx, workspace, room, viewer); err != nil {
		return export.Conversation{}, err
	}
	return data, nil
}

// exportConcepts reads the curated concepts that viewer may export, with the sources
// whose cited lines changed. A worker of an isolated conversation gets none, because a
// concept may cite any lane.
func (handler *Handler) exportConcepts(ctx context.Context, tx *sql.Tx, workspace, room string, viewer *participant) ([]export.Concept, error) {
	if viewer != nil && !canManage(viewer.Role) {
		isolated, err := IsRoomIsolated(ctx, tx, room)
		if err != nil || isolated {
			return nil, err
		}
	}
	stored, err := loadConcepts(ctx, tx, room, "")
	if err != nil {
		return nil, err
	}
	concepts := make([]export.Concept, 0, len(stored))
	for _, concept := range stored {
		exported := exportConcept(concept)
		if exported.StaleSources, err = handler.staleSources(ctx, tx, workspace, concept); err != nil {
			return nil, err
		}
		concepts = append(concepts, exported)
	}
	return concepts, nil
}

// exportConcept converts a stored concept for the renderer.
func exportConcept(concept *storedConcept) export.Concept {
	exported := export.Concept{
		Path: concept.path, Type: concept.kind, Title: concept.title, Description: concept.description.String,
		Body: concept.body, Tags: concept.tags, Status: concept.status, SupersededBy: concept.supersededBy.String,
		Author: export.Participant{
			ID: concept.author, Label: concept.authorLabel, Role: roleLabel(concept.authorRole), Model: concept.authorModel.String,
		},
		Generated: concept.generated, Updated: concept.updated, Verified: concept.verifiedTimes(),
	}
	for _, source := range concept.sources {
		entry := export.ConceptSource{ID: source.ID}
		if source.Message != nil {
			entry.Message = *source.Message
		}
		if source.Resource != nil {
			entry.Resource = *source.Resource
		}
		if source.Excerpt != nil {
			entry.Excerpt = *source.Excerpt
		}
		if source.Commit != nil {
			entry.Commit = *source.Commit
		}
		exported.Sources = append(exported.Sources, entry)
	}
	return exported
}

// exportState names the state of a conversation: open, closed or archived.
func exportState(human *humanRoom) string {
	switch {
	case human.Open:
		return export.StateOpen
	case human.archived:
		return export.StateArchived
	}
	return export.StateClosed
}

const selectExportParticipants = `SELECT participant.id, participant.label, participant.role, participant.model, participant.retired
FROM participant
WHERE participant.room = ? ORDER BY participant.id`

// exportParticipants reads every participant of a room in ID order.
func exportParticipants(ctx context.Context, tx *sql.Tx, room string) ([]export.Participant, error) {
	rows, err := tx.QueryContext(ctx, selectExportParticipants, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var participants []export.Participant
	for rows.Next() {
		var participant export.Participant
		var role int64
		var model sql.NullString
		if err := rows.Scan(&participant.ID, &participant.Label, &role, &model, &participant.Retired); err != nil {
			return nil, err
		}
		participant.Role = roleLabel(role)
		participant.Model = model.String
		participants = append(participants, participant)
	}
	return participants, rows.Err()
}

const selectExportMessages = `SELECT message.id, message.author, message.recipient, message.kind, message.body, message.created, message.reply_to, message.supersedes
FROM message
WHERE `

// exportMessages reads the published messages of a room in ID order that viewer may see,
// each with the metadata of the files it carries.
func exportMessages(ctx context.Context, tx *sql.Tx, room string, viewer *participant) ([]export.Message, error) {
	condition, arguments, err := exportVisibility(ctx, tx, room, viewer)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, selectExportMessages+condition+" ORDER BY message.id", arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []export.Message
	for rows.Next() {
		var message export.Message
		var recipient, replyTo, supersedes sql.NullInt64
		var kind sql.NullString
		if err := rows.Scan(&message.ID, &message.Author, &recipient, &kind, &message.Body, &message.Created, &replyTo, &supersedes); err != nil {
			return nil, err
		}
		message.Recipient, message.Kind = recipient.Int64, kind.String
		message.ReplyTo, message.Supersedes = replyTo.Int64, supersedes.Int64
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return messages, attachExportFiles(ctx, tx, room, messages)
}

const selectExportFiles = `SELECT message, id, name, media_type, size
FROM shared_file
WHERE room = ? AND message IS NOT NULL
ORDER BY id`

// attachExportFiles sets Files on each exported message that carries shared files: ID,
// name, media type and size. The export never holds the bytes or the location of a file.
func attachExportFiles(ctx context.Context, tx *sql.Tx, room string, messages []export.Message) error {
	indexOf := make(map[int64]int, len(messages))
	for index, message := range messages {
		indexOf[message.ID] = index
	}
	rows, err := tx.QueryContext(ctx, selectExportFiles, room)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var messageID int64
		var file export.MessageFile
		if err := rows.Scan(&messageID, &file.ID, &file.Name, &file.MediaType, &file.Size); err != nil {
			return err
		}
		if index, exported := indexOf[messageID]; exported {
			messages[index].Files = append(messages[index].Files, file)
		}
	}
	return rows.Err()
}

// exportVisibility returns the WHERE condition of the messages that viewer may export.
// A worker in an isolated conversation gets the filter of its own reads from the first
// message, so the export never shows more than read_messages does.
func exportVisibility(ctx context.Context, tx *sql.Tx, room string, viewer *participant) (string, []any, error) {
	if viewer == nil || canManage(viewer.Role) {
		return "message.room = ?", []any{room}, nil
	}
	scope, err := loadReadScope(ctx, tx, room, 0)
	if err != nil {
		return "", nil, err
	}
	if !scope.isolated {
		return "message.room = ?", []any{room}, nil
	}
	condition, arguments := unreadFilter(viewer, 0, scope)
	return condition, arguments, nil
}

// visibleMessageIDs returns the IDs of messages when viewer sees only part of the
// conversation, and nil when it sees everything.
func visibleMessageIDs(messages []export.Message, viewer *participant) map[int64]bool {
	if viewer == nil {
		return nil
	}
	visible := make(map[int64]bool, len(messages))
	for _, message := range messages {
		visible[message.ID] = true
	}
	return visible
}

// exportTasks reads the tasks of a room with the same rules as operator_tasks. A non-nil
// visible limits them to the messages in it.
func exportTasks(ctx context.Context, tx *sql.Tx, room string, visible map[int64]bool) ([]export.Task, error) {
	timelines, board, err := collectVisibleTasks(ctx, tx, room, visible)
	if err != nil {
		return nil, err
	}
	// The export reads no clock, so a current pause counts with no length yet.
	pauses, err := roomPauses(ctx, tx, room, 0)
	if err != nil {
		return nil, err
	}
	tasks := make([]export.Task, 0, len(timelines.origins))
	for id, origin := range timelines.origins {
		state := board.tasks[id]
		exported := export.Task{
			ID: id, Title: taskTitle(origin.body), State: state.stateLabel(),
			Due: pausedDue(state.due, state.start, pauses).Int64, Events: timelines.eventIDs[id],
		}
		if state.owner.Valid {
			exported.Owner = timelines.labels[state.owner.Int64]
		}
		if target, found := timelines.handoffTarget[state.handoff]; state.handoff != 0 && found {
			exported.HandoffTo = target
		}
		tasks = append(tasks, exported)
	}
	return tasks, nil
}
