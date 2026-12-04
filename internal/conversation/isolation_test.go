package conversation

import (
	"context"
	"errors"
	"fmt"
	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
	"testing"
	"time"
)

func TestIsolatedConversationVisibilityAndPeerRejection(t *testing.T) {
	handler := newTestHandler(t)
	created, err := handler.Member(context.Background(), &wire.Create{
		Workspace:  testWorkspace,
		Brief:      "Isolated mission",
		Initiator:  "Lead",
		OpenInvite: true,
		Invitees: []wire.Slot{
			{Name: "CoLead", Invitation: &wire.Invitation{Name: "CoLead", Role: "co-lead"}},
			{Name: "Worker A"},
			{Name: "Worker B"},
		},
		Isolated: true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatalf("create isolated: %v", err)
	}
	if !field(created.Result, "isolated").Truthy() {
		t.Fatalf("create result missing isolated=true")
	}
	leadToken := text(created.Result, "token")
	coLeadToken := text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(created.Result, "invitations", "CoLead")}, startUnix).Result, "token")
	joinA := mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(created.Result, "invitations", "Worker A")}, startUnix)
	if !field(joinA.Result, "isolated").Truthy() {
		t.Fatalf("join result missing isolated=true")
	}
	workerAToken := text(joinA.Result, "token")
	workerBToken := text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(created.Result, "invitations", "Worker B")}, startUnix).Result, "token")

	// Worker-to-worker post MUST be rejected with the exact KB guidance error.
	_, err = handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "peer-1",
		Body: "Hey Worker B, here is a finding", Kind: "finding", To: stringPtr("Worker B"),
	}, time.Unix(startUnix+1, 0))
	var rejection *core.Rejection
	if !errors.As(err, &rejection) || rejection.Message != isolatedPeerPostError {
		t.Fatalf("worker-to-worker post err = %v, want %q", err, isolatedPeerPostError)
	}

	// Worker -> Lead, Worker -> CoLead, and unaddressed worker posts MUST succeed.
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "a-lead",
		Body: "A report to Lead", Kind: "finding", To: stringPtr("Lead"),
	}, startUnix+2)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "a-unaddr",
		Body: "A private unaddressed note", Kind: "note",
	}, startUnix+3)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerBToken, SubmissionID: "b-colead",
		Body: "B report to CoLead", Kind: "finding", To: stringPtr("CoLead"),
	}, startUnix+4)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerBToken, SubmissionID: "b-blocker",
		Body: "B private blocker", Kind: "blocker",
	}, startUnix+5)

	// Lead posts: targeted task to A, targeted task to B, unaddressed note, and unowned pool task.
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "lead-to-a",
		Body: "Task for A", Kind: "task", To: stringPtr("Worker A"), DueMinutes: int64Ptr(15),
	}, startUnix+6)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "lead-to-b",
		Body: "Task for B", Kind: "task", To: stringPtr("Worker B"), DueMinutes: int64Ptr(15),
	}, startUnix+7)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "lead-note",
		Body: "Lead private unaddressed note", Kind: "note",
	}, startUnix+8)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: coLeadToken, SubmissionID: "pool-1",
		Body: "Shared pool task", Kind: "task", DueMinutes: int64Ptr(20),
	}, startUnix+9)

	// Worker A reading from cursor 0 sees brief + own posts + messages to A + pool task,
	// and NEVER sees Worker B's messages or Lead's messages to Worker B or Lead's unaddressed note.
	readA0 := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: workerAToken, After: 0}, startUnix+10).Result
	if !field(readA0, "isolated").Truthy() {
		t.Fatalf("read page missing isolated=true")
	}
	bodiesA0 := messageBodies(readA0)
	for _, want := range []string{"A report to Lead", "A private unaddressed note", "Task for A", "Shared pool task"} {
		if !containsString(bodiesA0, want) {
			t.Errorf("Worker A after=0 missing %q; got %v", want, bodiesA0)
		}
	}
	for _, forbidden := range []string{"B report to CoLead", "B private blocker", "Task for B", "Lead private unaddressed note"} {
		if containsString(bodiesA0, forbidden) {
			t.Errorf("Worker A after=0 leaked %q; got %v", forbidden, bodiesA0)
		}
	}

	// Worker B posts another message; Worker A catching up after cursor sees nothing and does not wake.
	cursorA, _ := field(readA0, "cursor").IntOf()
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerBToken, SubmissionID: "b-later",
		Body: "B later finding", Kind: "finding", To: stringPtr("Lead"),
	}, startUnix+11)
	readALater := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: workerAToken, After: cursorA}, startUnix+12).Result
	if got := messageBodies(readALater); len(got) != 0 {
		t.Errorf("Worker A saw messages after B posted: %v", got)
	}
	if field(readALater, "wake").Truthy() {
		t.Errorf("Worker A woke for Worker B's message")
	}

	// Lead sees every message in the room.
	readLead := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: leadToken, After: 0}, startUnix+13).Result
	bodiesLead := messageBodies(readLead)
	for _, want := range []string{"A report to Lead", "B report to CoLead", "B private blocker", "B later finding", "Shared pool task"} {
		if !containsString(bodiesLead, want) {
			t.Errorf("Lead missing %q; got %v", want, bodiesLead)
		}
	}

	// A worker joining via open invite must NOT see other workers' earlier messages on join!
	openCode := text(created.Result, "open_invite", "code")
	joinC := mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: openCode, Name: stringPtr("Worker C")}, startUnix+14).Result
	bodiesC := messageBodies(joinC)
	if !containsString(bodiesC, "Shared pool task") {
		t.Errorf("Worker C join missing pool task; got %v", bodiesC)
	}
	for _, forbidden := range []string{"A report to Lead", "A private unaddressed note", "B report to CoLead", "B private blocker", "Task for A", "Task for B"} {
		if containsString(bodiesC, forbidden) {
			t.Errorf("Worker C join leaked %q; got %v", forbidden, bodiesC)
		}
	}
}

