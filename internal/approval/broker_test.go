package approval

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAllowOnceReachesOnlyTheHookOfItsCard(t *testing.T) {
	rig := newRig(t, time.Minute)
	first := rig.startHook(ProviderClaude, "session-a", "make test", true)
	firstCard := rig.card(1)
	second := rig.startHook(ProviderCodex, "session-b", "make test", true)
	secondCard := rig.card(2)

	rig.click(firstCard, ActionAllowOnce)
	if reply := first.reply(t); reply.Decision != DecisionAllow {
		t.Fatalf("first hook got %q, want allow", reply.Decision)
	}
	if !second.pending() {
		t.Fatal("the decision on one card settled the other card's request")
	}
	rig.click(secondCard, ActionDeny)
	if reply := second.reply(t); reply.Decision != DecisionDeny || reply.Message == "" {
		t.Fatalf("second hook got %+v, want deny with a message", reply)
	}
	first.waitDone(t)
	second.waitDone(t)
	rig.waitCardText(firstCard, "hook wrote Allow once")
	rig.waitCardText(secondCard, "hook wrote Deny")
	if record := rig.record(firstCard); record.State != StateAllowed || record.Delivery != DeliveryDelivered {
		t.Fatalf("first request %s/%s, want allowed/delivered", record.State, record.Delivery)
	}
	if record := rig.record(secondCard); record.State != StateDenied || record.Delivery != DeliveryDelivered {
		t.Fatalf("second request %s/%s, want denied/delivered", record.State, record.Delivery)
	}
}

func TestDuplicateAndCompetingClicksKeepTheFirstDecision(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderClaude, "session-a", "rm -f build.log", true)
	card := rig.card(1)
	ref := rig.slack.ref(t, card)

	rig.click(card, ActionDeny)
	for _, action := range []string{ActionAllowOnce, ActionDeny, ActionAllowOnce} {
		rig.clickAs(testApp, testTeam, testUser, testChannel, card, action, ref)
	}
	if reply := hook.reply(t); reply.Decision != DecisionDeny {
		t.Fatalf("hook got %q, want the first decision, deny", reply.Decision)
	}
	hook.waitDone(t)
	if record := rig.record(card); record.State != StateDenied {
		t.Fatalf("state %s, want denied", record.State)
	}
}

func TestClicksOutsideTheBindingChangeNothing(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderCodex, "session-a", "git push", true)
	card := rig.card(1)
	ref := rig.slack.ref(t, card)

	cases := []struct{ name, app, team, user, channel, ts, value string }{
		{"another person", testApp, testTeam, "U0SOMEBODY", testChannel, card, ref},
		{"another workspace", testApp, "T0ELSEWHER", testUser, testChannel, card, ref},
		{"another app", "A0OTHERAPP", testTeam, testUser, testChannel, card, ref},
		{"a copied card in another channel", testApp, testTeam, testUser, "C0PUBLIC01", card, ref},
		{"a copied card in another message", testApp, testTeam, testUser, testChannel, "1796470000.999999", ref},
		{"a guessed reference", testApp, testTeam, testUser, testChannel, card, "guess"},
	}
	for _, test := range cases {
		rig.clickAs(test.app, test.team, test.user, test.channel, test.ts, ActionAllowOnce, test.value)
		if !hook.pending() {
			t.Fatalf("a click from %s settled the request", test.name)
		}
	}
	if record := rig.record(card); record.State != StatePending {
		t.Fatalf("state %s after unauthorized clicks, want pending", record.State)
	}
	rig.click(card, ActionDeny)
	if reply := hook.reply(t); reply.Decision != DecisionDeny {
		t.Fatalf("hook got %q, want deny", reply.Decision)
	}
}

