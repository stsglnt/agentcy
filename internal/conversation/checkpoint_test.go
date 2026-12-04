package conversation

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// postAs posts a message through the harness and returns its message ID.
func (h *cacheHarness) postAs(name string, post wire.Post) int64 {
	h.t.Helper()
	h.posts++
	post.Workspace, post.Token = h.workspace, h.tokens[name]
	if post.SubmissionID == "" {
		post.SubmissionID = "checkpoint-test-" + string(rune('a'+h.posts))
	}
	if post.Kind == "" {
		post.Kind = "note"
	}
	id, _ := field(h.member(&post), "message_id").IntOf()
	return id
}

// checkpointOf reads members.<name>.checkpoint of a status, and false when it is absent.
func checkpointOf(status wire.Value, name string) (int64, bool) {
	value, found := field(status, "members", name).Get("checkpoint")
	if !found {
		return 0, false
	}
	return value.IntOf()
}

// listIDs lists the IDs of a list of messages.
func listIDs(messages wire.Value) []int64 {
	var ids []int64
	for _, message := range messages.Items {
		id, _ := field(message, "id").IntOf()
		ids = append(ids, id)
	}
	return ids
}

// reinviteAndJoin reinvites name as the lead, joins with the new code, stores the new
// token, and returns the join result.
func (h *cacheHarness) reinviteAndJoin(name string) wire.Value {
	h.t.Helper()
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: name, Reinvite: true})
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	h.tokens[name] = text(joined, "token")
	return joined
}

// checkpoint=true is accepted only on a note without 'to'.
func TestCheckpointNeedsANoteWithoutRecipient(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	lead := "Lead"
	refused := []wire.Post{
		{Kind: "finding", Body: "A finding"},
		{Kind: "note", Body: "A direct note", To: &lead},
	}
	for index, post := range refused {
		post.Workspace, post.Token, post.Checkpoint = h.workspace, h.tokens["Worker"], true
		post.SubmissionID = "refused-" + string(rune('a'+index))
		_, err := h.handler.Member(h.ctx, &post, time.Unix(h.now, 0))
		if !isRejection(err) || err.Error() != checkpointKindError {
			t.Errorf("post %d: err = %v, want %q", index, err, checkpointKindError)
		}
	}
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if _, found := checkpointOf(status, "Worker"); found {
		t.Fatalf("a refused post set a checkpoint: %s", status.Compact())
	}
}

// The latest checkpoint wins, a new one may supersede the old one, a plain note leaves
// it, and every status, the operator's included, shows it only for its own slot.
func TestLatestCheckpointWinsAndShowsInStatus(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	first := h.postAs("Worker", wire.Post{Body: "Checkpoint one", Checkpoint: true})
	second := h.postAs("Worker", wire.Post{Body: "Checkpoint two", Checkpoint: true, Supersedes: &first})
	h.postAs("Worker", wire.Post{Body: "A plain note"})
	for _, viewer := range []string{"Lead", "Worker"} {
		status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens[viewer]})
		if got, found := checkpointOf(status, "Worker"); !found || got != second {
			t.Errorf("%s sees checkpoint %d (found %v), want %d", viewer, got, found, second)
		}
		if _, found := checkpointOf(status, "Lead"); found {
			t.Errorf("%s sees a checkpoint for Lead", viewer)
		}
	}
	show := h.operator(h.handler, &wire.OperatorShow{ConversationHeader: h.conversationHeader(), Tail: true})
	if got, found := checkpointOf(field(show, "status"), "Worker"); !found || got != second {
		t.Errorf("operator_show checkpoint %d (found %v), want %d", got, found, second)
	}
}

