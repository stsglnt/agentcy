package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
	"sync"
	"testing"
	"time"
)

func TestPoolTasksLifecycleAndRules(t *testing.T) {
	handler := newTestHandler(t)

	// Non-isolated room MUST still reject tasks without an addressee.
	plain := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Brief: "Plain tasks", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}},
	}, startUnix).Result
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: text(plain, "token"), SubmissionID: "no-to",
		Body: "Unassigned in plain", Kind: "task", DueMinutes: int64Ptr(15),
	}, time.Unix(startUnix+1, 0)); !isRejection(err) {
		t.Fatalf("plain unassigned task err = %v, want rejection", err)
	}

	// Isolated room allows unassigned pool tasks from lead/co-lead with due_minutes.
	iso, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace, Brief: "Pool tasks", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}, {Name: "Worker B"}},
		Isolated: true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	room := text(iso.Result, "conversation")
	leadToken := text(iso.Result, "token")
	workerAToken := text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(iso.Result, "invitations", "Worker A")}, startUnix).Result, "token")
	workerBToken := text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(iso.Result, "invitations", "Worker B")}, startUnix).Result, "token")

	// Worker cannot post a pool task.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "w-task",
		Body: "Unauthorized pool task", Kind: "task", DueMinutes: int64Ptr(10),
	}, time.Unix(startUnix+1, 0)); !isRejection(err) {
		t.Fatalf("worker pool task err = %v, want rejection", err)
	}
	// Lead pool task without due_minutes rejected.
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "no-due",
		Body: "Missing timeline", Kind: "task",
	}, time.Unix(startUnix+2, 0)); !isRejection(err) {
		t.Fatalf("pool task without due_minutes err = %v, want rejection", err)
	}
	// Claiming when pool is empty rejected.
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-1", Workspace: testWorkspace, Token: workerAToken}, time.Unix(startUnix+3, 0)); !isRejection(err) {
		t.Fatalf("claim empty pool err = %v, want rejection", err)
	}

	// Post two unassigned pool tasks.
	t1Res := mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "pool-1",
		Body: "Audit auth middleware", Kind: "task", DueMinutes: int64Ptr(25),
	}, startUnix+4).Result
	t1ID, _ := field(t1Res, "message_id").IntOf()
	t2Res := mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "pool-2",
		Body: "Benchmark cache layer", Kind: "task", DueMinutes: int64Ptr(30),
	}, startUnix+5).Result
	t2ID, _ := field(t2Res, "message_id").IntOf()

	// Status shows both tasks in unassigned_tasks, and task_details shows owner=null.
	stBefore := mustMember(t, handler, &wire.Status{Workspace: testWorkspace, Token: leadToken}, startUnix+6).Result
	unassigned := field(stBefore, "unassigned_tasks")
	if len(unassigned.Items) != 2 {
		t.Fatalf("unassigned_tasks count = %d, want 2", len(unassigned.Items))
	}
	var details wire.Value
	if _, err := handler.readResult(context.Background(), testWorkspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		var listErr error
		details, listErr = listTaskDetails(ctx, tx, room, startUnix+6)
		return details, listErr
	}); err != nil {
		t.Fatal(err)
	}
	if ownerField, _ := details.Items[0].Get("owner"); ownerField.Kind != wire.Null {
		t.Fatalf("unassigned task detail owner = %+v, want null", ownerField)
	}

	// Worker A claims earliest unassigned task (taskID=0 -> gets t1ID).
	claim1, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-2", Workspace: testWorkspace, Token: workerAToken}, time.Unix(startUnix+7, 0))
	if err != nil {
		t.Fatalf("claim earliest task: %v", err)
	}
	if !field(claim1.Result, "claimed").Truthy() {
		t.Fatalf("expected claimed=true")
	}
	if gotID, _ := field(claim1.Result, "task_id").IntOf(); gotID != t1ID {
		t.Fatalf("claimed task_id = %d, want %d", gotID, t1ID)
	}
	if gotOwner := text(claim1.Result, "owner"); gotOwner != "Worker A" {
		t.Fatalf("claimed owner = %q, want Worker A", gotOwner)
	}
	if gotBody := text(claim1.Result, "body"); gotBody != "Audit auth middleware" {
		t.Fatalf("claimed body = %q, want Audit auth middleware", gotBody)
	}
	if len(claim1.Added) == 0 {
		t.Fatalf("ClaimTask should emit targeted Added wake for leaders")
	}

	// Worker B trying to claim already-claimed t1ID is rejected.
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-3", Workspace: testWorkspace, Token: workerBToken, TaskID: int64Ptr(t1ID)}, time.Unix(startUnix+8, 0)); !isRejection(err) {
		t.Fatalf("double claim t1 err = %v, want rejection", err)
	}
	// Worker B claims explicit t2ID.
	claim2, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-4", Workspace: testWorkspace, Token: workerBToken, TaskID: int64Ptr(t2ID)}, time.Unix(startUnix+9, 0))
	if err != nil {
		t.Fatalf("claim t2: %v", err)
	}
	if gotID, _ := field(claim2.Result, "task_id").IntOf(); gotID != t2ID {
		t.Fatalf("claimed task_id = %d, want %d", gotID, t2ID)
	}

	// Status now shows t1 under Worker A, t2 under Worker B, and no unassigned_tasks.
	stAfter := mustMember(t, handler, &wire.Status{Workspace: testWorkspace, Token: leadToken}, startUnix+10).Result
	if stAfter.Has("unassigned_tasks") {
		t.Fatalf("expected no unassigned_tasks after all claimed")
	}
	if len(field(stAfter, "members", "Worker A", "open_tasks").Items) != 1 {
		t.Fatalf("Worker A open_tasks = %v, want 1", field(stAfter, "members", "Worker A", "open_tasks"))
	}
	if len(field(stAfter, "members", "Worker B", "open_tasks").Items) != 1 {
		t.Fatalf("Worker B open_tasks = %v, want 1", field(stAfter, "members", "Worker B", "open_tasks"))
	}

	// Worker A can block, resume, and close t1; Worker B cannot resume t1.
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "blk-1",
		Body: "Waiting for schema", Kind: "blocker", ReplyTo: int64Ptr(t1ID),
	}, startUnix+11)
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: workerBToken, SubmissionID: "res-b",
		Body: "Trying to hijack", Kind: "resume", ReplyTo: int64Ptr(t1ID),
	}, time.Unix(startUnix+12, 0)); !isRejection(err) {
		t.Fatalf("non-owner resume err = %v, want rejection", err)
	}
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "res-a",
		Body: "Unblocked", Kind: "resume", ReplyTo: int64Ptr(t1ID),
	}, startUnix+13)
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: workerAToken, SubmissionID: "done-a",
		Body: "Audit complete", Kind: "done", ReplyTo: int64Ptr(t1ID),
	}, startUnix+14)

	// Claiming a done task returns "Task is already closed".
	_, err = handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-5", Workspace: testWorkspace, Token: workerBToken, TaskID: int64Ptr(t1ID)}, time.Unix(startUnix+15, 0))
	var rej *core.Rejection
	if !errors.As(err, &rej) || rej.Message != "Task is already closed" {
		t.Fatalf("claim closed task err = %v, want Task is already closed", err)
	}

	// Security negative checks on ClaimTask.
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-6", Workspace: testWorkspace, Token: "invalid-token"}, time.Unix(startUnix+16, 0)); !isRejection(err) {
		t.Fatalf("invalid token claim err = %v, want rejection", err)
	}
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-7", Workspace: testWorkspace, Token: workerAToken, TaskID: int64Ptr(-5)}, time.Unix(startUnix+16, 0)); !isRejection(err) {
		t.Fatalf("negative taskID claim err = %v, want rejection", err)
	}
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-8", Workspace: testWorkspace, Token: workerAToken, TaskID: int64Ptr(999999)}, time.Unix(startUnix+16, 0)); !isRejection(err) {
		t.Fatalf("unknown taskID claim err = %v, want rejection", err)
	}

	// Retiring Worker B and closing conversation prevent claiming.
	mustMember(t, handler, &wire.Retire{Workspace: testWorkspace, Token: leadToken, Name: "Worker B"}, startUnix+17)
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-9", Workspace: testWorkspace, Token: workerBToken}, time.Unix(startUnix+18, 0)); !isRejection(err) {
		t.Fatalf("retired worker claim err = %v, want rejection", err)
	}
	mustMember(t, handler, &wire.Close{Workspace: testWorkspace, Token: leadToken}, startUnix+19)
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-10", Workspace: testWorkspace, Token: workerAToken}, time.Unix(startUnix+20, 0)); !isRejection(err) {
		t.Fatalf("closed room claim err = %v, want rejection", err)
	}
}

