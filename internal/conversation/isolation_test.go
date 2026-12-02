package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/store"
	"github.com/witseko/agentcy/internal/wire"
)

func int64Ptr(value int64) *int64 { return &value }

func stringPtr(value string) *string { return &value }

// newTestHandler creates a standalone Handler backed by a fresh temp data directory.
func newTestHandler(t *testing.T) *Handler {
	t.Helper()
	return NewHandler(newTestShared(t, t.TempDir(), log.New(io.Discard, "", 0)), nil, nil)
}

// mustMember runs a Member request on handler and fails the test on error.
func mustMember(t *testing.T, handler *Handler, request wire.Request, now int64) core.Outcome {
	t.Helper()
	outcome, err := handler.Member(context.Background(), request, time.Unix(now, 0))
	if err != nil {
		t.Fatalf("%s failed: %v", request.Action(), err)
	}
	return outcome
}

// messageIDs extracts message IDs from a read or join result's "messages" list.
func messageIDs(result wire.Value) []int64 {
	list, _ := result.Get("messages")
	ids := make([]int64, 0, len(list.Items))
	for _, item := range list.Items {
		idField, _ := item.Get("id")
		id, _ := idField.IntOf()
		ids = append(ids, id)
	}
	return ids
}

// messageBodies extracts message bodies from a read or join result's "messages" list.
func messageBodies(result wire.Value) []string {
	list, _ := result.Get("messages")
	bodies := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		bodyField, _ := item.Get("body")
		bodies = append(bodies, bodyField.StringOf())
	}
	return bodies
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestIsolatedRoomStoreReopensAtCurrentVersion(t *testing.T) {
	dataDir := t.TempDir()
	shared := newTestShared(t, dataDir, log.New(io.Discard, "", 0))
	handler := NewHandler(shared, nil, nil)

	// A non-isolated room must not emit isolated fields.
	plain, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace,
		Brief:     "Plain room",
		Initiator: "Lead",
		Invitees:  []wire.Slot{{Name: "Worker A"}},
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatalf("create plain: %v", err)
	}
	if plain.Result.Has("isolated") {
		t.Fatalf("plain room create unexpectedly carried isolated field")
	}
	plainRoom := text(plain.Result, "conversation")

	// An isolated room, a supersedes post and a pool task claim keep the current user_version.
	iso, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace,
		Brief:     "Isolated room",
		Initiator: "Lead",
		Invitees:  []wire.Slot{{Name: "Worker A"}},
		Isolated:  true,
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatalf("create isolated: %v", err)
	}
	leadToken := text(iso.Result, "token")
	joined := mustMember(t, handler, &wire.Join{
		Workspace: testWorkspace,
		Code:      text(iso.Result, "invitations", "Worker A"),
	}, startUnix)
	workerToken := text(joined.Result, "token")

	taskOut, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "t1",
		Body: "Pool task v1", Kind: "task", DueMinutes: int64Ptr(30),
	}, time.Unix(startUnix+1, 0))
	if err != nil {
		t.Fatalf("post pool task: %v", err)
	}
	taskID, _ := field(taskOut.Result, "message_id").IntOf()
	if _, err := handler.Member(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "n1",
		Body: "First note", Kind: "note", To: stringPtr("Worker A"),
	}, time.Unix(startUnix+2, 0)); err != nil {
		t.Fatalf("post note: %v", err)
	}
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerToken, TaskID: int64Ptr(taskID)}, time.Unix(startUnix+3, 0)); err != nil {
		t.Fatalf("claim task: %v", err)
	}

	// A brand-new Registry opens the store at the current version.
	db, err := sql.Open("sqlite", filepath.Join(dataDir, testWorkspace+".sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != store.SchemaVersion {
		t.Fatalf("user_version = %d, want %d", version, store.SchemaVersion)
	}
	for room, want := range map[string]bool{plainRoom: false, text(iso.Result, "conversation"): true} {
		var isolated bool
		if err := db.QueryRow("SELECT isolated FROM conversation WHERE id = ?", room).Scan(&isolated); err != nil {
			t.Fatal(err)
		}
		if isolated != want {
			t.Errorf("room %s isolated = %v, want %v", room, isolated, want)
		}
	}

	reopened := store.NewRegistry(dataDir)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := reopened.Open(context.Background(), testWorkspace); err != nil {
		t.Fatalf("reopen store with an isolated room: %v", err)
	}
}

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

