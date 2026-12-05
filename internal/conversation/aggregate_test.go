package conversation

// Tests of the lists that cover every store and of the store list.

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// timedEntry is a list entry with a conversation name and an optional created time.
func timedEntry(name string, created *int64) wire.Value {
	entry := wire.NewObject()
	entry.Set("conversation", wire.TextValue(name))
	if created == nil {
		entry.Set("created", wire.NullValue())
	} else {
		entry.Set("created", wire.IntValue(*created))
	}
	return entry
}

// names lists the conversation names of entries in order.
func names(entries []wire.Value) []string {
	listed := make([]string, 0, len(entries))
	for _, entry := range entries {
		listed = append(listed, text(entry, "conversation"))
	}
	return listed
}

func TestNewestFirstOrdersByTimeKeepsTiesAndCaps(t *testing.T) {
	early, late := int64(100), int64(200)
	entries := []wire.Value{
		timedEntry("untimed", nil), timedEntry("early", &early), timedEntry("late-1", &late), timedEntry("late-2", &late),
	}
	if got := strings.Join(names(newestFirst(entries, 10)), " "); got != "late-1 late-2 early untimed" {
		t.Errorf("order = %s", got)
	}
	if got := len(newestFirst(entries, 2)); got != 2 {
		t.Errorf("capped length = %d, want 2", got)
	}
}

// acrossStoresHandler returns a handler whose data directory holds a store at another
// schema version and a file that is not a database, both sorted before the real stores.
func acrossStoresHandler(t *testing.T) (*Handler, *bytes.Buffer) {
	t.Helper()
	dataDir := t.TempDir()
	writeStoreAtVersion(t, dataDir, strings.Repeat("0", 64), 19)
	if err := os.WriteFile(filepath.Join(dataDir, "stores", strings.Repeat("1", 64)+".sqlite3"), []byte("not a database, long enough to be read as a header"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	return NewHandler(newTestShared(t, dataDir, log.New(&logged, "", 0)), nil, nil), &logged
}

// createIn creates a conversation in a store at a time and returns its ID.
func createIn(t *testing.T, handler *Handler, workspace, brief string, now int64) string {
	t.Helper()
	created := mustMember(t, handler, &wire.Create{
		Workspace: workspace, Brief: brief, Initiator: "Lead", Invitees: []wire.Slot{{Name: "Worker"}},
	}, now)
	return text(created.Result, "conversation")
}

// mustOperator runs an operator request and fails the test on error.
func mustOperator(t *testing.T, handler *Handler, request wire.OperatorRequest, now int64) wire.Value {
	t.Helper()
	outcome, err := handler.Operator(context.Background(), request, time.Unix(now, 0))
	if err != nil {
		t.Fatalf("%s failed: %v", request.Action(), err)
	}
	return outcome.Result
}

func TestListAcrossStoresMergesNewestFirstAndSkipsBrokenStores(t *testing.T) {
	handler, logged := acrossStoresHandler(t)
	older := createIn(t, handler, testWorkspace, "Older retry work", startUnix)
	newer := createIn(t, handler, foreignWorkspace, "Newer retry work", startUnix+10)
	checkout := wire.CheckoutHeader{Directory: t.TempDir()}

	listed := mustOperator(t, handler, &wire.OperatorList{CheckoutHeader: checkout, All: true}, startUnix+20)
	conversations, _ := listed.Get("conversations")
	if got, want := strings.Join(names(conversations.Items), " "), newer+" "+older; got != want {
		t.Errorf("list order = %s, want %s", got, want)
	}
	found := mustOperator(t, handler, &wire.OperatorSearch{CheckoutHeader: checkout, Query: "retry", All: true}, startUnix+20)
	hits, _ := found.Get("hits")
	if got, want := strings.Join(names(hits.Items), " "), newer+" "+older; got != want {
		t.Errorf("search order = %s, want %s", got, want)
	}
	if strings.Count(logged.String(), "list across stores skipped store") != 4 {
		t.Errorf("log %q does not name both broken stores for both requests", logged.String())
	}

	narrow := mustOperator(t, handler, &wire.OperatorList{CheckoutHeader: checkout}, startUnix+20)
	if conversations, _ := narrow.Get("conversations"); len(conversations.Items) != 0 {
		t.Errorf("a list without all = %v, want the checkout's store only", narrow.Compact())
	}
}

func TestStoresListsTheMostRecentlyActiveFirst(t *testing.T) {
	handler, logged := acrossStoresHandler(t)
	quiet := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Brief: "Quiet", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Worker"}},
	}, startUnix).Result
	createIn(t, handler, foreignWorkspace, "Busy", startUnix+10)

	result := mustOperator(t, handler, &wire.OperatorStores{}, startUnix+20)
	stores, _ := result.Get("stores")
	if len(stores.Items) != 2 || text(stores.Items[0], "key") != foreignWorkspace {
		t.Fatalf("stores = %s, want the two readable stores, the newer conversation first", result.Compact())
	}

	// A later message makes the older store the most recently active one.
	mustMember(t, handler, &wire.Post{
		Workspace: testWorkspace, Token: text(quiet, "token"), SubmissionID: "s1", Body: "Later", Kind: "note",
	}, startUnix+30)
	result = mustOperator(t, handler, &wire.OperatorStores{}, startUnix+40)
	stores, _ = result.Get("stores")
	first := stores.Items[0]
	if text(first, "key") != testWorkspace || field(first, "conversations").Literal != "1" || field(first, "last_activity").Literal != "1800000030" {
		t.Errorf("stores = %s, want the store with the later message first", result.Compact())
	}
	if strings.Count(logged.String(), "store list skipped store") != 4 {
		t.Errorf("log %q does not name both skipped stores for both requests", logged.String())
	}
}

