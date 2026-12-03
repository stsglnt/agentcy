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
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// directoryTest is a handler with a real project folder, a symbolic link to it, and the
// folder's workspace key.
type directoryTest struct {
	handler   *Handler
	shared    Shared
	checkout  string
	alias     string
	workspace string
}

// newDirectoryTest creates a project folder outside Git and a handler that keys it.
func newDirectoryTest(t *testing.T) directoryTest {
	t.Helper()
	root, err := paths.RealPath(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(root, "project")
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(checkout, alias); err != nil {
		t.Fatal(err)
	}
	environment := []string{"PATH="}
	workspace, err := paths.WorkspaceKey(checkout, environment)
	if err != nil {
		t.Fatal(err)
	}
	shared := newTestShared(t, t.TempDir(), log.New(io.Discard, "", 0))
	return directoryTest{
		handler: NewHandler(shared, environment, nil), shared: shared,
		checkout: checkout, alias: alias, workspace: workspace,
	}
}

// storedDirectory reads conversation.directory of a room.
func (test directoryTest) storedDirectory(t *testing.T, room string) sql.NullString {
	t.Helper()
	opened, err := test.shared.Stores.Open(context.Background(), test.workspace)
	if err != nil {
		t.Fatal(err)
	}
	var directory sql.NullString
	err = opened.Read(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT directory FROM conversation WHERE id = ?", room).Scan(&directory)
	})
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

// create sends a member create with directory and returns the new conversation ID.
func (test directoryTest) create(t *testing.T, directory *string) (string, error) {
	t.Helper()
	outcome, err := test.handler.Member(context.Background(), &wire.Create{
		Workspace: test.workspace, Brief: "Folder check", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker"}}, Directory: directory,
	}, time.Unix(startUnix, 0))
	if err != nil {
		return "", err
	}
	return text(outcome.Result, "conversation"), nil
}

func TestMemberCreateStoresTheRealFolder(t *testing.T) {
	test := newDirectoryTest(t)
	room, err := test.create(t, &test.alias)
	if err != nil {
		t.Fatal(err)
	}
	if got := test.storedDirectory(t, room); got != (sql.NullString{String: test.checkout, Valid: true}) {
		t.Errorf("directory = %v, want %s", got, test.checkout)
	}
}

func TestMemberCreateWithoutAFolderStoresNull(t *testing.T) {
	test := newDirectoryTest(t)
	room, err := test.create(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := test.storedDirectory(t, room); got.Valid {
		t.Errorf("directory = %q, want NULL", got.String)
	}
}

func TestMemberCreateRefusesAFolderOfAnotherWorkspace(t *testing.T) {
	test := newDirectoryTest(t)
	other := t.TempDir()
	for name, directory := range map[string]string{"another workspace": other, "relative path": "project"} {
		_, err := test.create(t, &directory)
		rejection, isRejection := err.(*core.Rejection)
		if !isRejection || rejection.Message != core.CreateOutsideWorkspace {
			t.Errorf("%s: error = %v, want the rejection %q", name, err, core.CreateOutsideWorkspace)
		}
	}
	if test.shared.Stores.Exists(test.workspace) {
		t.Error("a refused create opened the store")
	}
}

func TestOperatorCreateStoresTheRealFolder(t *testing.T) {
	test := newDirectoryTest(t)
	outcome, err := test.handler.Operator(context.Background(), &wire.OperatorCreate{
		CheckoutHeader: wire.CheckoutHeader{Directory: test.alias},
		Brief:          "Operator folder check", Lead: "Lead",
	}, time.Unix(startUnix, 0))
	if err != nil {
		t.Fatal(err)
	}
	room := text(outcome.Result, "conversation")
	if got := test.storedDirectory(t, room); got != (sql.NullString{String: test.checkout, Valid: true}) {
		t.Errorf("directory = %v, want %s", got, test.checkout)
	}
}
