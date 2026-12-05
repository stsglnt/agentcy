package approval

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCardStartsInertAndFinalUpdateSurvivesSlackFailure(t *testing.T) {
	rig := newRig(t, time.Minute)
	rig.slack.mutex.Lock()
	rig.slack.failUpdate = errors.New("Slack unavailable")
	rig.slack.mutex.Unlock()

	hook := rig.startHook(ProviderClaude, "session", "make test", true)
	waitFor(t, "placeholder", func() bool { return len(rig.slack.posted()) == 1 })
	card := rig.slack.posted()[0]
	if got := rig.slack.text(card); strings.Contains(got, ActionAllowOnce) || strings.Contains(got, "make test") {
		t.Fatalf("placeholder exposed controls or command: %s", got)
	}
	rig.slack.mutex.Lock()
	rig.slack.failUpdate = nil
	rig.slack.mutex.Unlock()
	rig.card(1)

	rig.slack.mutex.Lock()
	rig.slack.failUpdate = errors.New("Slack unavailable")
	rig.slack.mutex.Unlock()
	rig.click(card, ActionDeny)
	if reply := hook.reply(t); reply.Decision != DecisionDeny {
		t.Fatalf("got %+v, want deny", reply)
	}
	hook.waitDone(t)
	cards, err := rig.store.CardsToSync(rig.ctx)
	if err != nil || len(cards) != 1 || cards[0].State != StateDenied {
		t.Fatalf("final card was not durably queued: %+v, %v", cards, err)
	}

	rig.slack.mutex.Lock()
	rig.slack.failUpdate = nil
	rig.slack.mutex.Unlock()
	rig.waitCardText(card, "hook wrote Deny")
	if strings.Contains(rig.slack.text(card), ActionAllowOnce) {
		t.Fatal("resynchronized card still displays buttons")
	}
}

func TestDeliveryReceiptRecoversAfterTemporaryWriteFailure(t *testing.T) {
	rig := newRig(t, time.Minute)
	_, err := rig.store.db.ExecContext(rig.ctx, `
		CREATE TRIGGER receipt_unavailable BEFORE UPDATE OF delivery ON approval_request
		WHEN NEW.delivery = 'delivered'
		BEGIN SELECT RAISE(FAIL, 'test write failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	hook := rig.startHook(ProviderClaude, "session", "make test", true)
	card := rig.card(1)
	rig.click(card, ActionAllowOnce)
	if reply := hook.reply(t); reply.Decision != DecisionAllow {
		t.Fatalf("got %+v, want allow", reply)
	}
	hook.waitDone(t)
	if got := rig.record(card).Delivery; got != DeliverySent {
		t.Fatalf("delivery before recovery = %q", got)
	}
	if _, err := rig.store.db.ExecContext(rig.ctx, "DROP TRIGGER receipt_unavailable"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "recovered receipt", func() bool { return rig.record(card).Delivery == DeliveryDelivered })
}

func TestSocketLossReleasesHookAndPreventsNewCards(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderCodex, "session", "make test", true)
	card := rig.card(1)
	rig.disconnect()
	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("disconnected hook got %+v", reply)
	}
	hook.waitDone(t)
	if got := rig.record(card).State; got != StateInterrupted {
		t.Fatalf("disconnected request state = %s", got)
	}

	next := rig.startHook(ProviderCodex, "next", "make test", true)
	if reply := next.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("new hook got %+v with no Slack connection", reply)
	}
	if len(rig.slack.posted()) != 1 {
		t.Fatal("unreachable Slack connection offered a new card")
	}
}

func TestClaimFailureReturnsRetryableError(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderClaude, "session", "make test", true)
	card := rig.card(1)
	_, err := rig.store.db.ExecContext(rig.ctx, `
		CREATE TRIGGER claim_unavailable BEFORE UPDATE OF decided_at ON approval_request
		BEGIN SELECT RAISE(FAIL, 'test write failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	ref := rig.slack.ref(t, card)
	if err := rig.clickAs(testApp, testTeam, testUser, testChannel, card, ActionDeny, ref); err == nil {
		t.Fatal("claim failure was acknowledged")
	}
	if !hook.pending() {
		t.Fatal("failed claim answered the hook")
	}
	if _, err := rig.store.db.ExecContext(rig.ctx, "DROP TRIGGER claim_unavailable"); err != nil {
		t.Fatal(err)
	}
	rig.click(card, ActionDeny)
	if reply := hook.reply(t); reply.Decision != DecisionDeny {
		t.Fatalf("retried click got %+v", reply)
	}
}

func TestFailedPublicationClearsRetainedCommand(t *testing.T) {
	rig := newRig(t, time.Minute)
	rig.slack.failPost = errors.New("Slack unavailable")
	hook := rig.startHook(ProviderClaude, "session", "make test", true)
	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("failed publication got %+v", reply)
	}
	waitFor(t, "command cleanup", func() bool {
		records, err := rig.store.Recent(context.Background(), 1)
		return err == nil && len(records) == 1 &&
			records[0].State == StateNotSent && records[0].Action.Command == ""
	})
}