// A reinvited slot keeps its checkpoint and joins from it: the result carries the
// checkpoint and the earlier open task, and the first page starts after the checkpoint
// with the slot's own later messages. A read from cursor zero still returns everything.
func TestRejoinStartsAfterTheCheckpoint(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	worker := "Worker"
	task := h.postAs("Lead", wire.Post{Kind: "task", Body: "Build it", To: &worker, DueMinutes: int64Ptr(30)})
	early := h.postAs("Worker", wire.Post{Body: "Early note"})
	checkpoint := h.postAs("Worker", wire.Post{Body: "State: half done", Checkpoint: true})
	ownLater := h.postAs("Worker", wire.Post{Body: "Own later note"})
	leadLater := h.postAs("Lead", wire.Post{Body: "Lead later note"})

	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if got, _ := checkpointOf(status, "Worker"); got != checkpoint {
		t.Fatalf("checkpoint after reinvite = %d, want %d", got, checkpoint)
	}
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	if got, _ := field(joined, "checkpoint", "id").IntOf(); got != checkpoint || text(joined, "checkpoint", "body") != "State: half done" {
		t.Errorf("checkpoint = %s", field(joined, "checkpoint").Compact())
	}
	if got := listIDs(field(joined, "open_tasks")); !slices.Equal(got, []int64{task}) {
		t.Errorf("open_tasks = %v, want [%d]", got, task)
	}
	// The page also ends with the reinvite event.
	got := messageIDs(joined)
	if len(got) != 3 || got[0] != ownLater || got[1] != leadLater || text(field(joined, "messages").Items[2], "kind") != eventKind {
		t.Errorf("messages = %s, want %d, %d and the reinvite event", field(joined, "messages").Compact(), ownLater, leadLater)
	}
	if cursor, _ := field(joined, "cursor").IntOf(); len(got) > 0 && cursor != got[len(got)-1] {
		t.Errorf("cursor = %d, want %d", cursor, got[len(got)-1])
	}
	for _, key := range []string{"brief", "role", "roster"} {
		if !joined.Has(key) {
			t.Errorf("join result lacks %s", key)
		}
	}
	full := h.member(&wire.Read{Workspace: h.workspace, Token: text(joined, "token")})
	if ids := messageIDs(full); !slices.Contains(ids, early) || !slices.Contains(ids, task) {
		t.Errorf("read from cursor zero = %v, want the whole history", ids)
	}
}

// A join with no message after the checkpoint gets the checkpoint as its cursor, so its
// next read does not start from cursor zero. A reinvite always adds an event, so the test
// sets the checkpoint of a slot that has not joined yet.
func TestJoinWithoutLaterMessagesKeepsTheCheckpointCursor(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}})
	h.postAs("Lead", wire.Post{Body: "Latest"})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker"})
	opened, err := h.shared.Stores.Open(h.ctx, h.workspace)
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint int64
	err = opened.Write(h.ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(h.ctx, "SELECT max(id) FROM message").Scan(&checkpoint); err != nil {
			return err
		}
		_, err := tx.ExecContext(h.ctx, "UPDATE participant SET checkpoint = ? WHERE label = 'Worker'", checkpoint)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	if cursor, _ := field(joined, "cursor").IntOf(); cursor != checkpoint || len(field(joined, "messages").Items) != 0 {
		t.Errorf("join = %s, want no messages and cursor %d", joined.Compact(), checkpoint)
	}
	if !joined.Has("checkpoint") || joined.Has("open_tasks") {
		t.Errorf("join = %s, want checkpoint and no open_tasks", joined.Compact())
	}
}

// A slot without a checkpoint rejoins from cursor zero, as before.
func TestRejoinWithoutCheckpointReadsFromTheStart(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	first := h.postAs("Worker", wire.Post{Body: "Plain note"})
	joined := h.reinviteAndJoin("Worker")
	if joined.Has("checkpoint") || joined.Has("open_tasks") {
		t.Errorf("join without checkpoint = %s", joined.Compact())
	}
	if ids := messageIDs(joined); !slices.Contains(ids, first) {
		t.Errorf("messages = %v, want them to include %d", ids, first)
	}
}

