//go:build e2e

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This test starts a real core. AGENTCY_CORE_CMD is the core command, split on whitespace
// and run with no shell. Run the test under the project's environment, so VIRTUAL_ENV names
// the interpreter that runs the fixture plugin:
//
//	AGENTCY_CORE_CMD="$PWD/bin/agentcy core" uv run --locked go test -tags e2e ./tui/...

// repositoryRoot is the agentcy clone, three levels above this package.
var repositoryRoot = filepath.Join("..", "..", "..")

// projectPython returns the interpreter of the environment that uv run activated.
func projectPython(t *testing.T) string {
	t.Helper()
	environment := os.Getenv("VIRTUAL_ENV")
	if environment == "" {
		t.Fatal("VIRTUAL_ENV is unset: run this test with `uv run --locked go test -tags e2e ./...`")
	}
	return filepath.Join(environment, "bin", "python")
}

// registerFixturePlugin writes a private plugins.json with the fixture plugin as "fixture".
func registerFixturePlugin(t *testing.T, home string, python string) {
	t.Helper()
	fixture, err := filepath.Abs(filepath.Join(repositoryRoot, "tests", "fixtures", "fake_run_plugin.py"))
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"plugins": map[string]any{
		"fixture": map[string]any{
			"command": []string{python, fixture}, "model": "test/model", "timeout_seconds": 120,
		},
	}}
	content, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "plugins.json"), content, 0o600); err != nil {
		t.Fatal(err)
	}
}

// coreCommand returns the core command from AGENTCY_CORE_CMD.
func coreCommand(t *testing.T) []string {
	t.Helper()
	configured := strings.Fields(os.Getenv("AGENTCY_CORE_CMD"))
	if len(configured) == 0 {
		t.Fatal(`AGENTCY_CORE_CMD is unset: set it to the core command, for example "$PWD/bin/agentcy core"`)
	}
	return configured
}