func TestClaimTaskConcurrentAtomicity(t *testing.T) {
	handler := newTestHandler(t)
	const workers = 8
	const tasks = 3
	slots := make([]wire.Slot, 0, workers)
	for i := range workers {
		slots = append(slots, wire.Slot{Name: fmt.Sprintf("Worker %d", i+1)})
	}
	iso, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace, Brief: "Concurrent pool", Initiator: "Lead", Invitees: slots,
		Isolated: true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	leadToken := text(iso.Result, "token")
	workerTokens := make([]string, workers)
	for i, slot := range slots {
		joined := mustMember(t, handler, &wire.Join{
			Workspace: testWorkspace, Code: text(iso.Result, "invitations", slot.Name),
		}, startUnix)
		workerTokens[i] = text(joined.Result, "token")
	}
	expectedTasks := map[int64]bool{}
	for i := range tasks {
		res := mustMember(t, handler, &wire.Post{
			Workspace: testWorkspace, Token: leadToken, SubmissionID: fmt.Sprintf("pool-%d", i),
			Body: fmt.Sprintf("Pool job %d", i), Kind: "task", DueMinutes: int64Ptr(20),
		}, startUnix+int64(i)+1).Result
		id, _ := field(res, "message_id").IntOf()
		expectedTasks[id] = true
	}

	// Race 8 workers claiming taskID=0 against 3 pool tasks.
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := map[int64]string{}
	rejections := 0
	for i, tok := range workerTokens {
		wg.Add(1)
		go func(idx int, token string) {
			defer wg.Done()
			<-start
			out, claimErr := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-11", Workspace: testWorkspace, Token: token}, time.Unix(startUnix+100+int64(idx), 0))
			mu.Lock()
			defer mu.Unlock()
			if claimErr != nil {
				if !isRejection(claimErr) {
					t.Errorf("worker %d unexpected error: %v", idx, claimErr)
					return
				}
				rejections++
				return
			}
			id, _ := field(out.Result, "task_id").IntOf()
			owner := text(out.Result, "owner")
			if prev, dup := claimed[id]; dup {
				t.Errorf("task %d double-claimed by %s and %s", id, prev, owner)
			}
			claimed[id] = owner
		}(i, tok)
	}
	close(start)
	wg.Wait()

	if len(claimed) != tasks {
		t.Fatalf("claimed %d tasks, want %d (claimed=%v)", len(claimed), tasks, claimed)
	}
	if rejections != workers-tasks {
		t.Fatalf("rejections = %d, want %d", rejections, workers-tasks)
	}
	for id := range expectedTasks {
		if _, ok := claimed[id]; !ok {
			t.Errorf("pool task %d was never claimed", id)
		}
	}

	// Now post 1 explicit task and race all 8 workers on that exact taskID.
	singleRes := mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "pool-single",
		Body: "Single contended task", Kind: "task", DueMinutes: int64Ptr(15),
	}, startUnix+200).Result
	singleID, _ := field(singleRes, "message_id").IntOf()

	start2 := make(chan struct{})
	winners := 0
	rejections2 := 0
	for i, tok := range workerTokens {
		wg.Add(1)
		go func(idx int, token string) {
			defer wg.Done()
			<-start2
			_, claimErr := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-12", Workspace: testWorkspace, Token: token, TaskID: int64Ptr(singleID)}, time.Unix(startUnix+300+int64(idx), 0))
			mu.Lock()
			defer mu.Unlock()
			if claimErr != nil {
				if !isRejection(claimErr) {
					t.Errorf("worker %d explicit claim unexpected error: %v", idx, claimErr)
					return
				}
				rejections2++
				return
			}
			winners++
		}(i, tok)
	}
	close(start2)
	wg.Wait()

	if winners != 1 || rejections2 != workers-1 {
		t.Fatalf("explicit task race: winners=%d rejections=%d, want 1 and %d", winners, rejections2, workers-1)
	}
}

