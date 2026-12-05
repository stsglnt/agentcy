package conversation

// Tests that concept file sources are checked against the conversation's repository and
// that a concept turns stale when its cited lines change.

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// evidenceRoom is a conversation whose project folder is a Git repository with a cited
// file.
type evidenceRoom struct {
	handler   *Handler
	workspace string
	checkout  string
	room      string
	lead      string
}

// newEvidenceRoom creates the repository, the handler, and a conversation with a lead.
func newEvidenceRoom(t *testing.T) evidenceRoom {
	t.Helper()
	root, err := paths.RealPath(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "project")
	if err := os.MkdirAll(filepath.Join(checkout, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	environment := []string{"PATH="}
	workspace, err := paths.WorkspaceKey(checkout, environment)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(newTestShared(t, t.TempDir(), log.New(io.Discard, "", 0)), environment, &stubFreshRuns{ready: true})
	room := evidenceRoom{handler: handler, workspace: workspace, checkout: checkout}
	room.writeFile(t, "internal/retry.go", "package retry\n\nif !job.Idempotent {\n\treturn errFailFast\n}\n")
	created := mustMember(t, handler, &wire.Create{
		Workspace: workspace, Brief: "Evidence", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Worker"}}, Directory: &checkout,
	}, startUnix).Result
	room.room, room.lead = text(created, "conversation"), text(created, "token")
	return room
}

// writeFile writes content to a file of the repository.
func (room evidenceRoom) writeFile(t *testing.T, relative, content string) {
	t.Helper()
	path := filepath.Join(room.checkout, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

// write runs write_concept with one file source.
func (room evidenceRoom) write(resource, excerpt string, now int64) (wire.Value, error) {
	outcome, err := room.handler.Member(context.Background(), &wire.WriteConcept{
		Workspace: room.workspace, Token: room.lead, Path: "decisions/retry", Type: "Decision", Title: "Retry only idempotent jobs",
		Body: "Non-idempotent jobs fail fast.[^retry-go]", Tags: []string{}, Status: "draft",
		Sources: []wire.ConceptSource{{ID: "retry-go", Resource: stringPtr(resource), Excerpt: stringPtr(excerpt)}},
	}, time.Unix(now, 0))
	return outcome.Result, err
}

// list runs list_concepts and returns the first summary.
func (room evidenceRoom) list(t *testing.T) wire.Value {
	t.Helper()
	listed := mustMember(t, room.handler, &wire.ListConcepts{Workspace: room.workspace, Token: room.lead}, startUnix+90).Result
	concepts := field(listed, "concepts")
	if len(concepts.Items) != 1 {
		t.Fatalf("list = %s", listed.Compact())
	}
	return concepts.Items[0]
}

// verify runs operator_verify_concept for revision.
func (room evidenceRoom) verify(revision int64) (wire.Value, error) {
	outcome, err := room.handler.Operator(context.Background(), &wire.OperatorVerifyConcept{
		ConversationHeader: wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: room.checkout}, Conversation: room.room},
		Path:               "decisions/retry",
		Revision:           revision,
	}, time.Unix(startUnix+95, 0))
	return outcome.Result, err
}

func TestWriteConceptRefusesAQuoteThatDoesNotMatchTheFile(t *testing.T) {
	room := newEvidenceRoom(t)
	_, err := room.write("internal/retry.go#L3", "if job.Idempotent {", startUnix+10)
	if err == nil || !strings.Contains(err.Error(), "Source retry-go: The excerpt does not match internal/retry.go lines 3-3, which read:\nif !job.Idempotent {") {
		t.Fatalf("mismatch error = %v", err)
	}
	for _, resource := range []string{"../outside.go#L1", "internal/missing.go#L1", "internal/retry.go#L40"} {
		if _, err := room.write(resource, "x", startUnix+11); err == nil {
			t.Errorf("write with %s passed", resource)
		}
	}
	// A source without a line range is kept unchecked.
	if _, err := room.write("internal/retry.go", "anything", startUnix+12); err != nil {
		t.Fatalf("unchecked source: %v", err)
	}
}

func TestConceptTurnsStaleWhenItsCitedLinesChange(t *testing.T) {
	room := newEvidenceRoom(t)
	if _, err := room.write("internal/retry.go#L3-L4", "if !job.Idempotent {\n\treturn errFailFast", startUnix+10); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := room.list(t); got.Compact() != `{"path":"decisions/retry","type":"Decision","title":"Retry only idempotent jobs","status":"draft","trust":"unverified","stale":false,"stale_sources":[],"updated":1800000010}` {
		t.Fatalf("fresh summary = %s", got.Compact())
	}

	// An edit outside the cited lines keeps the concept fresh.
	room.writeFile(t, "internal/retry.go", "package retry\n\nif !job.Idempotent {\n\treturn errFailFast\n}\n\n// trailing note\n")
	if stale := field(room.list(t), "stale"); stale.Boolean {
		t.Fatal("an edit outside the range made the concept stale")
	}

	room.writeFile(t, "internal/retry.go", "package retry\n\nif !job.Retryable {\n\treturn errFailFast\n}\n")
	summary := room.list(t)
	if !field(summary, "stale").Boolean || field(summary, "stale_sources").Compact() != `["retry-go"]` {
		t.Fatalf("stale summary = %s", summary.Compact())
	}
	if _, err := room.verify(1); err == nil || !strings.Contains(err.Error(), "Concept cites lines that changed (sources: retry-go)") {
		t.Fatalf("verify of a stale concept = %v", err)
	}

	export := room.exportConcept(t)
	if !strings.Contains(export, "x-agentcy-stale: true\n") || !strings.Contains(export, `x-agentcy-stale-sources: ["retry-go"]`) {
		t.Fatalf("export frontmatter lacks the stale state:\n%s", export)
	}

	// Writing the concept again with the new lines makes it fresh, so the human can verify
	// it. Only the sources changed, so the text keeps revision 1.
	if _, err := room.write("internal/retry.go#L3-L4", "if !job.Retryable {\n\treturn errFailFast", startUnix+20); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if field(room.list(t), "stale").Boolean {
		t.Fatal("rewritten concept is still stale")
	}
	if _, err := room.verify(1); err != nil {
		t.Fatalf("verify after the rewrite: %v", err)
	}
}

// exportConcept returns the exported decisions/retry.md of the room.
func (room evidenceRoom) exportConcept(t *testing.T) string {
	t.Helper()
	outcome, err := room.handler.Member(context.Background(), &wire.ExportConversation{
		Workspace: room.workspace, Token: stringPtr(room.lead), Conversation: room.room,
	}, time.Unix(startUnix+100, 0))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	for _, file := range field(outcome.Result, "files").Items {
		if text(file, "path") == "decisions/retry.md" {
			return text(file, "content")
		}
	}
	t.Fatalf("export has no decisions/retry.md: %s", outcome.Result.Compact())
	return ""
}

// search runs search_concepts for query.
func (room evidenceRoom) search(t *testing.T, query string, all bool) wire.Value {
	t.Helper()
	return mustMember(t, room.handler, &wire.SearchConcepts{Workspace: room.workspace, Query: query, All: all}, startUnix+200).Result
}

func TestSearchConceptsFindsClosedConversationsWithTheirStaleState(t *testing.T) {
	room := newEvidenceRoom(t)
	if _, err := room.write("internal/retry.go#L3", "if !job.Idempotent {", startUnix+10); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := room.search(t, "idempotent", false).Compact(); got != `{"concepts":[]}` {
		t.Fatalf("an open conversation's concept was found: %s", got)
	}
	mustMember(t, room.handler, &wire.Close{Workspace: room.workspace, Token: room.lead}, startUnix+30)

	hits := field(room.search(t, "idempot", false), "concepts")
	if len(hits.Items) != 1 {
		t.Fatalf("hits = %s", hits.Compact())
	}
	hit := hits.Items[0]
	if text(hit, "conversation") != room.room || text(hit, "directory") != room.checkout || text(hit, "path") != "decisions/retry" ||
		text(hit, "trust") != "unverified" || field(hit, "stale").Boolean || !strings.Contains(text(hit, "excerpt"), "Non-idempotent") {
		t.Fatalf("hit = %s", hit.Compact())
	}

	room.writeFile(t, "internal/retry.go", "package retry\n\nif !job.Retryable {\n}\n")
	hit = field(room.search(t, "idempotent", true), "concepts").Items[0]
	if !field(hit, "stale").Boolean || field(hit, "stale_sources").Compact() != `["retry-go"]` {
		t.Fatalf("stale hit across stores = %s", hit.Compact())
	}
	if got := room.search(t, "nothing-like-this", true).Compact(); got != `{"concepts":[]}` {
		t.Fatalf("unrelated query = %s", got)
	}
	if _, err := room.handler.Member(context.Background(), &wire.SearchConcepts{Workspace: room.workspace, Query: "!!"}, time.Unix(startUnix, 0)); err == nil {
		t.Fatal("a query without words passed")
	}
}
