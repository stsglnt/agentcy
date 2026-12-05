package conversation

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// conceptWrite returns a valid write_concept request at path that cites message.
func conceptWrite(token, path string, message int64) *wire.WriteConcept {
	return &wire.WriteConcept{
		Workspace: exportTestWorkspace, Token: token, Path: path, Type: "Decision", Title: "Retry only idempotent jobs",
		Body: "Non-idempotent jobs fail fast.[^m1]", Tags: []string{}, Status: "draft",
		Sources: []wire.ConceptSource{{ID: "m1", Message: int64Ptr(message)}},
	}
}

// write runs write_concept at now and returns its result or the error.
func (room exportRoom) write(request *wire.WriteConcept, now int64) (wire.Value, error) {
	outcome, err := room.handler.Member(context.Background(), request, time.Unix(now, 0))
	return outcome.Result, err
}

// list runs list_concepts with token.
func (room exportRoom) list(token string) (wire.Value, error) {
	outcome, err := room.handler.Member(context.Background(), &wire.ListConcepts{Workspace: exportTestWorkspace, Token: token}, time.Unix(startUnix+90, 0))
	return outcome.Result, err
}

// operatorConcepts runs operator_concepts.
func (room exportRoom) operatorConcepts(t *testing.T) wire.Value {
	t.Helper()
	outcome, err := room.handler.Operator(context.Background(), &wire.OperatorConcepts{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: t.TempDir()}, Conversation: room.room},
	}, time.Unix(startUnix+90, 0))
	if err != nil {
		t.Fatalf("operator_concepts: %v", err)
	}
	return outcome.Result
}

// verify runs operator_verify_concept at now.
func (room exportRoom) verify(t *testing.T, path string, revision, now int64) (wire.Value, error) {
	t.Helper()
	outcome, err := room.handler.Operator(context.Background(), &wire.OperatorVerifyConcept{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: t.TempDir()}, Conversation: room.room},
		Path:               path,
		Revision:           revision,
	}, time.Unix(now, 0))
	return outcome.Result, err
}

// events returns the bodies of the room's lifecycle events that mention concepts.
func (room exportRoom) conceptEvents(t *testing.T) []string {
	t.Helper()
	read := mustMember(t, room.handler, &wire.Read{Workspace: exportTestWorkspace, Token: room.lead}, startUnix+500).Result
	var events []string
	for _, body := range messageBodies(read) {
		if strings.HasPrefix(body, "Concept ") {
			events = append(events, body)
		}
	}
	return events
}

// firstMessage returns the ID of the room's first task message, a published message.
func (room exportRoom) firstMessage(t *testing.T) int64 {
	t.Helper()
	read := mustMember(t, room.handler, &wire.Read{Workspace: exportTestWorkspace, Token: room.lead}, startUnix+6).Result
	return messageIDs(read)[0]
}

func TestWriteConceptCreatesAndListsADraft(t *testing.T) {
	room := newExportRoom(t, false)
	result, err := room.write(conceptWrite(room.lead, "decisions/retry", room.firstMessage(t)), startUnix+20)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := result.Compact(); got != `{"path":"decisions/retry","status":"draft","generated":1800000020,"updated":1800000020,"changed":true}` {
		t.Errorf("write result = %s", got)
	}
	listed, err := room.list(room.workerA)
	if err != nil {
		t.Fatalf("list as worker: %v", err)
	}
	if got := listed.Compact(); got != `{"concepts":[{"path":"decisions/retry","type":"Decision","title":"Retry only idempotent jobs","status":"draft","trust":"unverified","stale":false,"stale_sources":[],"updated":1800000020}]}` {
		t.Errorf("list = %s", got)
	}
	if events := room.conceptEvents(t); len(events) != 1 || events[0] != "Concept decisions/retry drafted by Lead" {
		t.Errorf("events = %q", events)
	}
}

func TestWriteConceptRefusesWorkersRetiredMembersAndClosedConversations(t *testing.T) {
	room := newExportRoom(t, false)
	message := room.firstMessage(t)
	if _, err := room.write(conceptWrite(room.workerA, "decisions/retry", message), startUnix+20); err == nil || err.Error() != conceptWriterOnly {
		t.Errorf("worker write: %v", err)
	}
	mustMember(t, room.handler, &wire.SetRole{Workspace: exportTestWorkspace, Token: room.lead, Name: "Worker B", Role: "co-lead"}, startUnix+21)
	if _, err := room.write(conceptWrite(room.workerB, "decisions/by-co-lead", message), startUnix+22); err != nil {
		t.Errorf("co-lead write: %v", err)
	}
	mustMember(t, room.handler, &wire.Retire{Workspace: exportTestWorkspace, Token: room.lead, Name: "Worker B"}, startUnix+23)
	if _, err := room.write(conceptWrite(room.workerB, "decisions/retired", message), startUnix+24); err == nil || err.Error() != retiredError {
		t.Errorf("retired write: %v", err)
	}
	room.close(t)
	if _, err := room.write(conceptWrite(room.lead, "decisions/closed", message), startUnix+60); err == nil || err.Error() != conversationClosed {
		t.Errorf("closed write: %v", err)
	}
}