func TestDesktopAnswerFirstEndsTheRequest(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderClaude, "session-a", "make deploy", true)
	card := rig.card(1)
	ref := rig.slack.ref(t, card)

	// The desktop dialog was answered: the provider ends the hook process.
	hook.connection.Close()
	hook.waitDone(t)
	rig.waitCardText(card, "Resolved in Claude Desktop")

	rig.clickAs(testApp, testTeam, testUser, testChannel, card, ActionAllowOnce, ref)
	record := rig.record(card)
	if record.State != StateResolvedAtHost || record.Delivery != DeliveryNone {
		t.Fatalf("stale click changed the request to %s/%s", record.State, record.Delivery)
	}
	if strings.Contains(rig.slack.text(card), ActionAllowOnce) {
		t.Fatal("the final card still offers buttons")
	}
}

func TestExpiredRequestFallsBackToTheDesktopDialog(t *testing.T) {
	rig := newRig(t, time.Second)
	hook := rig.startHook(ProviderCodex, "session-a", "make test", true)
	card := rig.card(1)
	ref := rig.slack.ref(t, card)

	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("expired hook got %q, want none", reply.Decision)
	}
	hook.waitDone(t)
	rig.clickAs(testApp, testTeam, testUser, testChannel, card, ActionAllowOnce, ref)
	if record := rig.record(card); record.State != StateExpired {
		t.Fatalf("state %s after a late click, want expired", record.State)
	}
	rig.waitCardText(card, "Expired")
}

func TestLostAcknowledgementIsReportedAsUnknown(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderClaude, "session-a", "make test", false)
	card := rig.card(1)

	rig.click(card, ActionAllowOnce)
	if reply := hook.reply(t); reply.Decision != DecisionAllow {
		t.Fatalf("hook got %q, want allow", reply.Decision)
	}
	hook.connection.Close()
	hook.waitDone(t)
	rig.waitCardText(card, "Outcome unknown")
	if record := rig.record(card); record.Delivery != DeliveryUnknown {
		t.Fatalf("delivery %s, want unknown", record.Delivery)
	}
}

func TestAnswerInAppReleasesTheRequest(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderCodex, "session-a", "make test", true)
	card := rig.card(1)

	rig.click(card, ActionAnswerInApp)
	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("hook got %q, want none", reply.Decision)
	}
	rig.waitCardText(card, "Moved to Codex Desktop")
}

func TestSlackAndDesktopRacingProduceAtMostOneDecision(t *testing.T) {
	for range 50 {
		rig := newRig(t, time.Minute)
		hook := rig.startHook(ProviderClaude, "session-a", "make test", true)
		card := rig.card(1)
		ref := rig.slack.ref(t, card)
		var group sync.WaitGroup
		group.Add(2)
		go func() {
			defer group.Done()
			rig.clickAs(testApp, testTeam, testUser, testChannel, card, ActionAllowOnce, ref)
		}()
		go func() {
			defer group.Done()
			hook.connection.Close()
		}()
		group.Wait()
		hook.waitDone(t)
		allowed := 0
		if reply, open := <-hook.replies; open && reply.Decision == DecisionAllow {
			allowed++
		}
		record := rig.record(card)
		switch record.State {
		case StateResolvedAtHost:
			if allowed != 0 || record.Delivery != DeliveryNone {
				t.Fatalf("resolved at host but hook allowed=%d delivery=%s", allowed, record.Delivery)
			}
		case StateAllowed:
			if record.Delivery == DeliveryDelivered && allowed != 1 {
				t.Fatal("delivered without the hook reading the decision")
			}
			if record.Delivery == DeliveryNone || record.Delivery == DeliverySent {
				t.Fatalf("delivery %s left open", record.Delivery)
			}
		default:
			t.Fatalf("unexpected state %s", record.State)
		}
		rig.cancel()
	}
}

func TestPostToolEventCannotAttributeExecution(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderClaude, "session-a", "make test", true)
	card := rig.card(1)
	rig.click(card, ActionAllowOnce)
	hook.reply(t)
	hook.waitDone(t)

	post := rig.startHookMessage(HookMessage{
		Event: EventPostTool, Provider: ProviderClaude, DesktopHost: true,
		Input: hookInputJSON("PostToolUse", "session-a", rig.project, "make test"),
	}, false)
	if reply := post.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("post hook got %+v", reply)
	}
	rig.waitCardText(card, "app outcome is unknown")
}

