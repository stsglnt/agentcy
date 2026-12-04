package conversation

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/export"
	"github.com/witseko/agentcy/internal/wire"
)

const exportTestWorkspace = "abababababababababababababababababababababababababababababababab"

// exportRoom is a conversation made for the member export tests.
type exportRoom struct {
	handler *Handler
	room    string
	lead    string
	workerA string
	workerB string
}

// newExportRoom creates a conversation with a lead and two workers, and one task for each
// worker. An isolated conversation hides each worker's lane from the other.
func newExportRoom(t *testing.T, isolated bool) exportRoom {
	t.Helper()
	handler := newTestHandler(t)
	created := mustMember(t, handler, &wire.Create{
		Workspace: exportTestWorkspace, Brief: "Member export", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}, {Name: "Worker B"}}, Isolated: isolated,
	}, startUnix).Result
	room := exportRoom{handler: handler, room: text(created, "conversation"), lead: text(created, "token")}
	room.workerA = text(mustMember(t, handler, &wire.Join{Workspace: exportTestWorkspace, Code: text(created, "invitations", "Worker A")}, startUnix).Result, "token")
	room.workerB = text(mustMember(t, handler, &wire.Join{Workspace: exportTestWorkspace, Code: text(created, "invitations", "Worker B")}, startUnix).Result, "token")
	for index, assignment := range []struct{ to, body string }{{"Worker A", "TASK-FOR-A"}, {"Worker B", "HIDDEN-TASK-FOR-B"}} {
		mustMember(t, handler, &wire.Post{
			Workspace: exportTestWorkspace, Token: room.lead, SubmissionID: "task-" + assignment.to, Body: assignment.body,
			Kind: "task", To: stringPtr(assignment.to), DueMinutes: int64Ptr(20),
		}, startUnix+int64(index)+1)
	}
	mustMember(t, handler, &wire.Post{
		Workspace: exportTestWorkspace, Token: room.workerB, SubmissionID: "finding-b", Body: "HIDDEN-FINDING-B", Kind: "finding",
	}, startUnix+5)
	return room
}

// export runs export_conversation and returns the files by path, or the error.
func (room exportRoom) export(token *string, conversation string, includeTranscript bool) (map[string]string, error) {
	outcome, err := room.handler.Member(context.Background(), &wire.ExportConversation{
		Workspace: exportTestWorkspace, Token: token, Conversation: conversation, IncludeTranscript: includeTranscript,
	}, time.Unix(startUnix+100, 0))
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	previous := ""
	for _, item := range field(outcome.Result, "files").Items {
		path := text(item, "path")
		if path <= previous {
			return nil, rejectf("file %s is not after %s", path, previous)
		}
		previous = path
		files[path] = text(item, "content")
	}
	return files, nil
}

// close closes the conversation as the lead.
func (room exportRoom) close(t *testing.T) {
	t.Helper()
	mustMember(t, room.handler, &wire.Close{Workspace: exportTestWorkspace, Token: room.lead}, startUnix+50)
}

func anyFileContains(files map[string]string, needle string) bool {
	for _, content := range files {
		if strings.Contains(content, needle) {
			return true
		}
	}
	return false
}

func TestMemberExportLeadSeesEverythingOfAnOpenConversation(t *testing.T) {
	room := newExportRoom(t, true)
	files, err := room.export(&room.lead, room.room, false)
	if err != nil {
		t.Fatalf("lead export: %v", err)
	}
	for _, want := range []string{"TASK-FOR-A", "HIDDEN-TASK-FOR-B", "HIDDEN-FINDING-B"} {
		if !anyFileContains(files, want) {
			t.Errorf("the lead's export lacks %s", want)
		}
	}
	if _, found := files["conversation.md"]; !found {
		t.Error("the export has no conversation.md")
	}
}

func TestMemberExportWorkerInAnIsolatedConversationSeesOnlyItsReads(t *testing.T) {
	room := newExportRoom(t, true)
	read := mustMember(t, room.handler, &wire.Read{Workspace: exportTestWorkspace, Token: room.workerA}, startUnix+10).Result
	visible := strings.Join(messageBodies(read), "\n")
	if !strings.Contains(visible, "TASK-FOR-A") {
		t.Fatalf("worker A does not read its own task: %q", visible)
	}
	files, err := room.export(&room.workerA, room.room, true)
	if err != nil {
		t.Fatalf("worker export: %v", err)
	}
	hidden := 0
	for _, body := range []string{"HIDDEN-TASK-FOR-B", "HIDDEN-FINDING-B"} {
		if strings.Contains(visible, body) {
			continue
		}
		hidden++
		if anyFileContains(files, body) {
			t.Errorf("worker A's export holds %s, which its reads do not return", body)
		}
	}
	if hidden == 0 {
		t.Fatal("the test hides nothing from worker A")
	}
	if !anyFileContains(files, "TASK-FOR-A") {
		t.Error("worker A's export lacks its own task")
	}
	for path := range files {
		if strings.HasPrefix(path, "tasks/t-") && strings.Contains(files[path], "HIDDEN") {
			t.Errorf("%s holds hidden text", path)
		}
	}
}

