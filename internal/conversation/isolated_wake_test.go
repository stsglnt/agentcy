package conversation

import (
	"context"
	"database/sql"
	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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

	for _, kind := range kinds {
		for _, author := range authors {
			for _, recipient := range recipients {
				shape := wakeCase{kind: kind, author: author, recipient: recipient, isolatedBroadcast: isBroadcastTestCase(kind, author, recipient)}
				message := f.insertRaw(room, ids, shape, startUnix)
				for _, reader := range readers {
					filter := newReaderFilter(f.member(tokens[reader]), message.ID-1, true)
					if got, want := filter.Wakes(message), f.pageWakes(tokens[reader], message.ID-1); got != want {
						t.Errorf("isolated %s reading %+v after prev: filter %v, read %v", reader, shape, got, want)
					}
					past := newReaderFilter(f.member(tokens[reader]), message.ID, true)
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
				shape := wakeCase{kind: kind, author: author, recipient: recipient, isolatedBroadcast: isBroadcastTestCase(kind, author, recipient)}
				message := fresh.insertRaw(freshRoom, fresh.participantIDs(freshRoom), shape, startUnix)
				filter := newReaderFilter(fresh.member(workerToken), 0, true)
				if got, want := filter.Wakes(message), fresh.pageWakes(workerToken, 0); got != want {
					t.Errorf("isolated Worker A reading %+v from cursor 0: filter %v, read %v", shape, got, want)
				}
			}
		}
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

// isBroadcastTestCase gives synthetic messages the audience that their writers would assign.
func isBroadcastTestCase(kind, author, recipient string) bool {
	return recipient == "" && (kind == kindTask || kind == eventKind) &&
		(author == "Lead" || author == "CoLead" || author == "Human")
}