func TestIsolatedLaterWakePastPageBoundary(t *testing.T) {
	handler := newTestHandler(t)
	created, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace, Brief: "Paging isolated", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}},
		Isolated: true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	leadToken := text(created.Result, "token")
	workerToken := text(mustMember(t, handler, &wire.Join{
		Workspace: testWorkspace, Code: text(created.Result, "invitations", "Worker A"),
	}, startUnix).Result, "token")

	// Worker A posts pageSize+1 own messages (visible at after=0, none of which wake Worker A).
	for i := range pageSize + 1 {
		mustMember(t, handler, &wire.Post{
			Workspace: testWorkspace, Token: workerToken, SubmissionID: fmt.Sprintf("w-%d", i),
			Body: fmt.Sprintf("own note %d", i), Kind: "note", To: stringPtr("Lead"),
		}, startUnix+int64(i)+1)
	}
	page1 := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: workerToken, After: 0}, startUnix+50).Result
	if field(page1, "wake").Truthy() {
		t.Fatalf("expected wake=false when only own messages span pages")
	}

	// Lead now posts an unowned pool task past the first page -> laterWake must report wake=true.
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "pool-later",
		Body: "Pool task on page 2", Kind: "task", DueMinutes: int64Ptr(10),
	}, startUnix+51)
	page2 := mustMember(t, handler, &wire.Read{Workspace: testWorkspace, Token: workerToken, After: 0}, startUnix+52).Result
	if !field(page2, "wake").Truthy() {
		t.Fatalf("expected wake=true when a pool task sits past page 1")
	}
}

// TestPoolAudienceSurvivesDemotion checks the transcript and a previously installed wake
// filter after the participant who posted the pool task changes role.
func TestPoolAudienceSurvivesDemotion(t *testing.T) {
	handler := newTestHandler(t)
	created := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Initiator: "Lead", Brief: "Isolated task review", Isolated: true,
		Invitees: []wire.Slot{
			{Name: "CoLead", Invitation: &wire.Invitation{Name: "CoLead", Role: "co-lead"}},
			{Name: "Waiting"}, {Name: "Joining"},
		},
	}, startUnix).Result
	lead := text(created, "token")
	coLead := text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace,
		Code: text(created, "invitations", "CoLead")}, startUnix+1).Result, "token")
	waiting := text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace,
		Code: text(created, "invitations", "Waiting")}, startUnix+1).Result, "token")
	request := &wire.Read{Workspace: testWorkspace, Token: waiting}
	before, err := handler.ReadPage(context.Background(), core.Room{Workspace: testWorkspace}, request, time.Unix(startUnix+2, 0))
	if err != nil {
		t.Fatal(err)
	}
	outcome := mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: coLead, SubmissionID: "pool", Kind: kindTask,
		Body: "Check the pool task audience", DueMinutes: int64Ptr(15),
	}, startUnix+3)
	if len(outcome.Added) != 1 || len(outcome.Added[0].Messages) != 1 {
		t.Fatalf("posting the task produced unexpected wakes: %+v", outcome.Added)
	}
	mustMember(t, handler, &wire.SetRole{
		Workspace: testWorkspace, Token: lead, Name: "CoLead", Role: "worker",
	}, startUnix+4)
	added := outcome.Added[0].Messages[0]
	if !before.Filter.Wakes(added) {
		t.Fatal("the already installed filter did not wake for the pool task")
	}
	after, err := handler.ReadPage(context.Background(), core.Room{Workspace: testWorkspace}, request, time.Unix(startUnix+5, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !after.Filter.Wakes(added) || !containsString(messageBodies(after.Page), "Check the pool task audience") {
		t.Fatal("the pool task and its wake must survive demotion")
	}
	joined := mustMember(t, handler, &wire.Join{
		Workspace: testWorkspace, Code: text(created, "invitations", "Joining"),
	}, startUnix+6).Result
	if !containsString(messageBodies(joined), "Check the pool task audience") {
		t.Fatalf("the joining worker lost the pool task: %v", messageBodies(joined))
	}
}
