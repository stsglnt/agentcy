package conversation

import (
	"context"
	"database/sql"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/fresh"
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// pauseRoom is a conversation with a lead and a joined manual worker, served by a
// handler whose fresh runs go to a stub.
type pauseRoom struct {
	t           *testing.T
	ctx         context.Context
	shared      Shared
	handler     *Handler
	runs        *stubFreshRuns
	checkout    string
	workspace   string
	room        string
	leadToken   string
	workerToken string
}

// newPauseRoom creates the conversation with the manual worker Worker and a plugin slot
// Runner that has not launched yet.
func newPauseRoom(t *testing.T) *pauseRoom {
	t.Helper()
	dataDir := t.TempDir()
	checkout, err := paths.RealPath(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := paths.WorkspaceKey(checkout, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	plugins := `{"plugins":{"glm":{"command":["/bin/echo"],"model":"zai/glm-5"}}}`
	if err := os.WriteFile(filepath.Join(dataDir, "plugins.json"), []byte(plugins), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := newTestShared(t, dataDir, log.New(io.Discard, "", 0))
	runs := &stubFreshRuns{ready: true}
	room := &pauseRoom{
		t: t, ctx: context.Background(), shared: shared, handler: NewHandler(shared, os.Environ(), runs),
		runs: runs, checkout: checkout, workspace: workspace,
	}
	created := room.member(&wire.Create{
		Workspace: workspace, Brief: "Pause test", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker"}, {Name: "Runner"}}, Directory: &checkout,
	}, 0)
	room.room = text(created.Result, "conversation")
	room.leadToken = text(created.Result, "token")
	joined := room.member(&wire.Join{Workspace: workspace, Code: text(created.Result, "invitations", "Worker")}, 0)
	room.workerToken = text(joined.Result, "token")
	return room
}

// intField reads an integer member of a result, zero when it is missing.
func intField(value wire.Value, keys ...string) int64 {
	number, _ := field(value, keys...).IntOf()
	return number
}

// at returns the test time seconds after startUnix.
func at(seconds int64) time.Time {
	return time.Unix(startUnix+seconds, 0)
}

// member sends a member request that must succeed.
func (room *pauseRoom) member(request wire.Request, seconds int64) core.Outcome {
	room.t.Helper()
	outcome, err := room.handler.Member(room.ctx, request, at(seconds))
	if err != nil {
		room.t.Fatalf("%s: %v", request.Action(), err)
	}
	return outcome
}

// operator sends an operator request that must succeed.
func (room *pauseRoom) operator(request wire.OperatorRequest, seconds int64) core.Outcome {
	room.t.Helper()
	outcome, err := room.handler.Operator(room.ctx, request, at(seconds))
	if err != nil {
		room.t.Fatalf("%s: %v", request.Action(), err)
	}
	return outcome
}

// header names the room for an operator request.
func (room *pauseRoom) header() wire.ConversationHeader {
	return wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: room.checkout}, Conversation: room.room}
}

// status reads the conversation status as the lead.
func (room *pauseRoom) status(seconds int64) wire.Value {
	return room.member(&wire.Status{Workspace: room.workspace, Token: room.leadToken}, seconds).Result
}

// workerPost posts a note as the worker and returns the refusal, or "".
func (room *pauseRoom) workerPost(id string, seconds int64) string {
	_, err := room.handler.Member(room.ctx, &wire.Post{
		Workspace: room.workspace, Token: room.workerToken, SubmissionID: id, Body: "Progress " + id,
	}, at(seconds))
	if err != nil {
		return err.Error()
	}
	return ""
}

// assignTask gives Worker a task due in dueMinutes and returns its ID.
func (room *pauseRoom) assignTask(id string, dueMinutes int64, seconds int64) int64 {
	worker := "Worker"
	posted := room.member(&wire.Post{
		Workspace: room.workspace, Token: room.leadToken, SubmissionID: id, Body: "Task " + id,
		Kind: kindTask, To: &worker, DueMinutes: &dueMinutes,
	}, seconds)
	return intField(posted.Result, "message_id")
}

// workerTask returns the open task entry of Worker with the ID.
func (room *pauseRoom) workerTask(id int64, seconds int64) wire.Value {
	room.t.Helper()
	for _, entry := range field(room.status(seconds), "members", "Worker", "open_tasks").Items {
		if intField(entry, "id") == id {
			return entry
		}
	}
	room.t.Fatalf("task %d is not open", id)
	return wire.Value{}
}

// execute runs one statement in the room's store.
func (room *pauseRoom) execute(statement string, arguments ...any) {
	room.t.Helper()
	opened, err := room.shared.Stores.Open(room.ctx, room.workspace)
	if err != nil {
		room.t.Fatal(err)
	}
	if err := opened.Write(room.ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(room.ctx, statement, arguments...)
		return execErr
	}); err != nil {
		room.t.Fatal(err)
	}
}

func TestPauseStopsChatWritesUntilResume(t *testing.T) {
	room := newPauseRoom(t)
	paused := room.member(&wire.Pause{Workspace: room.workspace, Token: room.leadToken}, 10)
	if !field(paused.Result, "paused").Truthy() || len(paused.Notify) != 1 {
		t.Fatalf("pause = %s, notify %v", paused.Result.Compact(), paused.Notify)
	}
	status := room.status(11)
	if !field(status, "paused").Truthy() || intField(status, "paused_at") != startUnix+10 {
		t.Errorf("status while paused = %s", status.Compact())
	}
	if refusal := room.workerPost("p1", 12); refusal != conversationPaused {
		t.Errorf("worker post while paused = %q, want %q", refusal, conversationPaused)
	}
	if _, err := room.handler.Member(room.ctx, &wire.Pause{Workspace: room.workspace, Token: room.workerToken}, at(12)); err == nil {
		t.Error("a worker paused the conversation")
	}
	// A repeated pause is safe, and the human can still post.
	room.member(&wire.Pause{Workspace: room.workspace, Token: room.leadToken}, 13)
	room.operator(&wire.OperatorPost{ConversationHeader: room.header(), SubmissionID: "h1", Body: "Waiting on review", Kind: "note"}, 14)

	page := room.member(&wire.Read{Workspace: room.workspace, Token: room.workerToken, After: 0}, 15).Result
	if !field(page, "paused").Truthy() {
		t.Errorf("read while paused = %s, want paused", page.Compact())
	}

	resumed := room.operator(&wire.OperatorResume{ConversationHeader: room.header()}, 20)
	if !field(resumed.Result, "resumed").Truthy() || field(resumed.Result, "relaunched").Kind != wire.Null {
		t.Errorf("resume = %s, want resumed without relaunched", resumed.Result.Compact())
	}
	if field(room.status(21), "paused").Truthy() {
		t.Error("status still paused after resume")
	}
	if refusal := room.workerPost("p2", 22); refusal != "" {
		t.Errorf("worker post after resume refused: %s", refusal)
	}
}

func TestPauseIsForOpenConversationsAndCloseEndsIt(t *testing.T) {
	room := newPauseRoom(t)
	room.operator(&wire.OperatorPause{ConversationHeader: room.header()}, 10)
	room.member(&wire.Close{Workspace: room.workspace, Token: room.leadToken}, 20)
	if _, err := room.handler.Operator(room.ctx, &wire.OperatorPause{ConversationHeader: room.header()}, at(21)); err == nil || err.Error() != conversationClosed {
		t.Errorf("pause of a closed conversation = %v, want %q", err, conversationClosed)
	}
	room.member(&wire.Reopen{Workspace: room.workspace, Token: room.leadToken}, 30)
	if field(room.status(31), "paused").Truthy() {
		t.Error("a reopened conversation is still paused")
	}
	if refusal := room.workerPost("after-reopen", 32); refusal != "" {
		t.Errorf("worker post after reopen refused: %s", refusal)
	}
}

func TestPauseStopsFreshRunsAndResumeRelaunchesThem(t *testing.T) {
	room := newPauseRoom(t)
	launched := room.member(&wire.Launch{Workspace: room.workspace, Token: room.leadToken, Name: "Runner", Plugin: "glm"}, 5)
	firstRun := text(launched.Result, "assignment_id")
	room.member(&wire.Pause{Workspace: room.workspace, Token: room.leadToken}, 10)

	assignments := NewAssignmentStore(room.shared)
	pending, err := assignments.Pending(room.ctx, room.workspace)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending runs = %v, %v", pending, err)
	}
	if reason := fresh.StopReason(pending[0], at(11)); reason != fresh.StateCancelled {
		t.Fatalf("stop reason while paused = %q, want cancelled", reason)
	}
	if _, err := room.handler.Member(room.ctx, &wire.Launch{
		Workspace: room.workspace, Token: room.leadToken, Name: "Runner", Plugin: "glm", Relaunch: true,
	}, at(12)); err == nil || err.Error() != launchWhilePaused {
		t.Errorf("launch while paused = %v, want %q", err, launchWhilePaused)
	}
	// The worker cancels the run, as it does for a run whose stop reason is cancelled.
	if _, err := assignments.Record(room.ctx, pending[0], fresh.StateCancelled, fresh.RunResult{}, at(13)); err != nil {
		t.Fatal(err)
	}

	resumed := room.member(&wire.Resume{Workspace: room.workspace, Token: room.leadToken}, 20)
	relaunched := field(resumed.Result, "relaunched")
	if relaunched.Len() != 1 || relaunched.Items[0].StringOf() != "Runner" {
		t.Fatalf("resume = %s, want Runner relaunched", resumed.Result.Compact())
	}
	if len(room.runs.dispatched) != 2 {
		t.Fatalf("dispatched %d runs, want the launch and the relaunch", len(room.runs.dispatched))
	}
	pending, err = assignments.Pending(room.ctx, room.workspace)
	if err != nil || len(pending) != 1 || pending[0].ID == firstRun || pending[0].Paused {
		t.Fatalf("pending after resume = %+v, %v", pending, err)
	}
	if reason := fresh.StopReason(pending[0], at(21)); reason != "" {
		t.Errorf("relaunched run stop reason = %q, want none", reason)
	}
	// A second resume relaunches nothing.
	again := room.member(&wire.Resume{Workspace: room.workspace, Token: room.leadToken}, 22)
	if field(again.Result, "relaunched").Kind != wire.Null || len(room.runs.dispatched) != 2 {
		t.Errorf("repeated resume = %s, dispatched %d", again.Result.Compact(), len(room.runs.dispatched))
	}
}