// The store list names the newest project folder that still exists, so a removed
// worktree does not hide its store, and falls back to the newest folder when none exists.
func TestStoresSkipsAFolderThatNoLongerExists(t *testing.T) {
	h := newCacheHarness(t, wire.Create{})
	h.now++
	newer := text(h.member(&wire.Create{Workspace: h.workspace, Brief: "Newer", Initiator: "Lead"}), "conversation")
	kept, removed := t.TempDir(), filepath.Join(t.TempDir(), "removed-worktree")
	opened, err := h.shared.Stores.Open(h.ctx, h.workspace)
	if err != nil {
		t.Fatal(err)
	}
	err = opened.Write(h.ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE conversation SET directory = ? WHERE id = ?", kept, h.room); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE conversation SET directory = ? WHERE id = ?", removed, newer)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	directoryOf := func() string {
		result := mustOperator(t, h.handler, &wire.OperatorStores{}, h.now)
		stores, _ := result.Get("stores")
		return text(stores.Items[0], "directory")
	}
	if got := directoryOf(); got != kept {
		t.Errorf("directory = %s, want the existing folder %s", got, kept)
	}
	if err := os.RemoveAll(kept); err != nil {
		t.Fatal(err)
	}
	if got := directoryOf(); got != removed {
		t.Errorf("directory = %s, want the newest folder %s when none exists", got, removed)
	}
}

// operatorError runs an operator request and returns its error text, or "" on success.
func operatorError(handler *Handler, request wire.OperatorRequest, now int64) string {
	if _, err := handler.Operator(context.Background(), request, time.Unix(now, 0)); err != nil {
		return err.Error()
	}
	return ""
}