func TestOperatorCreateIsolatedAndDeprecatePoolTasks(t *testing.T) {
	handler := newTestHandler(t)
	checkout := t.TempDir()
	created, err := handler.Operator(context.Background(), &wire.OperatorCreate{
		CheckoutHeader: wire.CheckoutHeader{Directory: checkout},
		Brief:          "Operator isolated room",
		Lead:           "Lead",
		Invitees:       []wire.Slot{{Name: "Worker A"}, {Name: "Worker B"}},
		Isolated:       true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatalf("operator create isolated: %v", err)
	}
	if !field(created.Result, "isolated").Truthy() {
		t.Fatalf("operator create result missing isolated=true")
	}
	room := text(created.Result, "conversation")
	workspace, err := handler.checkoutWorkspace(checkout)
	if err != nil {
		t.Fatal(err)
	}
	invitations := field(created.Result, "invitations").Items
	codes := map[string]string{}
	for _, item := range invitations {
		codes[text(item, "participant")] = text(item, "code")
	}
	leadToken := text(mustMember(t, handler, &wire.Join{Workspace: workspace, Code: codes["Lead"]}, startUnix).Result, "token")
	workerAToken := text(mustMember(t, handler, &wire.Join{Workspace: workspace, Code: codes["Worker A"]}, startUnix).Result, "token")

	// Lead posts an unassigned pool task, then human closes with deprecate_tasks=true.
	taskRes := mustMember(t, handler, &wire.Post{
		Workspace: workspace, Token: leadToken, SubmissionID: "op-pool-1",
		Body: "Unclaimed task to deprecate", Kind: "task", DueMinutes: int64Ptr(15),
	}, startUnix+1).Result
	taskID, _ := field(taskRes, "message_id").IntOf()

	if _, err := handler.Operator(context.Background(), &wire.OperatorClose{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: checkout}, Conversation: room},
		DeprecateTasks:     true,
	}, time.Unix(startUnix+2, 0)); err != nil {
		t.Fatalf("OperatorClose: %v", err)
	}
	tasksOut, err := handler.Operator(context.Background(), &wire.OperatorTasks{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: checkout}, Conversation: room},
	}, time.Unix(startUnix+3, 0))
	if err != nil {
		t.Fatalf("OperatorTasks: %v", err)
	}
	items := field(tasksOut.Result, "tasks").Items
	if len(items) != 1 || text(items[0], "state") != "deprecated" {
		t.Fatalf("expected deprecated task, got %v", tasksOut.Result)
	}
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-13", Workspace: workspace, Token: workerAToken, TaskID: int64Ptr(taskID)}, time.Unix(startUnix+4, 0)); !isRejection(err) {
		t.Fatalf("claim on closed/deprecated room err = %v, want rejection", err)
	}
}

