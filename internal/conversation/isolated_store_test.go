package conversation

import (
	"context"
	"database/sql"
	"github.com/witseko/agentcy/internal/store"
	"github.com/witseko/agentcy/internal/wire"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"
)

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
	if _, err := handler.Member(context.Background(), &wire.ClaimTask{SubmissionID: "claim-1", Workspace: testWorkspace, Token: workerToken, TaskID: int64Ptr(taskID)}, time.Unix(startUnix+3, 0)); err != nil {
		t.Fatalf("claim task: %v", err)
	}

	// A brand-new Registry opens the store at the current version.
	db, err := sql.Open("sqlite", filepath.Join(dataDir, store.StoresDirectory, testWorkspace+".sqlite3"))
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