func TestWriteConceptRetryWithTheSameContentRecordsNothing(t *testing.T) {
	room := newExportRoom(t, false)
	request := conceptWrite(room.lead, "decisions/retry", room.firstMessage(t))
	if _, err := room.write(request, startUnix+20); err != nil {
		t.Fatal(err)
	}
	again, err := room.write(conceptWrite(room.lead, "decisions/retry", room.firstMessage(t)), startUnix+30)
	if err != nil {
		t.Fatal(err)
	}
	if field(again, "changed").Boolean || field(again, "updated").Literal != "1800000020" {
		t.Errorf("retry result = %s", again.Compact())
	}
	if events := room.conceptEvents(t); len(events) != 1 {
		t.Errorf("a retry recorded an event: %q", events)
	}
}

func TestWriteConceptKeepsGeneratedForMetadataChangesOnly(t *testing.T) {
	room := newExportRoom(t, false)
	message := room.firstMessage(t)
	if _, err := room.write(conceptWrite(room.lead, "decisions/retry", message), startUnix+20); err != nil {
		t.Fatal(err)
	}
	tagged := conceptWrite(room.lead, "decisions/retry", message)
	tagged.Tags = []string{"worker"}
	result, err := room.write(tagged, startUnix+30)
	if err != nil {
		t.Fatal(err)
	}
	if field(result, "generated").Literal != "1800000020" || field(result, "updated").Literal != "1800000030" {
		t.Errorf("tags-only edit: %s", result.Compact())
	}
	edited := conceptWrite(room.lead, "decisions/retry", message)
	edited.Body = "A new body.[^m1]"
	result, err = room.write(edited, startUnix+40)
	if err != nil {
		t.Fatal(err)
	}
	if field(result, "generated").Literal != "1800000040" {
		t.Errorf("body edit kept generated: %s", result.Compact())
	}
	if events := room.conceptEvents(t); len(events) != 3 || events[2] != "Concept decisions/retry updated by Lead" {
		t.Errorf("events = %q", events)
	}
}

func TestWriteConceptChecksReferencesAndTheCap(t *testing.T) {
	room := newExportRoom(t, false)
	message := room.firstMessage(t)
	missing := conceptWrite(room.lead, "decisions/retry", 9999)
	if _, err := room.write(missing, startUnix+20); err == nil || !strings.Contains(err.Error(), "sources.0.message") {
		t.Errorf("unknown message: %v", err)
	}
	other := newExportRoom(t, false)
	foreign := conceptWrite(room.lead, "decisions/retry", other.firstMessage(t)+100)
	if _, err := room.write(foreign, startUnix+20); err == nil || !strings.Contains(err.Error(), "not a published message") {
		t.Errorf("foreign message: %v", err)
	}
	superseded := conceptWrite(room.lead, "decisions/old", message)
	superseded.Status, superseded.SupersededBy = "deprecated", stringPtr("decisions/new")
	if _, err := room.write(superseded, startUnix+21); err == nil || !strings.Contains(err.Error(), "superseded_by: no concept") {
		t.Errorf("unknown superseded_by: %v", err)
	}
	superseded.SupersededBy = stringPtr("decisions/old")
	if _, err := room.write(superseded, startUnix+21); err == nil || !strings.Contains(err.Error(), "cannot supersede itself") {
		t.Errorf("self superseded_by: %v", err)
	}
	for index := range maxConceptsPerConversation {
		if _, err := room.write(conceptWrite(room.lead, "bulk/c-"+strconv.Itoa(index), message), startUnix+22); err != nil {
			t.Fatalf("concept %d: %v", index, err)
		}
	}
	if _, err := room.write(conceptWrite(room.lead, "bulk/one-more", message), startUnix+23); err == nil || !strings.Contains(err.Error(), "at most 500 concepts") {
		t.Errorf("cap: %v", err)
	}
	if _, err := room.write(conceptWrite(room.lead, "bulk/c-0", message), startUnix+24); err != nil {
		t.Errorf("rewriting an existing concept at the cap: %v", err)
	}
}

func TestListConceptsInAnIsolatedConversationIsForLeadersOnly(t *testing.T) {
	room := newExportRoom(t, true)
	if _, err := room.list(room.workerA); err == nil || err.Error() != conceptListOnly {
		t.Errorf("isolated worker list: %v", err)
	}
	if _, err := room.list(room.lead); err != nil {
		t.Errorf("isolated lead list: %v", err)
	}
}