func TestChangingGrantInvalidatesOpenAndFutureOffers(t *testing.T) {
	rig := newRig(t, time.Minute)
	config := rig.broker.config
	rig.broker.policy.CurrentConfig = func() (Config, error) { return config, nil }

	hook := rig.startHook(ProviderClaude, "session-a", "make test", true)
	card := rig.card(1)
	config.Slack.ApproverUserID = "U0REPLACED"
	rig.click(card, ActionAllowOnce)
	if record := rig.record(card); record.State != StatePending || !hook.pending() {
		t.Fatalf("superseded grant settled the hook: %+v", record)
	}

	config.Slack.ApproverUserID = testUser
	next := rig.startHook(ProviderClaude, "session-b", "make test", true)
	if reply := next.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("invalidated broker offered a decision: %+v", reply)
	}
	hook.connection.Close()
	hook.waitDone(t)
}

func TestBrokerRequiresVerifiedHostPolicy(t *testing.T) {
	rig := newRig(t, time.Minute)
	rig.broker.policy.VerifiedHost = nil
	hook := rig.startHook(ProviderClaude, "session-a", "make test", true)
	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("unverified host got %+v", reply)
	}
	if len(rig.slack.posted()) != 0 {
		t.Fatal("unverified host posted a card")
	}
}

func TestIneligibleRequestsStayInTheApp(t *testing.T) {
	rig := newRig(t, time.Minute)
	outside := t.TempDir()
	cases := map[string]HookMessage{
		"a CLI session": {Event: EventPermission, Provider: ProviderClaude, DesktopHost: false,
			Input: hookInputJSON("PermissionRequest", "s", rig.project, "ls")},
		"a folder outside the enrolled project": {Event: EventPermission, Provider: ProviderClaude, DesktopHost: true,
			Input: hookInputJSON("PermissionRequest", "s", outside, "ls")},
		"a hidden character": {Event: EventPermission, Provider: ProviderCodex, DesktopHost: true,
			Input: hookInputJSON("PermissionRequest", "s", rig.project, "echo safe‮; rm -rf x")},
		"an unknown provider": {Event: EventPermission, Provider: "other", DesktopHost: true,
			Input: hookInputJSON("PermissionRequest", "s", rig.project, "ls")},
	}
	for name, message := range cases {
		hook := rig.startHookMessage(message, true)
		if reply := hook.reply(t); reply.Decision != DecisionNone {
			t.Fatalf("%s got %q, want none", name, reply.Decision)
		}
	}
	if posted := rig.slack.posted(); len(posted) != 0 {
		t.Fatalf("posted %d cards for ineligible requests", len(posted))
	}
}

func TestUnsentCardLeavesTheRequestToTheApp(t *testing.T) {
	rig := newRig(t, time.Minute)
	rig.slack.failPost = errors.New("slack down")
	hook := rig.startHook(ProviderClaude, "session-a", "make test", true)
	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("hook got %q, want none", reply.Decision)
	}
	records, _ := rig.store.Recent(rig.ctx, 1)
	if len(records) != 1 || records[0].State != StateNotSent {
		t.Fatalf("records %+v, want one not_sent", records)
	}
}

func TestShutdownInterruptsWaitingHooks(t *testing.T) {
	rig := newRig(t, time.Minute)
	hook := rig.startHook(ProviderClaude, "session-a", "make test", true)
	card := rig.card(1)
	rig.cancel()
	if reply := hook.reply(t); reply.Decision != DecisionNone {
		t.Fatalf("hook got %q, want none", reply.Decision)
	}
	if record := rig.record(card); record.State != StateInterrupted {
		t.Fatalf("state %s, want interrupted", record.State)
	}
}