func TestResumeLetsARunThatIsStillStoppingGoOn(t *testing.T) {
	room := newPauseRoom(t)
	room.member(&wire.Launch{Workspace: room.workspace, Token: room.leadToken, Name: "Runner", Plugin: "glm"}, 5)
	room.member(&wire.Pause{Workspace: room.workspace, Token: room.leadToken}, 10)
	resumed := room.member(&wire.Resume{Workspace: room.workspace, Token: room.leadToken}, 11)
	if field(resumed.Result, "relaunched").Kind != wire.Null || len(room.runs.dispatched) != 1 {
		t.Errorf("resume = %s, dispatched %d, want no relaunch", resumed.Result.Compact(), len(room.runs.dispatched))
	}
	pending, err := NewAssignmentStore(room.shared).Pending(room.ctx, room.workspace)
	if err != nil || len(pending) != 1 || fresh.StopReason(pending[0], at(12)) != "" {
		t.Errorf("pending after resume = %+v, %v; want the run to go on", pending, err)
	}
}

func TestResumeRecordsARelaunchItCannotDo(t *testing.T) {
	room := newPauseRoom(t)
	launched := room.member(&wire.Launch{Workspace: room.workspace, Token: room.leadToken, Name: "Runner", Plugin: "glm"}, 5)
	room.operator(&wire.OperatorPause{ConversationHeader: room.header()}, 10)
	room.execute("UPDATE assignment SET state=? WHERE id=?", fresh.StateCancelled, text(launched.Result, "assignment_id"))
	if err := os.Remove(filepath.Join(room.shared.Stores.DataDir(), "plugins.json")); err != nil {
		t.Fatal(err)
	}
	resumed := room.operator(&wire.OperatorResume{ConversationHeader: room.header()}, 20)
	if relaunched := field(resumed.Result, "relaunched"); relaunched.Kind != wire.Array || relaunched.Len() != 0 {
		t.Fatalf("resume = %s, want an empty relaunched list", resumed.Result.Compact())
	}
	page := room.member(&wire.Read{Workspace: room.workspace, Token: room.leadToken, After: 0}, 21).Result
	found := false
	for _, message := range field(page, "messages").Items {
		if text(message, "body") == "The resume could not relaunch the fresh run for Runner: "+pluginNotConfigured+". Relaunch it by hand." {
			found = true
		}
	}
	if !found {
		t.Errorf("no relaunch failure event in %s", page.Compact())
	}
}