func TestIsolatedWakeFilterAgreesWithReadQuery(t *testing.T) {
	f := newFixture(t)
	created := f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return create(ctx, tx, &wire.Create{
			Workspace: testWorkspace, Brief: "Isolated wake matrix", Initiator: "Lead",
			Invitees: []wire.Slot{
				{Name: "CoLead", Invitation: &wire.Invitation{Name: "CoLead", Role: "co-lead"}},
				{Name: "Worker A"},
				{Name: "Worker B"},
			},
			Isolated: true,
		}, startUnix)
	})
	room := text(created, "conversation")
	f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		_, err := addHuman(ctx, tx, room)
		return wire.Value{}, err
	})
	tokens := map[string]string{"Lead": text(created, "token")}
	for _, name := range []string{"CoLead", "Worker A", "Worker B"} {
		joined, _ := f.joinWith(text(created, "invitations", name), startUnix)
		tokens[name] = text(joined, "token")
	}
	ids := f.participantIDs(room)

	authors := []string{"Lead", "CoLead", "Human", "Worker A", "Worker B"}
	recipients := []string{"", "Lead", "Worker A", "Worker B"}
	kinds := append([]string{"", eventKind}, wire.PostKinds...)
	readers := []string{"Lead", "Worker A"}

	filterFor := func(token string, after int64) readerFilter {
		var filter readerFilter
		f.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			member, err := authenticate(ctx, tx, token)
			if err != nil {
				return wire.Value{}, err
			}
			filter, err = readerFilterFor(ctx, tx, member, after)
			return wire.Value{}, err
		})
		return filter
	}

	for _, kind := range kinds {
		for _, author := range authors {
			for _, recipient := range recipients {
				shape := wakeCase{kind: kind, author: author, recipient: recipient}
				message := f.insertRaw(room, ids, shape, startUnix)
				for _, reader := range readers {
					filter := filterFor(tokens[reader], message.ID-1)
					if got, want := filter.Wakes(message), f.pageWakes(tokens[reader], message.ID-1); got != want {
						t.Errorf("isolated %s reading %+v after prev: filter %v, read %v", reader, shape, got, want)
					}
					past := filterFor(tokens[reader], message.ID)
					if past.Wakes(message) {
						t.Errorf("isolated %s reading %+v past it: filter woke", reader, shape)
					}
				}
			}
		}
	}

	// Verify from cursor zero on a clean isolated room for every shape.
	for _, kind := range []string{"", eventKind, kindTask, "note", "finding", kindBlocker} {
		for _, author := range authors {
			for _, recipient := range recipients {
				fresh := newFixture(t)
				freshCreated := fresh.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
					return create(ctx, tx, &wire.Create{
						Workspace: testWorkspace, Brief: "Zero cursor isolated", Initiator: "Lead",
						Invitees: []wire.Slot{
							{Name: "CoLead", Invitation: &wire.Invitation{Name: "CoLead", Role: "co-lead"}},
							{Name: "Worker A"},
							{Name: "Worker B"},
						},
						Isolated: true,
					}, startUnix)
				})
				freshRoom := text(freshCreated, "conversation")
				fresh.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
					_, err := addHuman(ctx, tx, freshRoom)
					return wire.Value{}, err
				})
				fresh.joinWith(text(freshCreated, "invitations", "CoLead"), startUnix)
				joined, _ := fresh.joinWith(text(freshCreated, "invitations", "Worker A"), startUnix)
				fresh.joinWith(text(freshCreated, "invitations", "Worker B"), startUnix)
				workerToken := text(joined, "token")
				shape := wakeCase{kind: kind, author: author, recipient: recipient}
				message := fresh.insertRaw(freshRoom, fresh.participantIDs(freshRoom), shape, startUnix)
				var filter readerFilter
				fresh.mustWrite(func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
					member, err := authenticate(ctx, tx, workerToken)
					if err != nil {
						return wire.Value{}, err
					}
					filter, err = readerFilterFor(ctx, tx, member, 0)
					return wire.Value{}, err
				})
				if got, want := filter.Wakes(message), fresh.pageWakes(workerToken, 0); got != want {
					t.Errorf("isolated Worker A reading %+v from cursor 0: filter %v, read %v", shape, got, want)
				}
			}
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
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerAToken}, time.Unix(startUnix+3, 0)); !isRejection(err) {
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
	claim1, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerAToken}, time.Unix(startUnix+7, 0))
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
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerBToken, TaskID: int64Ptr(t1ID)}, time.Unix(startUnix+8, 0)); !isRejection(err) {
		t.Fatalf("double claim t1 err = %v, want rejection", err)
	}
	// Worker B claims explicit t2ID.
	claim2, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerBToken, TaskID: int64Ptr(t2ID)}, time.Unix(startUnix+9, 0))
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
	_, err = handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerBToken, TaskID: int64Ptr(t1ID)}, time.Unix(startUnix+15, 0))
	var rej *core.Rejection
	if !errors.As(err, &rej) || rej.Message != "Task is already closed" {
		t.Fatalf("claim closed task err = %v, want Task is already closed", err)
	}

	// Security negative checks on ClaimTask.
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: "invalid-token"}, time.Unix(startUnix+16, 0)); !isRejection(err) {
		t.Fatalf("invalid token claim err = %v, want rejection", err)
	}
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerAToken, TaskID: int64Ptr(-5)}, time.Unix(startUnix+16, 0)); !isRejection(err) {
		t.Fatalf("negative taskID claim err = %v, want rejection", err)
	}
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerAToken, TaskID: int64Ptr(999999)}, time.Unix(startUnix+16, 0)); !isRejection(err) {
		t.Fatalf("unknown taskID claim err = %v, want rejection", err)
	}

	// Retiring Worker B and closing conversation prevent claiming.
	mustMember(t, handler, &wire.Retire{Workspace: testWorkspace, Token: leadToken, Name: "Worker B"}, startUnix+17)
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerBToken}, time.Unix(startUnix+18, 0)); !isRejection(err) {
		t.Fatalf("retired worker claim err = %v, want rejection", err)
	}
	mustMember(t, handler, &wire.Close{Workspace: testWorkspace, Token: leadToken}, startUnix+19)
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: workerAToken}, time.Unix(startUnix+20, 0)); !isRejection(err) {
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
			out, claimErr := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: token}, time.Unix(startUnix+100+int64(idx), 0))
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
			_, claimErr := handler.Member(context.Background(), &wire.ClaimTask{Workspace: testWorkspace, Token: token, TaskID: int64Ptr(singleID)}, time.Unix(startUnix+300+int64(idx), 0))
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