// In an isolated room a rejoined worker's first page shows its own later messages and
// the lead's, but not another worker's note.
func TestRejoinInAnIsolatedRoomKeepsVisibility(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "A"}, {Name: "B"}}, Isolated: true}, "A", "B")
	checkpoint := h.postAs("A", wire.Post{Body: "A state", Checkpoint: true})
	ownLater := h.postAs("A", wire.Post{Body: "A later"})
	h.postAs("B", wire.Post{Body: "B note"})
	joined := h.reinviteAndJoin("A")
	if got, _ := field(joined, "checkpoint", "id").IntOf(); got != checkpoint {
		t.Errorf("checkpoint = %d, want %d", got, checkpoint)
	}
	if got := messageIDs(joined); !slices.Contains(got, ownLater) || slices.ContainsFunc(field(joined, "messages").Items, func(message wire.Value) bool {
		return text(message, "label") == "B"
	}) {
		t.Errorf("messages = %s", field(joined, "messages").Compact())
	}
}

// A note that supersedes the current checkpoint becomes the checkpoint without the flag,
// a note that supersedes another note leaves it, and a question or finding cannot
// replace it. A rejoin then starts from the replacement.
func TestSupersedingNoteReplacesTheCheckpoint(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	first := h.postAs("Worker", wire.Post{Body: "Old state", Checkpoint: true})
	other := h.postAs("Worker", wire.Post{Body: "Side note"})
	h.postAs("Worker", wire.Post{Body: "Side note, revised", Supersedes: &other})
	question := wire.Post{Workspace: h.workspace, Token: h.tokens["Worker"], SubmissionID: "replace-question", Body: "A question", Kind: "question", Supersedes: &first}
	if _, err := h.handler.Member(h.ctx, &question, time.Unix(h.now, 0)); !isRejection(err) || err.Error() != checkpointReplacementError {
		t.Errorf("question replacing the checkpoint: err = %v, want %q", err, checkpointReplacementError)
	}
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if got, _ := checkpointOf(status, "Worker"); got != first {
		t.Fatalf("checkpoint = %d, want %d before the replacement", got, first)
	}
	replacement := h.postAs("Worker", wire.Post{Body: "New state", Supersedes: &first})
	status = h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Lead"]})
	if got, _ := checkpointOf(status, "Worker"); got != replacement {
		t.Fatalf("checkpoint = %d, want the replacement %d", got, replacement)
	}
	joined := h.reinviteAndJoin("Worker")
	if got, _ := field(joined, "checkpoint", "id").IntOf(); got != replacement || text(joined, "checkpoint", "body") != "New state" {
		t.Errorf("checkpoint = %s, want the replacement", field(joined, "checkpoint").Compact())
	}
}

// When more than one page of messages follows the checkpoint, the join says more, and
// open_tasks holds every open task of the slot that is not on the first page.
func TestRejoinWithManyLaterMessagesListsEveryOffPageTask(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	worker := "Worker"
	early := h.postAs("Lead", wire.Post{Kind: "task", Body: "Early task", To: &worker, DueMinutes: int64Ptr(30)})
	h.postAs("Worker", wire.Post{Body: "State", Checkpoint: true})
	for index := range pageSize + 4 {
		h.postAs("Lead", wire.Post{Body: "Lead update " + string(rune('A'+index))})
	}
	late := h.postAs("Lead", wire.Post{Kind: "task", Body: "Late task", To: &worker, DueMinutes: int64Ptr(30)})
	joined := h.reinviteAndJoin("Worker")
	if !field(joined, "more").Truthy() || len(field(joined, "messages").Items) != pageSize {
		t.Fatalf("join = %s, want a full page and more", joined.Compact())
	}
	if got := listIDs(field(joined, "open_tasks")); !slices.Equal(got, []int64{early, late}) {
		t.Errorf("open_tasks = %v, want [%d %d]", got, early, late)
	}
}

