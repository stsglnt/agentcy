package conversation

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/witseko/agentcy/internal/wire"
	"testing"
	"time"
)

func TestSupersedesValidationAndCompaction(t *testing.T) {
	handler := newTestHandler(t)

	// Create one plain room and one isolated room to test both modes.
	plain := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Brief: "Plain supersedes", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}},
	}, startUnix).Result
	plainLead := text(plain, "token")
	plainWorker := text(mustMember(t, handler, &wire.Join{
		Workspace: testWorkspace, Code: text(plain, "invitations", "Worker A"),
	}, startUnix).Result, "token")

	iso, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace, Brief: "Isolated supersedes", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}},
		Isolated: true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	isoLead := text(iso.Result, "token")
	isoWorker := text(mustMember(t, handler, &wire.Join{
		Workspace: testWorkspace, Code: text(iso.Result, "invitations", "Worker A"),
	}, startUnix).Result, "token")

	// Post initial message in plain room.
	m1Out, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "m1",
		Body: "Draft v1", Kind: "note",
	}, time.Unix(startUnix+1, 0))
	if err != nil {
		t.Fatal(err)
	}
	m1ID, _ := field(m1Out.Result, "message_id").IntOf()

	// Negative target rejected.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "bad-neg", Body: "x", Kind: "note",
		Supersedes: int64Ptr(-1),
	}, time.Unix(startUnix+2, 0)); !isRejection(err) {
		t.Fatalf("negative supersedes err = %v, want rejection", err)
	}
	// Unknown target rejected.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "bad-unknown", Body: "x", Kind: "note",
		Supersedes: int64Ptr(999999),
	}, time.Unix(startUnix+2, 0)); !isRejection(err) {
		t.Fatalf("unknown supersedes err = %v, want rejection", err)
	}
	// Cross-room target rejected.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: isoLead, SubmissionID: "bad-cross", Body: "x", Kind: "note",
		Supersedes: int64Ptr(m1ID),
	}, time.Unix(startUnix+2, 0)); !isRejection(err) {
		t.Fatalf("cross-room supersedes err = %v, want rejection", err)
	}
	// Different author rejected.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainWorker, SubmissionID: "bad-author", Body: "x", Kind: "note",
		Supersedes: int64Ptr(m1ID),
	}, time.Unix(startUnix+2, 0)); !isRejection(err) {
		t.Fatalf("different-author supersedes err = %v, want rejection", err)
	}

	// Same author supersedes m1 with m2, then supersedes m2 with m3 (chained compaction).
	// Also test posting the same body with supersedes does NOT deduplicate to m1.
	m2Out, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "m2",
		Body: "Draft v1", Kind: "note",
		Supersedes: int64Ptr(m1ID),
	}, time.Unix(startUnix+3, 0))
	if err != nil {
		t.Fatalf("supersede m1: %v", err)
	}
	m2ID, _ := field(m2Out.Result, "message_id").IntOf()
	if m2ID == m1ID {
		t.Fatalf("superseding message deduplicated onto its target %d", m1ID)
	}

	// Retry with same submission_id and same supersedes is idempotent.
	m2Retry, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "m2",
		Body: "Draft v1", Kind: "note",
		Supersedes: int64Ptr(m1ID),
	}, time.Unix(startUnix+4, 0))
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if retryID, _ := field(m2Retry.Result, "message_id").IntOf(); retryID != m2ID {
		t.Fatalf("retry returned %d, want %d", retryID, m2ID)
	}

	// Reusing submission_id with a different supersedes target is rejected.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "m2",
		Body: "Draft v1", Kind: "note",
		Supersedes: int64Ptr(m2ID),
	}, time.Unix(startUnix+5, 0)); !isRejection(err) {
		t.Fatalf("reused submission_id with different supersedes err = %v, want rejection", err)
	}

	m3Out, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: plainLead, SubmissionID: "m3",
		Body: "Final v3", Kind: "note",
		Supersedes: int64Ptr(m2ID),
	}, time.Unix(startUnix+6, 0))
	if err != nil {
		t.Fatalf("supersede m2: %v", err)
	}
	m3ID, _ := field(m3Out.Result, "message_id").IntOf()

	// In non-isolated room: after==0 keeps full history, after>0 omits m1 and m2.
	fullPlain := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: plainWorker, After: 0}, startUnix+7).Result
	if got := len(messageIDs(fullPlain)); got != 3 {
		t.Errorf("non-isolated after=0 returned %d messages, want 3", got)
	}
	// Seed a baseline message before m1? Use after = m1ID - 1 (which is > 0 if m1ID > 1; ensure a prior msg exists).
	// Here m1ID is 1, so let's post an anchor in isolated room and also check plain with after = m1ID (m2 omitted, m3 shown).
	catchUpPlain := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: plainWorker, After: m1ID}, startUnix+8).Result
	gotPlain := messageIDs(catchUpPlain)
	if len(gotPlain) != 1 || gotPlain[0] != m3ID {
		t.Errorf("non-isolated after=%d got IDs %v, want [%d]", m1ID, gotPlain, m3ID)
	}

	// In isolated room: BOTH after==0 and after>0 omit superseded messages.
	isoM1Out, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: isoLead, SubmissionID: "im1",
		Body: "Old guidance", Kind: "note", To: stringPtr("Worker A"),
	}, time.Unix(startUnix+9, 0))
	if err != nil {
		t.Fatal(err)
	}
	isoM1ID, _ := field(isoM1Out.Result, "message_id").IntOf()
	isoM2Out, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: isoLead, SubmissionID: "im2",
		Body: "Updated guidance", Kind: "note", To: stringPtr("Worker A"),
		Supersedes: int64Ptr(isoM1ID),
	}, time.Unix(startUnix+10, 0))
	if err != nil {
		t.Fatal(err)
	}
	isoM2ID, _ := field(isoM2Out.Result, "message_id").IntOf()

	isoRead0 := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: isoWorker, After: 0}, startUnix+11).Result
	gotIso0 := messageIDs(isoRead0)
	if len(gotIso0) != 1 || gotIso0[0] != isoM2ID {
		t.Errorf("isolated after=0 got IDs %v, want [%d]", gotIso0, isoM2ID)
	}
	isoReadCatchUp := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: isoWorker, After: isoM1ID - 1}, startUnix+12).Result
	gotIsoCatchUp := messageIDs(isoReadCatchUp)
	if len(gotIsoCatchUp) != 1 || gotIsoCatchUp[0] != isoM2ID {
		t.Errorf("isolated after>0 got IDs %v, want [%d]", gotIsoCatchUp, isoM2ID)
	}
}