// A checkout that no longer exists fails only the requests scoped to it: lists across
// stores, the store list and requests for an existing conversation still answer.
func TestAMissingCheckoutFailsOnlyCheckoutScopedRequests(t *testing.T) {
	handler, _ := acrossStoresHandler(t)
	conversation := createIn(t, handler, testWorkspace, "Gone checkout work", startUnix)
	missing := wire.CheckoutHeader{Directory: filepath.Join(t.TempDir(), "missing")}
	inConversation := wire.ConversationHeader{CheckoutHeader: missing, Conversation: conversation}

	listed := mustOperator(t, handler, &wire.OperatorList{CheckoutHeader: missing, All: true}, startUnix+10)
	if conversations, _ := listed.Get("conversations"); len(conversations.Items) != 1 {
		t.Errorf("list across stores = %s, want the one conversation", listed.Compact())
	}
	found := mustOperator(t, handler, &wire.OperatorSearch{CheckoutHeader: missing, Query: "checkout", All: true}, startUnix+10)
	if hits, _ := found.Get("hits"); len(hits.Items) != 1 {
		t.Errorf("search across stores = %s, want one hit", found.Compact())
	}
	shown := mustOperator(t, handler, &wire.OperatorShow{ConversationHeader: inConversation}, startUnix+10)
	if got := text(shown, "conversation"); got != conversation {
		t.Errorf("show = %s, want the conversation", shown.Compact())
	}
	target, err := handler.ResolveOperatorPing(context.Background(), &wire.OperatorPing{ConversationHeader: inConversation, Name: "Worker"}, time.Unix(startUnix+10, 0))
	if err != nil || target.Room.Workspace != testWorkspace {
		t.Errorf("operator ping target %+v, error %v, want the Worker of the conversation's store", target, err)
	}

	const checkoutError = "Directory must be an existing directory"
	unknown := wire.ConversationHeader{CheckoutHeader: missing, Conversation: strings.Repeat("0", 24)}
	scoped := map[string]wire.OperatorRequest{
		"list":                 &wire.OperatorList{CheckoutHeader: missing},
		"search":               &wire.OperatorSearch{CheckoutHeader: missing, Query: "checkout"},
		"create":               &wire.OperatorCreate{CheckoutHeader: missing, Brief: "New", Lead: "Lead"},
		"unknown conversation": &wire.OperatorShow{ConversationHeader: unknown},
	}
	for name, request := range scoped {
		if got := operatorError(handler, request, startUnix+10); got != checkoutError {
			t.Errorf("%s: error %q, want %q", name, got, checkoutError)
		}
	}
	if _, err := handler.ResolveOperatorPing(context.Background(), &wire.OperatorPing{ConversationHeader: unknown, Name: "Worker"}, time.Unix(startUnix+10, 0)); err == nil || err.Error() != checkoutError {
		t.Errorf("operator ping of an unknown conversation: error %v, want %q", err, checkoutError)
	}
}

// A search across stores keeps the newest hits, even when one store holds more than a
// page of older hits that rank higher.
func TestSearchAcrossStoresKeepsTheNewestHits(t *testing.T) {
	handler, _ := acrossStoresHandler(t)
	lead := text(mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Brief: "Ranking", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Worker"}},
	}, startUnix).Result, "token")
	post := func(body string, now int64) {
		mustMember(t, handler, &wire.Post{
			Workspace: testWorkspace, Token: lead, SubmissionID: fmt.Sprintf("s%d", now), Body: body, Kind: "note",
		}, now)
	}
	for index := range searchLimit {
		post(fmt.Sprintf("needle needle needle %d", index), startUnix+1+int64(index))
	}
	post("needle "+strings.Repeat("filler words that dilute the rank ", 10), startUnix+100)

	found := mustOperator(t, handler, &wire.OperatorSearch{CheckoutHeader: wire.CheckoutHeader{Directory: t.TempDir()}, Query: "needle", All: true}, startUnix+200)
	hits, _ := found.Get("hits")
	if len(hits.Items) != searchLimit {
		t.Fatalf("%d hits, want %d", len(hits.Items), searchLimit)
	}
	if created, _ := createdTime(hits.Items[0]); created != startUnix+100 {
		t.Errorf("first hit created at %d, want the newest message at %d", created, startUnix+100)
	}
}