// startCore runs the core command with a short private AGENTCY_HOME and waits for its
// socket. The core stops when the test ends.
func startCore(t *testing.T) string {
	t.Helper()
	python := projectPython(t)
	home := shortHome(t)
	registerFixturePlugin(t, home, python)
	command := coreCommand(t)
	core := exec.Command(command[0], command[1:]...)
	core.Dir = home
	core.Env = []string{"AGENTCY_HOME=" + home, "PATH=/usr/bin:/bin"}
	logFile, err := os.Create(filepath.Join(home, "core.log"))
	if err != nil {
		t.Fatal(err)
	}
	core.Stdout, core.Stderr = logFile, logFile
	if err := core.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		core.Process.Kill()
		core.Wait()
		logFile.Close()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(home, socketFile)); err == nil {
			return home
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(home, "core.log"))
			t.Fatalf("core did not start:\n%s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestClientDrivesARealCore(t *testing.T) {
	home := startCore(t)
	workspace := filepath.Join(home, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	client := NewClient(home)

	info, err := client.Info()
	if err != nil || info.Version == "" {
		t.Fatalf("Info() = %+v, %v", info, err)
	}
	plugins, err := client.Plugins()
	if err != nil || len(plugins.Plugins) != 1 || plugins.Plugins[0].Name != "fixture" {
		t.Fatalf("Plugins() = %+v, %v", plugins, err)
	}
	created, err := client.Create(CreateRequest{
		Directory: workspace, Brief: "Check the retry rule.", Lead: "Lead", Invitees: []string{"Worker"},
	})
	if err != nil || len(created.Invitations) != 2 || created.Invitations[0].Participant != "Lead" {
		t.Fatalf("Create() = %+v, %v", created, err)
	}
	conversation := created.Conversation
	queued, err := client.Launch(LaunchRequest{
		Directory: workspace, Conversation: conversation, Name: "Worker", Plugin: "fixture",
	})
	if err != nil || queued.AssignmentID == "" {
		t.Fatalf("Launch() = %+v, %v", queued, err)
	}
	posted, err := client.Post(PostRequest{
		Directory: workspace, Conversation: conversation, SubmissionID: submissionID(),
		Body: "Start with the tests.", Kind: "question", To: "Lead",
	})
	if err != nil || posted.MessageID == 0 {
		t.Fatalf("Post() = %+v, %v", posted, err)
	}

	view, err := client.Show(ShowRequest{Directory: workspace, Conversation: conversation})
	if err != nil {
		t.Fatalf("Show() error = %v", err)
	}
	last := view.Messages[len(view.Messages)-1]
	if last.ID != posted.MessageID || last.Label != humanName || last.Kind != "question" || last.To != "Lead" {
		t.Fatalf("last message = %+v", last)
	}
	if view.Status.Members["Worker"].LaunchState == "" || view.Status.Members[humanName].Role != "human" {
		t.Fatalf("members = %+v", view.Status.Members)
	}
	listed, err := client.List(ListRequest{Directory: workspace})
	if err != nil || len(listed.Conversations) != 1 || listed.Conversations[0].Conversation != conversation {
		t.Fatalf("List() = %+v, %v", listed, err)
	}

	title := "Retry audit"
	renamed, err := client.Rename(RenameRequest{Directory: workspace, Conversation: conversation, Title: &title})
	if err != nil || renamed.Title != title {
		t.Fatalf("Rename() = %+v, %v", renamed, err)
	}
	listed, err = client.List(ListRequest{Directory: workspace})
	if err != nil || len(listed.Conversations) != 1 || listed.Conversations[0].Title != title {
		t.Fatalf("List() after rename = %+v, %v", listed, err)
	}

	goalState := goalMet
	goal, err := client.SetGoal(SetGoalRequest{
		Directory: workspace, Conversation: conversation, Text: "Ship the retry fix", State: &goalState,
	})
	if err != nil || goal.Goal == nil || goal.Goal.State != goalMet || goal.Goal.Text != "Ship the retry fix" {
		t.Fatalf("SetGoal() = %+v, %v", goal, err)
	}
	view, err = client.Show(ShowRequest{Directory: workspace, Conversation: conversation})
	if err != nil || view.Status.Goal != "Ship the retry fix" || view.Status.GoalState != goalMet {
		t.Fatalf("Show() after SetGoal: goal %q %q, %v", view.Status.Goal, view.Status.GoalState, err)
	}
	cleared, err := client.SetGoal(SetGoalRequest{Directory: workspace, Conversation: conversation})
	if err != nil || !cleared.Cleared {
		t.Fatalf("SetGoal() clear = %+v, %v", cleared, err)
	}

	closed, err := client.Close(CloseRequest{Directory: workspace, Conversation: conversation, Summary: "Done."})
	if err != nil || !closed.Closed {
		t.Fatalf("Close() = %+v, %v", closed, err)
	}
	view, err = client.Show(ShowRequest{Directory: workspace, Conversation: conversation, After: view.Cursor})
	if err != nil || view.Status.Open {
		t.Fatalf("Show() after close = %+v, %v", view.Status, err)
	}

	archived, err := client.Archive(ArchiveRequest{Directory: workspace, Conversation: conversation, Archived: true})
	if err != nil || !archived.Archived {
		t.Fatalf("Archive() = %+v, %v", archived, err)
	}
	listed, err = client.List(ListRequest{Directory: workspace, Archived: true})
	if err != nil || len(listed.Conversations) != 1 || listed.Conversations[0].Conversation != conversation {
		t.Fatalf("List(archived) = %+v, %v", listed, err)
	}
	found, err := client.Search(SearchRequest{Directory: workspace, Query: "tests"})
	if err != nil || len(found.Hits) != 1 || found.Hits[0].MessageID == nil || *found.Hits[0].MessageID != posted.MessageID {
		t.Fatalf("Search() = %+v, %v", found, err)
	}
	if !found.Hits[0].Archived || found.Hits[0].Author == nil || *found.Hits[0].Author != humanName {
		t.Fatalf("hit = %+v", found.Hits[0])
	}

	reopened, err := client.Reopen(ReopenRequest{Directory: workspace, Conversation: conversation, Note: "Continue."})
	if err != nil || !reopened.Reopened {
		t.Fatalf("Reopen() = %+v, %v", reopened, err)
	}
	view, err = client.Show(ShowRequest{Directory: workspace, Conversation: conversation, After: view.Cursor})
	if err != nil || !view.Status.Open || view.Archived {
		t.Fatalf("Show() after reopen = %+v, %v", view, err)
	}
}

// TestAllFoldersListsChatsOfOtherFolders creates a chat in folder A, then lists, searches
// and shows it from folder B: list and search find it only with All, and every result
// carries folder A.
func TestAllFoldersListsChatsOfOtherFolders(t *testing.T) {
	home := startCore(t)
	folderA, folderB := filepath.Join(home, "a"), filepath.Join(home, "b")
	for _, folder := range []string{folderA, folderB} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The core records the folder without symbolic links, such as /tmp on macOS.
	wantFolder, err := filepath.EvalSymlinks(folderA)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(home)
	created, err := client.Create(CreateRequest{Directory: folderA, Brief: "Audit the upload limits.", Lead: "Lead", Invitees: []string{"Worker"}})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	// Folder B needs a store of its own, so a narrow list in B reads an existing store.
	if _, err := client.Create(CreateRequest{Directory: folderB, Brief: "Other work.", Lead: "Lead", Invitees: []string{"Worker"}}); err != nil {
		t.Fatalf("Create() in folder B error = %v", err)
	}

	narrow, err := client.List(ListRequest{Directory: folderB})
	if err != nil || containsConversation(narrow.Conversations, created.Conversation) {
		t.Fatalf("List(folder B) = %+v, %v, want no chat of folder A", narrow, err)
	}
	wide, err := client.List(ListRequest{Directory: folderB, All: true})
	if err != nil {
		t.Fatalf("List(all) error = %v", err)
	}
	if entry, found := findConversation(wide.Conversations, created.Conversation); !found || entry.Directory != wantFolder {
		t.Fatalf("List(all) = %+v, want the chat with folder %s", wide.Conversations, wantFolder)
	}

	hits, err := client.Search(SearchRequest{Directory: folderB, Query: "upload"})
	if err != nil || len(hits.Hits) != 0 {
		t.Fatalf("Search(folder B) = %+v, %v, want no hits", hits, err)
	}
	hits, err = client.Search(SearchRequest{Directory: folderB, Query: "upload", All: true})
	if err != nil || len(hits.Hits) != 1 || hits.Hits[0].Conversation != created.Conversation || hits.Hits[0].Directory != wantFolder {
		t.Fatalf("Search(all) = %+v, %v, want one hit with folder %s", hits, err, wantFolder)
	}

	view, err := client.Show(ShowRequest{Directory: folderB, Conversation: created.Conversation})
	if err != nil || view.Directory != wantFolder {
		t.Fatalf("Show(from folder B) = %+v, %v, want folder %s", view, err, wantFolder)
	}
}

// findConversation returns the list entry of a conversation, if listed.
func findConversation(entries []ConversationSummary, conversation string) (ConversationSummary, bool) {
	for _, entry := range entries {
		if entry.Conversation == conversation {
			return entry, true
		}
	}
	return ConversationSummary{}, false
}

// containsConversation reports whether a conversation is listed.
func containsConversation(entries []ConversationSummary, conversation string) bool {
	_, found := findConversation(entries, conversation)
	return found
}
