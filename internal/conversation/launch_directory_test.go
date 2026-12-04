package conversation

// Tests that a fresh run starts in the conversation's stored project folder.

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// launchTest is a handler with a stub fresh-run worker, one configured plugin, a project
// folder outside Git, and the folder's workspace key.
type launchTest struct {
	handler   *Handler
	runs      *stubFreshRuns
	checkout  string
	workspace string
}

// newLaunchTest creates the project folder and the handler.
func newLaunchTest(t *testing.T) launchTest {
	t.Helper()
	root, err := paths.RealPath(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "project")
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := []string{"PATH="}
	workspace, err := paths.WorkspaceKey(checkout, environment)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "plugins.json"), []byte(`{"plugins":{"glm":{"command":["/bin/echo"],"model":"zai/glm-5"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runs := &stubFreshRuns{ready: true}
	handler := NewHandler(newTestShared(t, dataDir, log.New(io.Discard, "", 0)), environment, runs)
	return launchTest{handler: handler, runs: runs, checkout: checkout, workspace: workspace}
}

// create creates a conversation with a Fresh slot, recording directory as its project
// folder, and returns the lead's token and the conversation ID.
func (test launchTest) create(t *testing.T, directory *string) (string, string) {
	t.Helper()
	created := mustMember(t, test.handler, &wire.Create{
		Workspace: test.workspace, Brief: "Launch", Initiator: "Lead", Invitees: []wire.Slot{{Name: "Fresh"}}, Directory: directory,
	}, startUnix).Result
	return text(created, "token"), text(created, "conversation")
}

// launch launches Fresh as the lead, sending an ignored directory as an older shim does.
func (test launchTest) launch(lead string) error {
	ignored := "/ignored"
	_, err := test.handler.Member(context.Background(), &wire.Launch{
		Workspace: test.workspace, Token: lead, Name: "Fresh", Plugin: "glm", Directory: &ignored,
	}, time.Unix(startUnix, 0))
	return err
}

func TestLaunchStartsInTheStoredFolder(t *testing.T) {
	test := newLaunchTest(t)
	lead, _ := test.create(t, &test.checkout)

	if err := test.launch(lead); err != nil {
		t.Fatal(err)
	}
	if len(test.runs.dispatched) != 1 || test.runs.dispatched[0].Start.Workspace != test.checkout {
		t.Errorf("dispatched %+v, want one run in %s", test.runs.dispatched, test.checkout)
	}
}

func TestLaunchRefusesAMissingFolder(t *testing.T) {
	test := newLaunchTest(t)
	lead, _ := test.create(t, &test.checkout)
	if err := os.Remove(test.checkout); err != nil {
		t.Fatal(err)
	}

	want := fmt.Sprintf(missingProjectFolder, test.checkout)
	if err := test.launch(lead); err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
	if len(test.runs.dispatched) != 0 {
		t.Errorf("dispatched %d runs, want none", len(test.runs.dispatched))
	}
}

func TestLaunchRefusesAFolderThatNowBelongsToAnotherStore(t *testing.T) {
	test := newLaunchTest(t)
	lead, _ := test.create(t, &test.checkout)
	other := filepath.Join(filepath.Dir(test.checkout), "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(test.checkout); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, test.checkout); err != nil {
		t.Fatal(err)
	}

	want := fmt.Sprintf(foreignProjectFolder, test.checkout)
	if err := test.launch(lead); err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
	if len(test.runs.dispatched) != 0 {
		t.Errorf("dispatched %d runs, want none", len(test.runs.dispatched))
	}
}

func TestLaunchRefusesAConversationWithoutAFolder(t *testing.T) {
	test := newLaunchTest(t)
	lead, conversation := test.create(t, nil)

	if err := test.launch(lead); err == nil || err.Error() != noProjectFolder {
		t.Errorf("member launch error %v, want %q", err, noProjectFolder)
	}
	_, err := test.handler.Operator(context.Background(), &wire.OperatorLaunch{
		ConversationHeader: wire.ConversationHeader{
			CheckoutHeader: wire.CheckoutHeader{Directory: test.checkout},
			Conversation:   conversation,
		},
		Name: "Fresh", Plugin: "glm",
	}, time.Unix(startUnix, 0))
	if err == nil || err.Error() != noProjectFolder {
		t.Errorf("operator launch error %v, want %q", err, noProjectFolder)
	}
	if len(test.runs.dispatched) != 0 {
		t.Errorf("dispatched %d runs, want none", len(test.runs.dispatched))
	}
}

// slowGitScript is a fake Git that answers "not a repository". For a folder with a .git
// entry it first touches a marker file and sleeps, like a slow key lookup.
const slowGitScript = `#!/bin/sh
if [ -e "$2/.git" ]; then /usr/bin/touch "%s"; /bin/sleep 2; fi
exit 1
`

// An operator launch resolves the project folder's key, which can run Git for seconds,
// before it takes the store's only writer, so other writes to the store do not wait.
func TestOperatorLaunchChecksTheFolderOutsideTheWriteLock(t *testing.T) {
	root, err := paths.RealPath(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	checkout, bin, marker := filepath.Join(root, "project"), filepath.Join(root, "bin"), filepath.Join(root, "git-started")
	for _, directory := range []string{checkout, bin} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "git"), fmt.Appendf(nil, slowGitScript, marker), 0o700); err != nil {
		t.Fatal(err)
	}
	environment := []string{"PATH=" + bin}
	workspace, err := paths.WorkspaceKey(checkout, environment)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "plugins.json"), []byte(`{"plugins":{"glm":{"command":["/bin/echo"],"model":"zai/glm-5"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runs := &stubFreshRuns{ready: true}
	test := launchTest{handler: NewHandler(newTestShared(t, dataDir, log.New(io.Discard, "", 0)), environment, runs), runs: runs, checkout: checkout, workspace: workspace}
	lead, conversation := test.create(t, &checkout)
	// A new .git entry makes the key cache look the folder up again, through the slow Git.
	if err := os.Mkdir(filepath.Join(checkout, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	launched := make(chan error, 1)
	go func() {
		_, err := test.handler.Operator(context.Background(), &wire.OperatorLaunch{
			ConversationHeader: wire.ConversationHeader{
				CheckoutHeader: wire.CheckoutHeader{Directory: bin},
				Conversation:   conversation,
			},
			Name: "Fresh", Plugin: "glm",
		}, time.Unix(startUnix, 0))
		launched <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the launch never looked up the folder's key")
		}
	}
	started := time.Now()
	mustMember(t, test.handler, &wire.Post{Workspace: workspace, Token: lead, SubmissionID: "s1", Body: "Meanwhile", Kind: "note"}, startUnix)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("a post waited %s for the launch's folder check", elapsed)
	}
	if err := <-launched; err != nil {
		t.Fatalf("operator launch: %v", err)
	}
	if len(runs.dispatched) != 1 || runs.dispatched[0].Start.Workspace != checkout {
		t.Errorf("dispatched %+v, want one run in %s", runs.dispatched, checkout)
	}
}
