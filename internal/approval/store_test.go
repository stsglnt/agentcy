package approval

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRestartEndsRequestsLeftOpen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), DatabaseFile)
	store, err := OpenStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	insert := func(id string) {
		record := Record{ID: id, Ref: "ref-" + id, Action: Action{Provider: ProviderClaude, SessionID: "s", Cwd: "/p", Command: "ls"},
			Project: "/p", Host: "h", ActionDigest: "d", CreatedAt: now, DeadlineAt: now.Add(time.Minute)}
		if err := store.Insert(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	insert("waiting")
	insert("sent")
	insert("claimed")
	insert("done")
	clicker := Clicker{testApp, testTeam, testUser}
	for _, id := range []string{"sent", "claimed", "done"} {
		if won, err := store.Claim(ctx, id, StateAllowed, clicker, now); !won || err != nil {
			t.Fatalf("claim %s: %v %v", id, won, err)
		}
	}
	store.SetDelivery(ctx, "sent", DeliverySent)
	store.SetDelivery(ctx, "done", DeliveryDelivered)
	store.Close()

	reopened, err := OpenStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	changed, err := reopened.Unfinished(ctx)
	if err != nil || len(changed) != 3 {
		t.Fatalf("changed %v, %v; want three requests", changed, err)
	}
	for _, id := range changed {
		if err := reopened.RecoverOrphan(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][2]string{
		"waiting": {StateInterrupted, DeliveryNone},
		"sent":    {StateAllowed, DeliveryUnknown},
		"claimed": {StateAllowed, DeliveryNotDelivered},
		"done":    {StateAllowed, DeliveryDelivered},
	}
	for id, expected := range want {
		record, err := reopened.Get(ctx, id)
		if err != nil || record.State != expected[0] || record.Delivery != expected[1] {
			t.Fatalf("%s is %s/%s (%v), want %s/%s", id, record.State, record.Delivery, err, expected[0], expected[1])
		}
	}
	// A request that left pending can never be claimed again.
	if won, _ := reopened.Claim(ctx, "waiting", StateAllowed, clicker, now); won {
		t.Fatal("an interrupted request was claimed after restart")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database mode %v, want 0600", info.Mode().Perm())
	}
}

func TestClaimRefusesAfterTheDeadline(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(ctx, filepath.Join(t.TempDir(), DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	record := Record{ID: "r", Ref: "ref", Action: Action{Provider: ProviderCodex, SessionID: "s", Cwd: "/p", Command: "ls"},
		Project: "/p", Host: "h", ActionDigest: "d", CreatedAt: now, DeadlineAt: now.Add(time.Second)}
	if err := store.Insert(ctx, record); err != nil {
		t.Fatal(err)
	}
	if won, _ := store.Claim(ctx, "r", StateAllowed, Clicker{}, now.Add(2*time.Second)); won {
		t.Fatal("claimed after the deadline")
	}
}

func TestClaimChecksDatabaseTimeAfterWaitingForConnection(t *testing.T) {
	ctx := t.Context()
	store, err := OpenStore(ctx, filepath.Join(t.TempDir(), DatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now()
	record := Record{ID: "queued", Ref: "queued", CreatedAt: now, DeadlineAt: now.Add(100 * time.Millisecond)}
	if err := store.Insert(ctx, record); err != nil {
		t.Fatal(err)
	}
	connection, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	claimed := make(chan bool, 1)
	go func() {
		won, err := store.Claim(ctx, record.ID, StateAllowed, Clicker{}, now)
		if err != nil {
			t.Error(err)
		}
		claimed <- won
	}()
	time.Sleep(time.Until(record.DeadlineAt) + 10*time.Millisecond)
	connection.Close()
	if <-claimed {
		t.Fatal("a queued claim committed after expiry using its old timestamp")
	}
}

func TestCardSyncSurvivesRestartAndKeepsNewerStateQueued(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), DatabaseFile)
	store, err := OpenStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	record := Record{ID: "card", Ref: "card", CreatedAt: now, DeadlineAt: now.Add(time.Minute),
		Action: Action{Command: "make test"}}
	if err := store.Insert(ctx, record); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCard(ctx, record.ID, testChannel, "1.1"); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Get(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.End(ctx, record.ID, StateInterrupted); err != nil {
		t.Fatal(err)
	}
	if err := store.CardSynced(ctx, pending); err != nil {
		t.Fatal(err)
	}
	store.Close()

	reopened, err := OpenStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.ForgetClosedCommands(ctx, record.DeadlineAt); err != nil {
		t.Fatal(err)
	}
	cards, err := reopened.CardsToSync(ctx)
	if err != nil || len(cards) != 1 || cards[0].State != StateInterrupted || cards[0].Action.Command != "" {
		t.Fatalf("after restart got %+v, %v", cards, err)
	}
}