func TestPausedTimeDoesNotCountTowardDueTimes(t *testing.T) {
	room := newPauseRoom(t)
	late := room.assignTask("late", 1, 0)
	task := room.assignTask("main", 10, 0)
	room.member(&wire.Pause{Workspace: room.workspace, Token: room.leadToken}, 5*60)

	// While paused the due time moves with the clock, so the task never goes overdue.
	during := room.workerTask(task, 30*60)
	if field(during, "overdue").Truthy() || intField(during, "due") != startUnix+35*60 {
		t.Errorf("task while paused = %s, want due %d and not overdue", during.Compact(), startUnix+35*60)
	}
	// A task that was overdue before the pause stays overdue.
	if !field(room.workerTask(late, 30*60), "overdue").Truthy() {
		t.Error("a task that was already overdue lost its overdue flag")
	}

	room.member(&wire.Resume{Workspace: room.workspace, Token: room.leadToken}, 30*60)
	after := room.workerTask(task, 34*60)
	if field(after, "overdue").Truthy() || intField(after, "due") != startUnix+35*60 {
		t.Errorf("task after resume = %s, want due %d and not overdue", after.Compact(), startUnix+35*60)
	}
	if !field(room.workerTask(task, 36*60), "overdue").Truthy() {
		t.Error("task is not overdue after its moved due time")
	}
}

func TestPausedDueAddsOnlyPausesInsideTheTaskClock(t *testing.T) {
	due := sql.NullInt64{Int64: 1600, Valid: true}
	cases := []struct {
		name    string
		windows []pauseWindow
		want    int64
	}{
		{"no pause", nil, 1600},
		{"pause before the task", []pauseWindow{{start: 100, end: 900}}, 1600},
		{"pause across the start", []pauseWindow{{start: 900, end: 1100}}, 1700},
		{"pause inside", []pauseWindow{{start: 1200, end: 1500}}, 1900},
		{"pause after the due time", []pauseWindow{{start: 1700, end: 2000}}, 1600},
		{"second pause inside the moved due time", []pauseWindow{{start: 1200, end: 1500}, {start: 1800, end: 1850}}, 1950},
	}
	for _, test := range cases {
		if got := pausedDue(due, 1000, test.windows); got.Int64 != test.want {
			t.Errorf("%s: due %d, want %d", test.name, got.Int64, test.want)
		}
	}
	if got := pausedDue(sql.NullInt64{}, 1000, []pauseWindow{{start: 1100, end: 1200}}); got.Valid {
		t.Errorf("a task without a due time got %d", got.Int64)
	}
}