func TestMemberExportWorkerInAPlainConversationSeesEverything(t *testing.T) {
	room := newExportRoom(t, false)
	files, err := room.export(&room.workerA, room.room, false)
	if err != nil {
		t.Fatal(err)
	}
	if !anyFileContains(files, "HIDDEN-TASK-FOR-B") {
		t.Error("a worker of a plain conversation reads every message, so the export must hold them")
	}
}

func TestMemberExportWithoutATokenNeedsAClosedConversation(t *testing.T) {
	room := newExportRoom(t, true)
	_, openErr := room.export(nil, room.room, false)
	_, unknownErr := room.export(nil, "0123456789abcdef01234567", false)
	if !isRejection(openErr) || !isRejection(unknownErr) || openErr.Error() != unknownErr.Error() || openErr.Error() != unknownClosed {
		t.Fatalf("open: %v, unknown: %v, want both %q", openErr, unknownErr, unknownClosed)
	}
	room.close(t)
	files, err := room.export(nil, room.room, false)
	if err != nil {
		t.Fatalf("tokenless export of a closed conversation: %v", err)
	}
	if !anyFileContains(files, "HIDDEN-TASK-FOR-B") {
		t.Error("a tokenless closed export shows what read_closed_conversation shows, every message")
	}
}

func TestMemberExportMemberOfAClosedConversationAndOfAnotherRoom(t *testing.T) {
	room := newExportRoom(t, false)
	room.close(t)
	if _, err := room.export(&room.workerA, room.room, false); err != nil {
		t.Fatalf("a member exports a closed conversation: %v", err)
	}
	if _, err := room.export(&room.workerA, "0123456789abcdef01234567", false); !isRejection(err) || err.Error() != unknownConversation {
		t.Errorf("a token with another conversation: err = %v, want %q", err, unknownConversation)
	}
	bad := strings.Repeat("Q", 43)
	if _, err := room.export(&bad, room.room, false); !isRejection(err) || err.Error() != invalidToken {
		t.Errorf("an unknown token: err = %v, want %q", err, invalidToken)
	}
}

func TestMemberExportTranscriptOnlyOnRequest(t *testing.T) {
	room := newExportRoom(t, false)
	without, err := room.export(&room.lead, room.room, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := without[export.TranscriptPath]; found {
		t.Error("the export has a transcript without include_transcript")
	}
	citation := "urn:agentcy:conversation:" + room.room + ":message:"
	foundCitation := false
	for path, content := range without {
		foundCitation = foundCitation || strings.Contains(content, citation)
		if strings.Contains(content, export.TranscriptPath) {
			t.Errorf("%s links to the omitted transcript", path)
		}
	}
	if !foundCitation {
		t.Error("the export lost the message reference")
	}
	with, err := room.export(&room.lead, room.room, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := with[export.TranscriptPath]; !found {
		t.Error("the export has no transcript with include_transcript")
	}
	if len(with) != len(without)+1 {
		t.Errorf("files with transcript = %d, without = %d, want one more", len(with), len(without))
	}
}

func TestMemberExportRefusesAReplyOverTheLimit(t *testing.T) {
	room := newExportRoom(t, false)
	body := strings.Repeat("x", wire.MaxBodyLength)
	_, err := room.handler.writeResult(context.Background(), exportTestWorkspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		human, err := writingActor(ctx, tx, room.room)
		if err != nil {
			return wire.Value{}, err
		}
		for index := 0; index < wire.MaxResponseBytes/wire.MaxBodyLength+1; index++ {
			if err := insertNote(ctx, tx, room.room, human.ID, body, startUnix+1); err != nil {
				return wire.Value{}, err
			}
		}
		return wire.Value{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = room.export(&room.lead, room.room, true)
	if !isRejection(err) || !strings.Contains(err.Error(), "Retry without include_transcript") || !strings.Contains(err.Error(), "agentcy export") {
		t.Fatalf("export with transcript of a large conversation: err = %v, want the size rejection", err)
	}
	if _, err := room.export(&room.lead, room.room, false); err != nil {
		t.Fatalf("export without transcript of the same conversation: %v", err)
	}
}
