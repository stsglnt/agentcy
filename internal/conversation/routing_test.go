package conversation

// Tests that a request runs in the store that holds its credential, whatever workspace
// key the caller sends as a hint.

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// foreignWorkspace is a workspace key that holds no conversation of the routing tests.
var foreignWorkspace = strings.Repeat("ef", 32)

// routedRoom creates a conversation with one invited Worker in the testWorkspace store
// and returns the create result.
func routedRoom(t *testing.T, handler *Handler) wire.Value {
	t.Helper()
	return mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Brief: "Routing", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Worker"}},
	}, startUnix).Result
}

func TestTokenFromAForeignHintRunsInItsStore(t *testing.T) {
	handler := newTestHandler(t)
	lead := text(routedRoom(t, handler), "token")

	outcome := mustMember(t, handler, &wire.Post{
		Workspace: foreignWorkspace, Token: lead, SubmissionID: "s1", Body: "Hello", Kind: "note",
	}, startUnix)
	if len(outcome.Added) != 1 || outcome.Added[0].Room.Workspace != testWorkspace {
		t.Errorf("added rooms = %+v, want the room in the token's store", outcome.Added)
	}
	if handler.stores.Exists(foreignWorkspace) {
		t.Error("a routed request created a store for the hint")
	}
}

// The stdio shim's automatic usage capture sends report_usage with the shim's own key, so a
// report with a session and cache tokens must land in the store of the member's token.
func TestUsageReportFromAForeignHintLandsInItsStore(t *testing.T) {
	handler := newTestHandler(t)
	created := routedRoom(t, handler)
	joined := mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(created, "invitations", "Worker")}, startUnix)
	session := "claude-code:11111111-2222-3333-4444-555555555555"

	mustMember(t, handler, &wire.ReportUsage{
		Workspace: foreignWorkspace, Token: text(joined.Result, "token"), Session: &session,
		InputTokens: 10, OutputTokens: 5, CacheReadTokens: 200, CacheCreationTokens: 30,
	}, startUnix)

	opened, err := handler.stores.Open(context.Background(), testWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	err = opened.Read(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT session || ' ' || input_tokens || '/' || output_tokens || '/' ||
			cache_read_tokens || '/' || cache_creation_tokens FROM session_usage`).Scan(&got)
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "agent:" + session + " 10/5/200/30"; got != want {
		t.Errorf("session_usage = %q, want %q", got, want)
	}
	if handler.stores.Exists(foreignWorkspace) {
		t.Error("a routed usage report created a store for the hint")
	}
}

func TestJoinFromAForeignHintRunsInTheStoreItsTagNames(t *testing.T) {
	handler := newTestHandler(t)
	created := routedRoom(t, handler)

	outcome := mustMember(t, handler, &wire.Join{
		Workspace: foreignWorkspace, Code: text(created, "invitations", "Worker"),
	}, startUnix)
	if got := text(outcome.Result, "conversation"); got != text(created, "conversation") {
		t.Errorf("joined %q, want %q", got, text(created, "conversation"))
	}
	if len(outcome.Notify) != 1 || outcome.Notify[0].Workspace != testWorkspace {
		t.Errorf("notify = %+v, want the room in the code's store", outcome.Notify)
	}
	status := mustMember(t, handler, &wire.Status{Workspace: foreignWorkspace, Token: text(outcome.Result, "token")}, startUnix)
	if got := text(status.Result, "participant"); got != "Worker" {
		t.Errorf("status participant = %q, want Worker", got)
	}
}

// Every member request type with a participant token must find the token's store from a
// foreign hint, so a new token request routes across folders without a second edit.
func TestEveryTokenRequestRoutesToTheTokensStore(t *testing.T) {
	handler := newTestHandler(t)
	lead := text(routedRoom(t, handler), "token")
	for _, request := range wire.MemberRequests() {
		fields := reflect.ValueOf(request).Elem()
		token := fields.FieldByName("Token")
		if !token.IsValid() {
			continue
		}
		if token.Kind() == reflect.Pointer {
			// An optional token, as in export_conversation.
			token.Set(reflect.ValueOf(&lead))
		} else {
			token.SetString(lead)
		}
		fields.FieldByName("Workspace").SetString(foreignWorkspace)
		meta := describeMemberRequest(request)
		if meta.credential != participantToken || meta.secret != lead {
			t.Errorf("%s: the dispatcher does not describe its token", request.Action())
			continue
		}
		if got := handler.storeKey(context.Background(), meta); got != testWorkspace {
			t.Errorf("%s: store %s, want the token's store", request.Action(), got)
		}
	}
}

func TestUnknownCredentialsKeepTheirErrors(t *testing.T) {
	handler := newTestHandler(t)
	routedRoom(t, handler)
	requests := map[string]wire.Request{
		invalidToken:      &wire.Status{Workspace: foreignWorkspace, Token: "unknown-token"},
		invalidInvitation: &wire.Join{Workspace: foreignWorkspace, Code: "AAAAAAAAAAAAAAAAAAAAAA.0123456789ab"},
		unknownMcpTask:    &wire.McpTaskStatus{Workspace: testWorkspace, TaskID: "unknown-task"},
	}
	for want, request := range requests {
		_, err := handler.Member(context.Background(), request, time.Unix(startUnix, 0))
		if err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %q", request.Action(), err, want)
		}
	}
}

func TestMcpTaskFromAForeignHintRunsInItsStore(t *testing.T) {
	dataDir := t.TempDir()
	checkout, err := paths.RealPath(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := paths.WorkspaceKey(checkout, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "plugins.json"), []byte(`{"plugins":{"glm":{"command":["/bin/echo"],"model":"zai/glm-5"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(newTestShared(t, dataDir, log.New(io.Discard, "", 0)), os.Environ(), &stubFreshRuns{ready: true})
	created := mustMember(t, handler, &wire.Create{
		Workspace: workspace, Brief: "Tasks", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Fresh"}}, Directory: &checkout,
	}, startUnix).Result
	launched := mustMember(t, handler, &wire.Launch{
		Workspace: foreignWorkspace, Token: text(created, "token"), Name: "Fresh", Plugin: "glm", McpTask: true,
	}, startUnix).Result
	taskID := text(launched, "mcp_task", "task_id")

	status := mustMember(t, handler, &wire.McpTaskStatus{Workspace: foreignWorkspace, TaskID: taskID}, startUnix)
	if got := text(status.Result, "participant"); got != "Fresh" {
		t.Errorf("task participant = %q, want Fresh", got)
	}
}

func TestRevokedTokenAfterACacheHitIsInvalid(t *testing.T) {
	handler := newTestHandler(t)
	created := routedRoom(t, handler)
	joined := mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(created, "invitations", "Worker")}, startUnix)
	worker := text(joined.Result, "token")
	mustMember(t, handler, &wire.Status{Workspace: foreignWorkspace, Token: worker}, startUnix)

	mustMember(t, handler, &wire.Invite{Workspace: testWorkspace, Token: text(created, "token"), Name: "Worker", Reinvite: true}, startUnix)
	_, err := handler.Member(context.Background(), &wire.Status{Workspace: foreignWorkspace, Token: worker}, time.Unix(startUnix, 0))
	if err == nil || err.Error() != invalidToken {
		t.Errorf("error %v, want %q", err, invalidToken)
	}
}

func TestUnsupportedAndUnreadableStoresAreSkipped(t *testing.T) {
	dataDir := t.TempDir()
	// Both keys sort before testWorkspace, so the scan meets them first.
	writeStoreAtVersion(t, dataDir, strings.Repeat("0", 64), 20)
	if err := os.WriteFile(filepath.Join(dataDir, "stores", strings.Repeat("1", 64)+".sqlite3"), []byte("not a database, long enough to be read as a header"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	handler := NewHandler(newTestShared(t, dataDir, log.New(&logged, "", 0)), nil, nil)
	lead := text(routedRoom(t, handler), "token")

	status := mustMember(t, handler, &wire.Status{Workspace: foreignWorkspace, Token: lead}, startUnix)
	if got := text(status.Result, "participant"); got != "Lead" {
		t.Errorf("status participant = %q, want Lead", got)
	}
	if strings.Count(logged.String(), "credential lookup skipped store") != 2 {
		t.Errorf("log %q does not name both skipped stores", logged.String())
	}
	if strings.Contains(logged.String(), lead) {
		t.Error("the log holds the token")
	}
}

// A joiner whose shim sends another key waits in the room of the code's store, so a post
// by a member who sends the right key wakes it.
func TestWaitingReadFromAForeignHintWakes(t *testing.T) {
	client, _ := stressDaemon(t)
	ctx := context.Background()
	created, err := client.Exchange(ctx, &wire.Create{Workspace: testWorkspace, Brief: "Wake", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Worker"}}})
	if err != nil {
		t.Fatal(err)
	}
	joined, err := client.Exchange(ctx, &wire.Join{Workspace: foreignWorkspace, Code: text(created, "invitations", "Worker")})
	if err != nil {
		t.Fatal(err)
	}
	cursor, _ := field(joined, "cursor").IntOf()
	type readResult struct {
		page wire.Value
		err  error
	}
	done := make(chan readResult, 1)
	started := time.Now()
	go func() {
		page, err := client.Exchange(ctx, &wire.Read{Workspace: foreignWorkspace, Token: text(joined, "token"), After: cursor, WaitSeconds: 20})
		done <- readResult{page, err}
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := client.Exchange(ctx, &wire.Post{Workspace: testWorkspace, Token: text(created, "token"), SubmissionID: "wake", Body: "Wake up", Kind: "note"}); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Errorf("the read returned after %s, not on the post's wake", elapsed)
	}
	if bodies := messageBodies(result.page); !containsString(bodies, "Wake up") {
		t.Errorf("read bodies %v, want the post", bodies)
	}
}
