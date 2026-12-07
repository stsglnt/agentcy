package conversation

import (
	"database/sql"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// goalHarness is a conversation with a lead, a co-lead and two workers. Worker B has not
// joined yet, so a later join shows what a new member receives.
type goalHarness struct {
	*cacheHarness
	workerBCode string
}

// newGoalHarness creates the conversation. isolated switches isolated task mode on.
func newGoalHarness(t *testing.T, isolated bool) *goalHarness {
	t.Helper()
	create := wire.Create{
		Isolated: isolated,
		Invitees: []wire.Slot{
			{Name: "Co", Invitation: &wire.Invitation{Name: "Co", Role: "co-lead"}},
			{Name: "Worker A"},
			{Name: "Worker B"},
		},
	}
	h := newCacheHarness(t, create, "Co", "Worker A")
	// The create result is not kept by newCacheHarness, so reinvite Worker B for its code.
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker B"})
	return &goalHarness{cacheHarness: h, workerBCode: text(invited, "code")}
}

// setGoal sends set_goal as name and returns the result.
func (h *goalHarness) setGoal(name string, member *string, goalText string, state *string) wire.Value {
	h.t.Helper()
	h.now++
	return h.member(&wire.SetGoal{Workspace: h.workspace, Token: h.tokens[name], Member: member, Text: goalText, State: state})
}

// setGoalRefused sends set_goal as name and returns the refusal.
func (h *goalHarness) setGoalRefused(name string, member *string, goalText string) string {
	h.t.Helper()
	h.now++
	_, err := h.handler.Member(h.ctx, &wire.SetGoal{Workspace: h.workspace, Token: h.tokens[name], Member: member, Text: goalText}, time.Unix(h.now, 0))
	if !isRejection(err) {
		h.t.Fatalf("set_goal as %s: err = %v, want a refusal", name, err)
	}
	return err.Error()
}

// writeStoreCount stores the first column of a count query on the store.
func (h *goalHarness) writeStoreCount(count *int, query string, arguments ...any) {
	h.t.Helper()
	opened, err := h.shared.Stores.Open(h.ctx, h.workspace)
	if err != nil {
		h.t.Fatal(err)
	}
	err = opened.Read(h.ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(h.ctx, query, arguments...).Scan(count)
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// read reads everything the member can see from a cursor.
func (h *goalHarness) read(name string, after int64) wire.Value {
	h.t.Helper()
	return h.member(&wire.Read{Workspace: h.workspace, Token: h.tokens[name], After: after})
}

// goalMessages returns the goal messages of a read as "to: body" lines, to is empty for the team goal.
func goalMessages(page wire.Value) []string {
	var lines []string
	for _, message := range field(page, "messages").Items {
		if kind := text(message, "kind"); kind != "goal" {
			continue
		}
		lines = append(lines, text(message, "to")+": "+text(message, "body"))
	}
	return lines
}

// sameLines reports whether two slices hold the same lines in order.
func sameLines(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

func TestLeadSetsTeamAndMemberGoals(t *testing.T) {
	h := newGoalHarness(t, false)
	team := h.setGoal("Lead", nil, "Ship the retry fix", nil)
	if got := text(team, "goal", "text") + "|" + text(team, "goal", "state") + "|" + text(team, "goal", "author"); got != "Ship the retry fix|active|Lead" {
		t.Errorf("team goal result = %s", team.Compact())
	}
	if _, found := field(team, "goal").Get("member"); found {
		t.Errorf("the team goal names a member: %s", team.Compact())
	}
	member := h.setGoal("Lead", pointer("worker a"), "Fix the flaky test", pointer("active"))
	if got := text(member, "goal", "member"); got != "Worker A" {
		t.Errorf("member goal names %q, want Worker A", got)
	}
	teamMessage, _ := field(team, "goal", "message").IntOf()
	if id, _ := field(team, "message_id").IntOf(); id != teamMessage {
		t.Errorf("message_id %d differs from goal.message %d", id, teamMessage)
	}

	page := h.read("Lead", 0)
	want := []string{": active: Ship the retry fix", "Worker A: active: Fix the flaky test"}
	if got := goalMessages(page); !sameLines(got, want) {
		t.Errorf("goal messages = %q, want %q", got, want)
	}
	leadGoals := field(page, "goals")
	if text(leadGoals, "team", "text") != "Ship the retry fix" || len(field(leadGoals, "members").Items) != 1 {
		t.Errorf("lead goals = %s", leadGoals.Compact())
	}
	if _, found := leadGoals.Get("mine"); found {
		t.Errorf("a lead without a goal of its own has mine: %s", leadGoals.Compact())
	}
	workerGoals := field(h.read("Worker A", 0), "goals")
	if text(workerGoals, "team", "text") != "Ship the retry fix" || text(workerGoals, "mine", "text") != "Fix the flaky test" {
		t.Errorf("worker goals = %s", workerGoals.Compact())
	}
	if _, found := workerGoals.Get("members"); found {
		t.Errorf("a worker sees every goal: %s", workerGoals.Compact())
	}
	if keys := field(workerGoals, "mine").Keys(); !sameLines(keys, []string{"member", "text", "state", "author", "updated", "message"}) {
		t.Errorf("goal fields = %v", keys)
	}
}

func TestWorkerCannotSetGoalsAndTargetsAreChecked(t *testing.T) {
	h := newGoalHarness(t, false)
	if got := h.setGoalRefused("Worker A", nil, "My own plan"); got != "Only a lead, co-lead or the human can set goals" {
		t.Errorf("worker refusal = %q", got)
	}
	if got := h.setGoalRefused("Lead", pointer("Nobody"), "x"); got != unknownParticipant {
		t.Errorf("unknown member refusal = %q", got)
	}
	h.operator(h.handler, &wire.OperatorPost{ConversationHeader: h.conversationHeader(), SubmissionID: "human-1", Body: "Hello", Kind: "note"})
	if got := h.setGoalRefused("Lead", pointer("Human"), "x"); got != "Cannot set a goal for Human" {
		t.Errorf("human target refusal = %q", got)
	}
	h.member(&wire.Retire{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker A"})
	if got := h.setGoalRefused("Lead", pointer("Worker A"), "x"); got != "Participant is retired: Worker A" {
		t.Errorf("retired member refusal = %q", got)
	}
	if goals := field(h.read("Lead", 0), "goals"); len(goals.Keys()) != 0 {
		t.Errorf("a refused change left goals: %s", goals.Compact())
	}
}

func TestLeadCannotSetGoalsWhilePaused(t *testing.T) {
	h := newGoalHarness(t, false)
	h.now++
	h.member(&wire.Pause{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if got := h.setGoalRefused("Lead", nil, "Ship the retry fix"); got != conversationPaused {
		t.Errorf("set_goal while paused = %q, want %q", got, conversationPaused)
	}
	h.now++
	h.member(&wire.Resume{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if got := text(field(h.setGoal("Lead", nil, "Ship the retry fix", nil), "goal"), "text"); got != "Ship the retry fix" {
		t.Errorf("team goal after resume = %q", got)
	}
}

func TestGoalStateChangeClearAndRetry(t *testing.T) {
	h := newGoalHarness(t, false)
	first := h.setGoal("Lead", pointer("Worker A"), "Fix the flaky test", nil)
	retry := h.setGoal("Lead", pointer("Worker A"), "Fix the flaky test", pointer("active"))
	if text(first, "message_id") != text(retry, "message_id") || len(goalMessages(h.read("Lead", 0))) != 1 {
		t.Errorf("a retry wrote a second goal message: %s then %s", first.Compact(), retry.Compact())
	}
	met := h.setGoal("Co", pointer("Worker A"), "Fix the flaky test", pointer("met"))
	if got := text(met, "goal", "state") + "|" + text(met, "goal", "author"); got != "met|Co" {
		t.Errorf("after met: %s", met.Compact())
	}
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Worker A"]})
	if got := text(status, "members", "Worker A", "goal") + "|" + text(status, "members", "Worker A", "goal_state"); got != "Fix the flaky test|met" {
		t.Errorf("status member goal = %s", field(status, "members", "Worker A").Compact())
	}
	cleared := h.setGoal("Lead", pointer("Worker A"), "", nil)
	if _, found := cleared.Get("message_id"); !found || !field(cleared, "cleared").Truthy() {
		t.Errorf("clear result = %s", cleared.Compact())
	}
	again := h.setGoal("Lead", pointer("Worker A"), "", nil)
	if _, found := again.Get("message_id"); found {
		t.Errorf("clearing an absent goal wrote a message: %s", again.Compact())
	}
	page := h.read("Lead", 0)
	want := []string{"Worker A: active: Fix the flaky test", "Worker A: met: Fix the flaky test", "Worker A: cleared"}
	if got := goalMessages(page); !sameLines(got, want) {
		t.Errorf("goal messages = %q, want %q", got, want)
	}
	if goals := field(page, "goals"); len(goals.Keys()) != 0 {
		t.Errorf("a cleared goal is still listed: %s", goals.Compact())
	}
	status = h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if _, found := field(status, "members", "Worker A").Get("goal"); found {
		t.Errorf("a cleared goal is still in the status: %s", status.Compact())
	}
}

func TestLastGoalChangeWinsBetweenLeads(t *testing.T) {
	h := newGoalHarness(t, false)
	h.setGoal("Lead", nil, "Ship the retry fix", nil)
	h.setGoal("Co", nil, "Ship the retry fix and the docs", pointer("active"))
	goals := field(h.read("Worker A", 0), "goals")
	if got := text(goals, "team", "text") + "|" + text(goals, "team", "author"); got != "Ship the retry fix and the docs|Co" {
		t.Errorf("team goal = %s", goals.Compact())
	}
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if text(status, "goal") != "Ship the retry fix and the docs" || text(status, "goal_state") != "active" {
		t.Errorf("status team goal = %s", status.Compact())
	}
	var count int
	h.writeStoreCount(&count, "SELECT count(*) FROM goal WHERE room = ? AND slot IS NULL", h.room)
	if count != 1 {
		t.Errorf("%d team goal rows, want 1", count)
	}
}

func TestGoalsReachAJoinAndSurviveAReinvite(t *testing.T) {
	h := newGoalHarness(t, false)
	h.setGoal("Lead", nil, "Ship the retry fix", nil)
	h.setGoal("Lead", pointer("Worker B"), "Own the migration", nil)
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: h.workerBCode})
	h.tokens["Worker B"] = text(joined, "token")
	goals := field(joined, "goals")
	if text(goals, "team", "text") != "Ship the retry fix" || text(goals, "mine", "text") != "Own the migration" {
		t.Errorf("join goals = %s", goals.Compact())
	}
	if keys := joined.Keys(); !sameLines(keys[:5], []string{"conversation", "participant", "role", "roster", "brief"}) || keys[5] != "goals" || keys[6] != "token" {
		t.Errorf("join fields = %v", keys)
	}
	h.postAs("Worker B", wire.Post{Body: "Checkpoint", Checkpoint: true})
	h.setGoal("Lead", pointer("Worker B"), "Own the migration and the rollback", nil)
	rejoined := h.reinviteAndJoin("Worker B")
	if _, found := rejoined.Get("checkpoint"); !found {
		t.Fatalf("the reinvite join has no checkpoint: %s", rejoined.Compact())
	}
	goals = field(rejoined, "goals")
	if text(goals, "team", "text") != "Ship the retry fix" || text(goals, "mine", "text") != "Own the migration and the rollback" {
		t.Errorf("goals after the reinvite = %s", goals.Compact())
	}
	if got := text(h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]}), "members", "Worker B", "goal"); got != "Own the migration and the rollback" {
		t.Errorf("status goal of the reinvited slot = %q", got)
	}
}

func TestGoalMessagesWakeTheRightMembers(t *testing.T) {
	h := newGoalHarness(t, false)
	cursors := map[string]int64{}
	for _, name := range []string{"Lead", "Co", "Worker A"} {
		cursors[name], _ = field(h.read(name, 0), "cursor").IntOf()
	}
	wakes := func(name string) bool {
		page := h.read(name, cursors[name])
		return field(page, "wake").Truthy()
	}
	h.setGoal("Lead", pointer("Worker A"), "Fix the flaky test", nil)
	if !wakes("Worker A") || !wakes("Co") {
		t.Error("a member goal must wake its member and the other lead")
	}
	h.setGoal("Lead", nil, "Ship the retry fix", nil)
	if !wakes("Worker A") {
		t.Error("a team goal must wake the workers")
	}
}

func TestNoteRepliesToAGoalMessage(t *testing.T) {
	h := newGoalHarness(t, false)
	goal := h.setGoal("Lead", pointer("Worker A"), "Fix the flaky test", nil)
	goalMessage, _ := field(goal, "goal", "message").IntOf()
	id := h.postAs("Worker A", wire.Post{Body: "Propose: also cover the retry test", ReplyTo: &goalMessage})
	if id <= goalMessage {
		t.Errorf("reply ID %d is not after the goal message %d", id, goalMessage)
	}
}

func TestIsolatedWorkersSeeTheTeamGoalAndTheirOwnOnly(t *testing.T) {
	h := newGoalHarness(t, true)
	cursor, _ := field(h.read("Worker A", 0), "cursor").IntOf()
	h.setGoal("Lead", nil, "Ship the retry fix", nil)
	h.setGoal("Lead", pointer("Worker A"), "Fix the flaky test", nil)
	h.setGoal("Lead", pointer("Co"), "Review every change", nil)
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: h.workerBCode})
	h.tokens["Worker B"] = text(joined, "token")
	h.setGoal("Lead", pointer("Worker B"), "Own the migration", nil)

	page := h.read("Worker A", cursor)
	want := []string{": active: Ship the retry fix", "Worker A: active: Fix the flaky test"}
	if got := goalMessages(page); !sameLines(got, want) {
		t.Errorf("isolated worker goal messages = %q, want %q", got, want)
	}
	if !field(page, "wake").Truthy() {
		t.Error("the goals did not wake an isolated worker")
	}
	goals := field(h.read("Worker A", 0), "goals")
	if text(goals, "team", "text") != "Ship the retry fix" || text(goals, "mine", "text") != "Fix the flaky test" {
		t.Errorf("isolated worker goals = %s", goals.Compact())
	}
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Worker A"]})
	if text(status, "goal") != "Ship the retry fix" || text(status, "members", "Worker A", "goal") != "Fix the flaky test" {
		t.Errorf("isolated worker status = %s", status.Compact())
	}
	for _, other := range []string{"Co", "Worker B"} {
		if _, found := field(status, "members", other).Get("goal"); found {
			t.Errorf("an isolated worker sees the goal of %s: %s", other, status.Compact())
		}
	}
	leadStatus := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if text(leadStatus, "members", "Co", "goal") != "Review every change" || text(leadStatus, "members", "Worker B", "goal") != "Own the migration" {
		t.Errorf("the lead status misses a member goal: %s", leadStatus.Compact())
	}
	if members := field(h.read("Lead", 0), "goals", "members").Items; len(members) != 3 {
		t.Errorf("the lead sees %d member goals, want 3", len(members))
	}
}

func TestOperatorSetGoalWritesAsTheHuman(t *testing.T) {
	h := newGoalHarness(t, false)
	header := h.conversationHeader()
	result := h.operator(h.handler, &wire.OperatorSetGoal{ConversationHeader: header, Text: "Ship before Friday", State: pointer("active")})
	if got := text(result, "goal", "author"); got != "Human" {
		t.Errorf("operator goal author = %q: %s", got, result.Compact())
	}
	h.operator(h.handler, &wire.OperatorSetGoal{ConversationHeader: header, Member: pointer("Worker A"), Text: "Fix the flaky test"})
	show := h.operator(h.handler, &wire.OperatorShow{ConversationHeader: header, Tail: true})
	if got := text(field(show, "status"), "goal"); got != "Ship before Friday" {
		t.Errorf("operator_show team goal = %q", got)
	}
	if got := text(field(show, "status"), "members", "Worker A", "goal_state"); got != "active" {
		t.Errorf("operator_show member goal state = %q", got)
	}
	page := h.read("Worker A", 0)
	if text(field(page, "goals"), "mine", "text") != "Fix the flaky test" {
		t.Errorf("a worker misses the goal that the human set: %s", field(page, "goals").Compact())
	}
	h.operator(h.handler, &wire.OperatorSetGoal{ConversationHeader: header, Text: ""})
	h.member(&wire.Close{Workspace: h.workspace, Token: h.tokens["Lead"]})
	_, err := h.handler.Operator(h.ctx, &wire.OperatorSetGoal{ConversationHeader: header, Text: "Late"}, time.Unix(h.now, 0))
	if !isRejection(err) || err.Error() != conversationClosed {
		t.Errorf("operator_set_goal on a closed conversation: err = %v", err)
	}
}