func TestIsolatedDaemonWaitingReadSkipsPeerNoiseAndWakesOnPoolTask(t *testing.T) {
	dataDir, err := os.MkdirTemp("/tmp", "agentcy-iso-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	handler := NewHandler(newTestShared(t, dataDir, log.New(io.Discard, "", 0)), nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- core.Run(ctx, handler, core.Options{DataDir: dataDir, SettleWindow: 20 * time.Millisecond, Log: io.Discard})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon: %v", err)
		}
	})
	socket := filepath.Join(dataDir, "core.sock")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.Dial("unix", socket); err == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := &wire.Client{Connect: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}

	iso, err := handler.Member(context.Background(), &wire.Create{
		Workspace: testWorkspace, Brief: "Daemon isolated wake", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker A"}, {Name: "Worker B"}},
		Isolated: true,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	leadToken := text(iso.Result, "token")
	joinA, err := client.Exchange(context.Background(), &wire.Join{Workspace: testWorkspace, Code: text(iso.Result, "invitations", "Worker A")})
	if err != nil {
		t.Fatal(err)
	}
	joinB, err := client.Exchange(context.Background(), &wire.Join{Workspace: testWorkspace, Code: text(iso.Result, "invitations", "Worker B")})
	if err != nil {
		t.Fatal(err)
	}
	tokenA, tokenB := text(joinA, "token"), text(joinB, "token")

	// Start Worker A waiting on a long read.
	waitResult := make(chan wire.Value, 1)
	waitErr := make(chan error, 1)
	go func() {
		page, readErr := client.Exchange(context.Background(), &wire.Read{
			Workspace: testWorkspace, Token: tokenA, After: 0, WaitSeconds: 15,
		})
		if readErr != nil {
			waitErr <- readErr
			return
		}
		waitResult <- page
	}()

	// Give Worker A time to park on the hub, then Worker B posts noise to Lead.
	time.Sleep(80 * time.Millisecond)
	if _, err := client.Exchange(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: tokenB, SubmissionID: "b-noise",
		Body: "Worker B private finding", Kind: "finding", To: stringPtr("Lead"),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case page := <-waitResult:
		t.Fatalf("Worker A woke prematurely on Worker B noise: %v", messageBodies(page))
	case readErr := <-waitErr:
		t.Fatalf("Worker A wait failed: %v", readErr)
	case <-time.After(150 * time.Millisecond):
	}

	// Lead posts an unassigned pool task -> Worker A MUST wake immediately and receive it.
	if _, err := client.Exchange(context.Background(), &wire.Post{
		Workspace: testWorkspace, Token: leadToken, SubmissionID: "lead-pool",
		Body: "Claimable pool job", Kind: "task", DueMinutes: int64Ptr(15),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case readErr := <-waitErr:
		t.Fatalf("Worker A wait failed: %v", readErr)
	case page := <-waitResult:
		bodies := messageBodies(page)
		if len(bodies) != 1 || bodies[0] != "Claimable pool job" {
			t.Fatalf("Worker A received %v, want [Claimable pool job]", bodies)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Worker A did not wake for unassigned pool task")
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
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{Workspace: workspace, Token: workerAToken, TaskID: int64Ptr(taskID)}, time.Unix(startUnix+4, 0)); !isRejection(err) {
		t.Fatalf("claim on closed/deprecated room err = %v, want rejection", err)
	}
}