// A second join with the same code after a checkpoint rejoin is refused as before.
func TestCheckpointRejoinCodeIsSingleUse(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	h.postAs("Worker", wire.Post{Body: "State", Checkpoint: true})
	invited := h.member(&wire.Invite{Workspace: h.workspace, Token: h.tokens["Lead"], Name: "Worker", Reinvite: true})
	h.member(&wire.Join{Workspace: h.workspace, Code: text(invited, "code")})
	_, err := h.handler.Member(h.ctx, &wire.Join{Workspace: h.workspace, Code: text(invited, "code")}, time.Unix(h.now, 0))
	if !isRejection(err) || err.Error() != "Invitation slot already taken: Worker" {
		t.Errorf("second join err = %v, want the slot-taken refusal", err)
	}
}

// TestCheckpointCatchUpIncludesOwnMessagesOnLaterPages verifies the live filter starts
// at the join boundary, after messages sent by the previous session.
func TestCheckpointCatchUpIncludesOwnMessagesOnLaterPages(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	h.postAs("Worker", wire.Post{Body: "State", Checkpoint: true})
	for index := range pageSize {
		h.postAs("Lead", wire.Post{Body: "Lead update " + string(rune('A'+index))})
	}
	old := h.postAs("Worker", wire.Post{Body: "Previous session note"})
	joined := h.reinviteAndJoin("Worker")
	new := h.postAs("Worker", wire.Post{Body: "Current session note"})
	cursor, _ := field(joined, "cursor").IntOf()
	result := h.member(&wire.Read{Workspace: h.workspace, Token: h.tokens["Worker"], After: cursor})
	ids := messageIDs(result)
	if !slices.Contains(ids, old) || slices.Contains(ids, new) {
		t.Fatalf("catch-up returned %v, want %d and skip %d", ids, old, new)
	}
}

// TestCheckpointSubmissionCannotChangeIntent verifies that a retry cannot promote a note.
func TestCheckpointSubmissionCannotChangeIntent(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	post := &wire.Post{Workspace: h.workspace, Token: h.tokens["Worker"], SubmissionID: "original-note", Kind: "note", Body: "A normal note"}
	h.member(post)
	post.Checkpoint = true
	_, err := h.handler.Member(h.ctx, post, time.Unix(h.now, 0))
	if err == nil || err.Error() != submissionIDReused {
		t.Fatalf("changed retry: %v", err)
	}
	status := h.member(&wire.Status{Workspace: h.workspace, Token: h.tokens["Worker"]})
	if _, found := checkpointOf(status, "Worker"); found {
		t.Fatal("the retry installed a checkpoint")
	}
}

// TestCheckpointJoinBoundsTheOffPageTaskPreview checks that a large backlog does not
// expand the join reply to include the full task history.
func TestCheckpointJoinBoundsTheOffPageTaskPreview(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	worker := "Worker"
	var task int64
	for index := range pageSize + 1 {
		task = h.postAs("Lead", wire.Post{Kind: "task", Body: "Task " + string(rune('A'+index)), To: &worker, DueMinutes: int64Ptr(30)})
	}
	h.postAs("Worker", wire.Post{Body: "State", Checkpoint: true})
	joined := h.reinviteAndJoin(worker)
	if len(field(joined, "open_tasks").Items) != pageSize || !field(joined, "more_open_tasks").Truthy() {
		t.Fatalf("missing bounded task preview: %s", joined.Compact())
	}
	request := &wire.Read{Workspace: h.workspace, Token: h.tokens[worker], TaskID: &task}
	result := h.member(request)
	if id, _ := field(result, "task", "id").IntOf(); id != task {
		t.Fatalf("missing task %d: %s", task, result.Compact())
	}
	request.Token = h.tokens["Lead"]
	if _, err := h.handler.Member(h.ctx, request, time.Unix(h.now, 0)); err == nil {
		t.Fatal("a caller other than the current owner received the task")
	}
}