func TestVerifyConceptMakesADraftStableAndTrusted(t *testing.T) {
	room := newExportRoom(t, false)
	message := room.firstMessage(t)
	if _, err := room.write(conceptWrite(room.lead, "decisions/retry", message), startUnix+20); err != nil {
		t.Fatal(err)
	}
	if _, err := room.verify(t, "decisions/missing", 1, startUnix+30); err == nil || err.Error() != unknownConcept {
		t.Errorf("unknown path: %v", err)
	}
	verified, err := room.verify(t, "decisions/retry", 1, startUnix+30)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if text(verified, "status") != "stable" || text(verified, "trust") != "human-reviewed" ||
		field(verified, "verifications").Compact() != `[{"by":"Human","at":1800000030,"revision":1}]` {
		t.Errorf("verified concept = %s", verified.Compact())
	}
	if got := strings.Join(verified.Keys(), ","); got != "path,type,title,description,body,tags,status,superseded_by,author,author_model,generated,updated,revision,trust,stale,stale_sources,sources,verifications" {
		t.Errorf("concept keys = %s", got)
	}
	again, err := room.verify(t, "decisions/retry", 1, startUnix+30)
	if err != nil || again.Compact() != verified.Compact() {
		t.Errorf("same-second verify changed the concept: %v %s", err, again.Compact())
	}
	if events := room.conceptEvents(t); len(events) != 2 || events[1] != "Concept decisions/retry verified by Human" {
		t.Errorf("events = %q", events)
	}
	edited := conceptWrite(room.lead, "decisions/retry", message)
	edited.Status = "stable"
	edited.Title = "A new title"
	if _, err := room.write(edited, startUnix+30); err != nil {
		t.Fatal(err)
	}
	listed, err := room.list(room.lead)
	if err != nil {
		t.Fatal(err)
	}
	if trust := field(field(listed, "concepts").Items[0], "trust").Text; trust != "unverified" {
		t.Errorf("trust after a content edit = %s", trust)
	}
	if _, err := room.verify(t, edited.Path, 1, startUnix+30); err == nil || !strings.Contains(err.Error(), "Concept changed") {
		t.Fatalf("stale revision: %v", err)
	}
	current, err := room.verify(t, edited.Path, 2, startUnix+30)
	if err != nil || text(current, "trust") != "human-reviewed" {
		t.Fatalf("same-second review of the new revision: %s, %v", current.Compact(), err)
	}
}

func TestVerifyKeepsADeprecatedConceptDeprecatedInAClosedConversation(t *testing.T) {
	room := newExportRoom(t, false)
	message := room.firstMessage(t)
	if _, err := room.write(conceptWrite(room.lead, "decisions/new", message), startUnix+20); err != nil {
		t.Fatal(err)
	}
	old := conceptWrite(room.lead, "decisions/old", message)
	old.Status, old.SupersededBy = "deprecated", stringPtr("decisions/new")
	if _, err := room.write(old, startUnix+21); err != nil {
		t.Fatal(err)
	}
	room.close(t)
	verified, err := room.verify(t, "decisions/old", 1, startUnix+60)
	if err != nil {
		t.Fatalf("verify in a closed conversation: %v", err)
	}
	if text(verified, "status") != "deprecated" || text(verified, "superseded_by") != "decisions/new" {
		t.Errorf("deprecated concept after verify = %s", verified.Compact())
	}
	listed := room.operatorConcepts(t)
	if got := strings.Join(listed.Keys(), ","); got != "conversation,concepts" || len(field(listed, "concepts").Items) != 2 {
		t.Errorf("operator_concepts = %s", listed.Compact())
	}
	if text(field(listed, "concepts").Items[0], "path") != "decisions/new" {
		t.Errorf("operator_concepts is not sorted by path: %s", listed.Compact())
	}
}

func TestExportIncludesConceptsExceptForAnIsolatedWorker(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		room := newExportRoom(t, isolated)
		request := conceptWrite(room.lead, "decisions/retry", room.firstMessage(t))
		request.Body = "CURATED-BODY[^m1]"
		if _, err := room.write(request, startUnix+20); err != nil {
			t.Fatal(err)
		}
		if _, err := room.verify(t, "decisions/retry", 1, startUnix+30); err != nil {
			t.Fatal(err)
		}
		lead, err := room.export(&room.lead, room.room, false)
		if err != nil {
			t.Fatal(err)
		}
		concept := lead["decisions/retry.md"]
		for _, want := range []string{"CURATED-BODY[^m1]", `x-agentcy-trust: "human-reviewed"`, `"by": "human:operator"`, `generated: {"by": "agentcy:lead"`} {
			if !strings.Contains(concept, want) {
				t.Errorf("isolated=%v: the lead's concept lacks %s:\n%s", isolated, want, concept)
			}
		}
		if !strings.Contains(lead["index.md"], "# Concepts") || !strings.Contains(lead["log.md"], "verified by Human") {
			t.Errorf("isolated=%v: index or log lacks the concept", isolated)
		}
		worker, err := room.export(&room.workerA, room.room, false)
		if err != nil {
			t.Fatal(err)
		}
		_, hasConcept := worker["decisions/retry.md"]
		if hasConcept == isolated || strings.Contains(worker["log.md"], "**Concept**") == isolated {
			t.Errorf("isolated=%v: the worker's export has the concept: %v", isolated, hasConcept)
		}
	}
}