// TestSupersedesKeepsAudienceAndTaskHistory checks both the write guard and legacy reads.
func TestSupersedesKeepsAudienceAndTaskHistory(t *testing.T) {
	handler := newTestHandler(t)
	created := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Initiator: "Lead", Brief: "Message replacement", Isolated: true,
		Invitees: []wire.Slot{{Name: "Worker A"}, {Name: "Worker B"}},
	}, startUnix).Result
	lead := text(created, "token")
	note := mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: lead, SubmissionID: "note",
		Kind: "note", Body: "A's instructions", To: stringPtr("Worker A"),
	}, startUnix+1).Result
	noteID, _ := field(note, "message_id").IntOf()
	task := mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: lead, SubmissionID: "task",
		Kind: kindTask, Body: "Pool instructions", DueMinutes: int64Ptr(10),
	}, startUnix+2).Result
	taskID, _ := field(task, "message_id").IntOf()
	for _, replacement := range []wire.Post{
		{SubmissionID: "different-recipient", Kind: "note", Body: "B's instructions", To: stringPtr("Worker B"), Supersedes: &noteID},
		{SubmissionID: "hide-task", Kind: "note", Body: "New text", Supersedes: &taskID},
		{SubmissionID: "transition", Kind: kindTask, Body: "New task", To: stringPtr("Worker A"), Supersedes: &noteID, DueMinutes: int64Ptr(10)},
	} {
		replacement.Workspace, replacement.Token = testWorkspace, lead
		if _, err := handler.Member(context.Background(), &replacement, time.Unix(startUnix+3, 0)); !isRejection(err) {
			t.Errorf("%s: expected rejection, got %v", replacement.SubmissionID, err)
		}
	}
	// Old binaries accepted both of these invalid links. Retain the messages and ignore
	// the links during compaction.
	for _, legacy := range []struct {
		to     *string
		target int64
	}{
		{stringPtr("Worker B"), noteID},
		{nil, taskID},
	} {
		posted := mustMember(t, handler, &wire.Post{
			Workspace: testWorkspace, Token: lead, Kind: "note", Body: "Legacy replacement",
			SubmissionID: fmt.Sprintf("legacy-%d", legacy.target), To: legacy.to,
		}, startUnix+4).Result
		postedID, _ := field(posted, "message_id").IntOf()
		_, err := handler.writeResult(context.Background(), testWorkspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			_, err := tx.ExecContext(ctx, "UPDATE message SET supersedes = ? WHERE id = ?", legacy.target, postedID)
			return wire.Value{}, err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	joined := mustMember(t, handler, &wire.Join{
		Workspace: testWorkspace, Code: text(created, "invitations", "Worker A"),
	}, startUnix+5).Result
	bodies := messageBodies(joined)
	if !containsString(bodies, "A's instructions") || !containsString(bodies, "Pool instructions") ||
		containsString(bodies, "Legacy replacement") {
		t.Fatalf("legacy links changed the worker's visible messages: %v", bodies)
	}
}
