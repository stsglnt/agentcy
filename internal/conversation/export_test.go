package conversation

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// exportFiles runs operator_export and returns the content of each file by path.
func exportFiles(t *testing.T, handler *Handler, checkout, room string, now int64) map[string]string {
	t.Helper()
	outcome, err := handler.Operator(context.Background(), &wire.OperatorExport{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: checkout}, Conversation: room},
	}, time.Unix(now, 0))
	if err != nil {
		t.Fatalf("operator_export: %v", err)
	}
	if got := strings.Join(outcome.Result.Keys(), ","); got != "conversation,files" {
		t.Fatalf("result keys = %s", got)
	}
	files := map[string]string{}
	previous := ""
	for _, item := range field(outcome.Result, "files").Items {
		path := text(item, "path")
		if path <= previous {
			t.Errorf("file %s is not after %s", path, previous)
		}
		previous = path
		files[path] = text(item, "content")
	}
	return files
}

// TestOperatorExportUsesTheTaskRulesAndHidesHeldProposals exports a sealed conversation
// whose worker holds an unpublished proposal.
func TestOperatorExportUsesTheTaskRulesAndHidesHeldProposals(t *testing.T) {
	handler := newTestHandler(t)
	handler.version = "9.9.9"
	checkout := t.TempDir()
	created, err := handler.Operator(context.Background(), &wire.OperatorCreate{
		CheckoutHeader:  wire.CheckoutHeader{Directory: checkout},
		Brief:           "Export check\nSecond line",
		Lead:            "Lead",
		Invitees:        []wire.Slot{{Name: "Worker"}, {Name: "Other"}},
		Sealed:          true,
		DeadlineMinutes: int64Ptr(30),
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatalf("operator create: %v", err)
	}
	room := text(created.Result, "conversation")
	workspace, err := handler.checkoutWorkspace(checkout)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{}
	for _, item := range field(created.Result, "invitations").Items {
		codes[text(item, "participant")] = text(item, "code")
	}
	lead := text(mustMember(t, handler, &wire.Join{Workspace: workspace, Code: codes["Lead"], Model: stringPtr("opus")}, startUnix).Result, "token")
	worker := text(mustMember(t, handler, &wire.Join{Workspace: workspace, Code: codes["Worker"]}, startUnix).Result, "token")
	// Other joins and never proposes, so the worker's proposal stays held.
	mustMember(t, handler, &wire.Join{Workspace: workspace, Code: codes["Other"]}, startUnix)
	task := mustMember(t, handler, &wire.Post{
		Workspace: workspace, Token: lead, SubmissionID: "export-1", Body: "Check the parser", Kind: "task", To: stringPtr("Worker"), DueMinutes: int64Ptr(20),
	}, startUnix+1).Result
	if field(task, "message_id").Kind != wire.Number {
		t.Fatalf("the lead's task was not published: %v", task)
	}
	held := mustMember(t, handler, &wire.Post{
		Workspace: workspace, Token: worker, SubmissionID: "export-2", Body: "HELD-PROPOSAL-TEXT", Kind: "proposal",
	}, startUnix+2).Result
	if !held.Has("proposal_id") {
		t.Fatalf("the worker's post was not held as a proposal: %v", held)
	}

	files := exportFiles(t, handler, checkout, room, startUnix+10)
	for path, content := range files {
		if strings.Contains(content, "HELD-PROPOSAL-TEXT") {
			t.Errorf("%s holds the text of a held proposal", path)
		}
	}
	taskFile := files["tasks/t-1.md"]
	for _, want := range []string{`type: "Task"`, `x-agentcy-state: "open"`, `x-agentcy-owner: "Worker"`, `"author": "lead/opus"`} {
		if !strings.Contains(taskFile, want) {
			t.Errorf("tasks/t-1.md lacks %s:\n%s", want, taskFile)
		}
	}
	if !strings.Contains(files["conversation.md"], `generated: {"by": "agentcy/9.9.9"`) {
		t.Errorf("conversation.md does not name the exporter version:\n%s", files["conversation.md"])
	}
	if !strings.Contains(files["index.md"], `description: "Export check"`) {
		t.Errorf("index.md description is not the first line of the brief:\n%s", files["index.md"])
	}
}

// TestOperatorExportRefusesAReplyOverTheSocketLimit fills a conversation past the reply
// cap and expects a clear rejection instead of a broken reply.
func TestOperatorExportRefusesAReplyOverTheSocketLimit(t *testing.T) {
	handler := newTestHandler(t)
	checkout := t.TempDir()
	created, err := handler.Operator(context.Background(), &wire.OperatorCreate{
		CheckoutHeader: wire.CheckoutHeader{Directory: checkout}, Brief: "Large", Lead: "Lead", Invitees: []wire.Slot{{Name: "Worker"}},
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	room := text(created.Result, "conversation")
	workspace, err := handler.checkoutWorkspace(checkout)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("x", wire.MaxBodyLength)
	_, err = handler.writeResult(context.Background(), workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		human, err := writingActor(ctx, tx, room)
		if err != nil {
			return wire.Value{}, err
		}
		for index := 0; index < wire.MaxResponseBytes/wire.MaxBodyLength+1; index++ {
			if err := insertNote(ctx, tx, room, human.ID, body, startUnix+1); err != nil {
				return wire.Value{}, err
			}
		}
		return wire.Value{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = handler.Operator(context.Background(), &wire.OperatorExport{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: checkout}, Conversation: room},
	}, time.Unix(startUnix+2, 0))
	if !isRejection(err) || !strings.Contains(err.Error(), "operator reply limit") {
		t.Fatalf("operator_export of a large conversation: err = %v, want the size rejection", err)
	}
	streamed, err := handler.Operator(context.Background(), &wire.OperatorExport{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: checkout}, Conversation: room},
		Stream:             true,
	}, time.Unix(startUnix+2, 0))
	if err != nil || len(streamed.Result.Compact()) <= wire.MaxResponseBytes {
		t.Fatalf("streamed export did not return the full bundle: %v", err)
	}
}

// TestExportUsesTheRecordedClose verifies that an ordinary lead note stays a note.
func TestExportUsesTheRecordedClose(t *testing.T) {
	room := newExportRoom(t, false)
	mustMember(t, room.handler, &wire.Post{
		Workspace: exportTestWorkspace, Token: room.lead, SubmissionID: "ordinary", Kind: "note", Body: "An ordinary update.",
	}, startUnix+30)
	mustMember(t, room.handler, &wire.Close{Workspace: exportTestWorkspace, Token: room.lead}, startUnix+86440)
	files, err := room.export(&room.lead, room.room, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(files["conversation.md"], "An ordinary update.") || !strings.Contains(files["log.md"], time.Unix(startUnix+86440, 0).UTC().Format("2006-01-02")+"\n\n* **Closing**: Conversation closed.") {
		t.Fatalf("unexpected exported outcome or close entry:\n%s\n%s", files["conversation.md"], files["log.md"])
	}
}