// TestClaimTaskReplayKeepsTheNextTaskAvailable retries the original selection and
// verifies that a different participant can still claim the next task.
func TestClaimTaskReplayKeepsTheNextTaskAvailable(t *testing.T) {
	handler := newTestHandler(t)
	created := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Initiator: "Lead", Brief: "Retry claims", Isolated: true,
		Invitees: []wire.Slot{{Name: "Worker A"}, {Name: "Worker B"}},
	}, startUnix).Result
	lead := text(created, "token")
	joinWorker := func(name string) string {
		return text(mustMember(t, handler, &wire.Join{Workspace: testWorkspace,
			Code: text(created, "invitations", name)}, startUnix+1).Result, "token")
	}
	workerA, workerB := joinWorker("Worker A"), joinWorker("Worker B")
	var taskIDs []int64
	for _, body := range []string{"First task", "Second task"} {
		task := mustMember(t, handler, &wire.Post{
			Workspace: testWorkspace, Token: lead, SubmissionID: body,
			Kind: kindTask, Body: body, DueMinutes: int64Ptr(10),
		}, startUnix+2).Result
		id, _ := field(task, "message_id").IntOf()
		taskIDs = append(taskIDs, id)
	}
	claim := &wire.ClaimTask{Workspace: testWorkspace, Token: workerA, SubmissionID: "attempt"}
	first := mustMember(t, handler, claim, startUnix+3)
	replay := mustMember(t, handler, claim, startUnix+4)
	if replay.Result.Compact() != first.Result.Compact() || len(replay.Added) != 0 || len(replay.Notify) != 0 {
		t.Fatalf("claim retry did not replay the original receipt: %+v", replay)
	}
	claim.TaskID = &taskIDs[1]
	if _, err := handler.Member(context.Background(), claim, time.Unix(startUnix+5, 0)); !isRejection(err) {
		t.Fatalf("changing the task for the same submission ID: %v", err)
	}
	other := mustMember(t, handler, &wire.ClaimTask{
		Workspace: testWorkspace, Token: workerB, SubmissionID: claim.SubmissionID, TaskID: &taskIDs[1],
	}, startUnix+6).Result
	if got, _ := field(other, "task_id").IntOf(); got != taskIDs[1] {
		t.Fatalf("second worker claimed task %d, want %d", got, taskIDs[1])
	}
}
