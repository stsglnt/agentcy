package shim

import (
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/progress"
	"github.com/witseko/agentcy/internal/wire"
)

// parse decodes a JSON text for a test.
func parse(t *testing.T, text string) wire.Value {
	t.Helper()
	value, err := wire.Parse([]byte(text))
	if err != nil {
		t.Fatalf("parse %s: %v", text, err)
	}
	return value
}

// finish runs finishWait for a page and status after priorWaits quiet waits.
func finish(t *testing.T, state *listenState, page, status string, priorWaits, unreadOther int) wire.Value {
	t.Helper()
	statusValue := parse(t, status)
	if priorWaits > 0 {
		state.silentWaits["digest"] = priorWaits
	}
	return finishWait(parse(t, page), progress.StatusFromValue(statusValue), statusValue, state, "digest", unreadOther)
}

// nextOf returns the guidance of a finished page.
func nextOf(page wire.Value) string {
	next, _ := page.Get("next")
	return next.StringOf()
}

// guide runs guidance for a status without a participant field, like server.guidance.
func guide(t *testing.T, status, me string, hasMessages bool, waits int) string {
	t.Helper()
	return guidance(waitContext{status: progress.StatusFromValue(parse(t, status)), me: me, hasMessages: hasMessages, silentWaits: waits})
}

func TestGuidanceFollowsMemberProgress(t *testing.T) {
	cases := []struct {
		caller, peerState string
		hasMessages       bool
		waits             int
		expected          string
	}{
		{"lead", "invited", true, 8, "Handle these messages"},
		{"lead", "done", false, 1, "All other members are done. Stop listening"},
		{"lead", "replied", false, 1, "Still working: Peer. To keep listening"},
		{"lead", "blocked", false, 1, "tell your user who is blocked: Peer"},
		{"lead", "joined", false, 79, "Still working: Peer. To keep listening"},
		{"co-lead", "joined", false, 80, "Stop listening and tell your user"},
		{"lead", "invited", false, 1, "join codes are unused: Peer"},
		{"worker", "joined", false, 3, "You have not posted your part"},
		{"worker", "replied", false, 3, "No new messages. To keep listening"},
		{"worker", "replied", false, 79, "No new messages. To keep listening"},
		{"worker", "replied", false, 80, "Stop listening and tell your user"},
		{"worker", "done", false, 3, "Stop listening and tell your user"},
	}
	for _, test := range cases {
		status := `{"open": true, "members": {"Me": {"role": "` + test.caller + `", "state": "` + test.peerState +
			`"}, "Peer": {"role": "worker", "state": "` + test.peerState + `"}}}`
		if got := guide(t, status, "Me", test.hasMessages, test.waits); !strings.Contains(got, test.expected) {
			t.Errorf("%+v: next = %q", test, got)
		}
	}
}

func TestLeadReportsEndedFreshWorkerAndTracksAvailablePeer(t *testing.T) {
	for _, launchState := range []string{"failed", "cancelled", "timed_out", "finished", "unknown"} {
		status := `{"open": true, "participant": "Lead", "members": {"Lead": {"role": "lead", "state": "replied"},
			"Fresh": {"role": "worker", "state": "replied", "launch_state": "` + launchState + `", "open_tasks": [{"id": 17}]},
			"Peer": {"role": "worker", "state": "joined"},
			"Done": {"role": "worker", "state": "done", "launch_state": "finished"}}}`
		mixed := finish(t, newListenState(true), `{"messages": []}`, status, 0, 0)
		if waiting, _ := mixed.Get("waiting_on"); waiting.Compact() != `["Peer"]` {
			t.Errorf("%s: waiting_on = %s", launchState, waiting.Compact())
		}
		next := nextOf(mixed)
		for _, want := range []string{"Fresh (fresh run " + launchState + ")", "#17 for Fresh", "keep listening"} {
			if !strings.Contains(next, want) {
				t.Errorf("%s: next %q lacks %q", launchState, next, want)
			}
		}
		if strings.Contains(next, "Done (fresh run") {
			t.Errorf("%s: next names the finished run", launchState)
		}
	}
}

func TestLeadWaitsForStartingFreshWorkerWhenAManualTaskCannotStart(t *testing.T) {
	status := `{"open": true, "participant": "Lead", "members": {"Lead": {"role": "lead", "state": "replied"},
		"Manual": {"role": "worker", "state": "invited", "open_tasks": [{"id": 8}]},
		"Fresh": {"role": "worker", "state": "invited", "launch_state": "starting"}}}`
	page := finish(t, newListenState(true), `{"messages": []}`, status, 0, 0)
	waiting, _ := page.Get("waiting_on")
	if waiting.Compact() != `["Fresh"]` || !strings.Contains(nextOf(page), "#8 for Manual (invitation unused)") {
		t.Errorf("waiting_on %s, next %q", waiting.Compact(), nextOf(page))
	}
}

func TestRetiredMemberGetsStopGuidance(t *testing.T) {
	status := `{"open": true, "participant": "Worker", "members": {"Lead": {"role": "lead", "state": "replied"},
		"Worker": {"role": "worker", "state": "retired"}}}`
	page := finish(t, newListenState(true), `{"messages": [], "retired": true}`, status, 2, 0)
	if nextOf(page) != nextAfterRetire || page.Has("team") {
		t.Errorf("page %s", page.Compact())
	}
	leadStatus := strings.Replace(status, `"participant": "Worker"`, `"participant": "Lead"`, 1)
	leadPage := finish(t, newListenState(true), `{"messages": []}`, leadStatus, 0, 0)
	if leadPage.Has("waiting_on") || !strings.Contains(nextOf(leadPage), "All other members are done") {
		t.Errorf("lead page %s", leadPage.Compact())
	}
}

func TestLeadWaitsForOpenInviteJoiners(t *testing.T) {
	status := `{"open": true, "open_invite": true, "participant": "Lead", "members": {"Lead": {"role": "lead", "state": "replied"}}}`
	first := finish(t, newListenState(true), `{"messages": []}`, status, 0, 0)
	if !strings.Contains(nextOf(first), "Waiting for teammates to join via the open invite") {
		t.Errorf("first next %q", nextOf(first))
	}
	final := finish(t, newListenState(true), `{"messages": []}`, status, leadIdleWaits-1, 0)
	if !strings.Contains(nextOf(final), "No teammates have joined yet via the open invite") {
		t.Errorf("final next %q", nextOf(final))
	}
}

func TestLeadCheckinNamesStaleWorkerAndWorkerSeesPeerBlockers(t *testing.T) {
	leadStatus := `{"open": true, "participant": "Lead", "members": {"Lead": {"role": "lead", "state": "replied"},
		"Slow": {"role": "worker", "state": "replied", "idle_seconds": 150, "open_tasks": [{"id": 7}]}}}`
	page := finish(t, newListenState(true), `{"messages": []}`, leadStatus, leadCheckinWaits-1, 0)
	if want := "Slow has been quiet for 150s on #7 — check in with to='Slow'"; !strings.Contains(nextOf(page), want) {
		t.Errorf("next %q", nextOf(page))
	}
	workerStatus := `{"open": true, "participant": "Helper", "members": {"Lead": {"role": "lead", "state": "done"},
		"Helper": {"role": "worker", "state": "done"},
		"Stuck": {"role": "worker", "state": "blocked", "open_tasks": [{"id": 9, "blocked": true}]}}}`
	done := finish(t, newListenState(true), `{"messages": []}`, workerStatus, 0, 2)
	unread, _ := done.Get("unread_other_messages")
	blockers, _ := done.Get("peer_blockers")
	if unread.Compact() != "2" || blockers.Compact() != `[{"name":"Stuck","tasks":[9]}]` || !strings.Contains(nextOf(done), "Stop listening") {
		t.Errorf("done page %s", done.Compact())
	}
	active := finish(t, newListenState(true), `{"messages": []}`, strings.Replace(workerStatus, `"lead", "state": "done"`, `"lead", "state": "replied"`, 1), 3, 0)
	if !strings.Contains(nextOf(active), "Stuck is blocked") {
		t.Errorf("active next %q", nextOf(active))
	}
}

func TestLeadKeepsListeningWhileTaskOwnerWorks(t *testing.T) {
	status := `{"open": true, "members": {"Lead": {"role": "lead", "state": "replied"},
		"Peer": {"role": "worker", "state": "replied", "open_tasks": [{"id": 4}]}}}`
	if got := guide(t, status, "Lead", false, 79); !strings.Contains(got, "To keep listening") {
		t.Errorf("79 waits: %q", got)
	}
	if got := guide(t, status, "Lead", false, 80); !strings.Contains(got, "Stop listening") {
		t.Errorf("80 waits: %q", got)
	}
}

func TestSilentWaitsOmitUnchangedTeam(t *testing.T) {
	status := `{"open": true, "participant": "Lead", "members": {"Lead": {"role": "lead", "state": "replied"},
		"W": {"role": "worker", "state": "replied", "idle_seconds": 3}}, "token_balance": {"balanced": true}}`
	state := newListenState(true)
	first := finish(t, state, `{"messages": []}`, status, 0, 0)
	second := finish(t, state, `{"messages": []}`, strings.Replace(status, `"idle_seconds": 3`, `"idle_seconds": 9`, 1), 0, 0)
	if !first.Has("team") || !second.Has("team_unchanged") || second.Has("team") || second.Has("token_balance") {
		t.Errorf("first %s\nsecond %s", first.Compact(), second.Compact())
	}
	fresh := newListenState(false)
	finish(t, fresh, `{"messages": []}`, status, 0, 0)
	if again := finish(t, fresh, `{"messages": []}`, status, 0, 0); !again.Has("team") {
		t.Error("the fresh worker omitted the team")
	}
}

func TestIncomingActionHints(t *testing.T) {
	messages := parse(t, `[{"id": 3, "label": "Lead", "kind": "task", "to": "Alpha", "due_minutes": 30, "body": "Add jitter to backoff\nDetails"},
		{"id": 4, "label": "Alpha", "kind": "handoff", "to": "Bravo", "reply_to": 3},
		{"id": 5, "label": "Lead", "kind": "question", "to": "Alpha"}]`).Items
	if got := incomingActionHint(messages[:1], "c0ffee", "Alpha", "worker"); !strings.Contains(got, "New task #3 assigned to you, due in 30 minutes") {
		t.Errorf("task hint %q", got)
	}
	if got := incomingActionHint(messages[:1], "c0ffee", "Alpha", "worker"); !strings.HasSuffix(got, `set its title to "[ffee] Alpha (worker) - Add jitter to backoff".`) {
		t.Errorf("task hint does not rename the session after the task: %q", got)
	}
	if got := incomingActionHint(messages, "c0ffee", "Bravo", "worker"); got != "Handoff #4 offered to you for task #3. Reply with reply_to=4 using kind='accept' or kind='decline'." {
		t.Errorf("handoff hint %q", got)
	}
	if got := incomingActionHint(messages, "c0ffee", "Alpha", "worker"); !strings.HasPrefix(got, "Direct question #5 from Lead") {
		t.Errorf("question hint %q", got)
	}
}

// A waiting read titles the session after a new task with the conversation ID that the
// core sends in the private _conversation field, and hides that field from the agent.
func TestTaskHintUsesConversationIDFromPage(t *testing.T) {
	status := `{"open": true, "participant": "Alpha", "members": {"Lead": {"role": "lead", "state": "replied"},
		"Alpha": {"role": "worker", "state": "replied"}}}`
	page := `{"messages": [{"id": 3, "label": "Lead", "kind": "task", "to": "Alpha", "body": "Add jitter"}],
		"wake": true, "_conversation": "c0ffee"}`
	finished := finish(t, newListenState(true), page, status, 0, 0)
	if finished.Has("_conversation") {
		t.Errorf("the page shows the private conversation field: %s", finished.Compact())
	}
	if got := nextOf(finished); !strings.Contains(got, `set its title to "[ffee] Alpha (worker) - Add jitter".`) {
		t.Errorf("next = %q", got)
	}
}

// contextUsage is the usage entry of a status member with a context fill, or "" for a
// negative fill, which leaves usage out.
func contextUsage(fill int) string {
	if fill < 0 {
		return ""
	}
	return `, "usage": {"conversation_tokens": 1, "context_percent": ` + wire.IntValue(int64(fill)).Compact() + `}`
}

// contextStatus is an open status of the caller in which Lead and W report the given
// context fills.
func contextStatus(caller string, leadFill, workerFill int) string {
	return `{"open": true, "participant": "` + caller + `", "members": {` +
		`"Lead": {"role": "lead", "state": "replied"` + contextUsage(leadFill) + `},` +
		`"W": {"role": "worker", "state": "replied"` + contextUsage(workerFill) + `}}}`
}

// A member's own context note comes once when its fill enters the 50 and the 75 band,
// stays quiet inside a band and after a drop to a lower band, and comes again after the
// fill fell below 50 or became unknown.
func TestOwnContextNoteComesOncePerBand(t *testing.T) {
	half := " Your context is 55% full. Give file reading, searches and test runs to subagents and keep only their conclusions."
	full := " Your context is 80% full. Post or replace your checkpoint note now (kind='note' with checkpoint=true), then compact your chat or hand off your open task."
	steps := []struct {
		fill       int
		wantSuffix string
	}{
		{40, ""}, {55, half}, {60, ""}, {80, full}, {90, ""}, {60, ""}, {80, ""}, {30, ""}, {55, half},
		{-1, ""}, {55, half},
	}
	state := newListenState(false)
	for index, step := range steps {
		page := finish(t, state, `{"messages": []}`, contextStatus("W", -1, step.fill), 0, 0)
		next := nextOf(page)
		noted := strings.Contains(next, "Your context is")
		if step.wantSuffix == "" && noted || step.wantSuffix != "" && !strings.HasSuffix(next, step.wantSuffix) {
			t.Errorf("step %d (%d%%): next = %q", index, step.fill, next)
		}
		if percent, found := page.Get("context_percent"); step.fill >= 0 && percent.Compact() != wire.IntValue(int64(step.fill)).Compact() || step.fill < 0 && found {
			t.Errorf("step %d: context_percent = %s", index, percent.Compact())
		}
	}
	if page := finish(t, state, `{"messages": []}`, contextStatus("W", -1, -1), 0, 0); page.Has("context_percent") {
		t.Errorf("unknown fill shows context_percent: %s", page.Compact())
	}
}

// A lead's guidance names a member once when its fill enters the 75 band, never at 50,
// and again after the member's fill fell below 50 or became unknown (a reinvite clears
// it). The team snapshot carries the fill.
func TestLeadContextNoteNamesAFullMemberOncePerBand(t *testing.T) {
	note := " W is at 78% context: ask for a checkpoint, then ask your user to reinvite it or reassign its task."
	steps := []struct {
		fill int
		want bool
	}{
		{55, false}, {78, true}, {78, false}, {20, false}, {78, true}, {-1, false}, {78, true},
	}
	state := newListenState(true)
	for index, step := range steps {
		page := finish(t, state, `{"messages": []}`, contextStatus("Lead", -1, step.fill), 0, 0)
		next := nextOf(page)
		if strings.Contains(next, "context") != step.want || step.want && !strings.HasSuffix(next, note) {
			t.Errorf("step %d (%d%%): next = %q", index, step.fill, next)
		}
		team, _ := page.Get("team")
		if step.fill >= 0 && !page.Has("team_unchanged") && field(team, "W", "usage", "context_percent").Compact() != wire.IntValue(int64(step.fill)).Compact() {
			t.Errorf("step %d: team = %s", index, team.Compact())
		}
	}
	// The lead's own note and the member note are separate.
	page := finish(t, newListenState(true), `{"messages": []}`, contextStatus("Lead", 76, 90), 0, 0)
	if next := nextOf(page); !strings.Contains(next, " Your context is 76% full. Post or replace") || !strings.HasSuffix(next, " W is at 90% context: ask for a checkpoint, then ask your user to reinvite it or reassign its task.") {
		t.Errorf("lead with both notes: %q", next)
	}
}

// field reads a nested value of a result.
func field(value wire.Value, keys ...string) wire.Value {
	for _, key := range keys {
		value, _ = value.Get(key)
	}
	return value
}

func TestPausedConversationTellsEveryMemberToStop(t *testing.T) {
	status := `{"open": true, "paused": true, "paused_at": 1700000000, "participant": "Lead", "members": {"Lead": {"role": "lead", "state": "replied"},
		"Worker": {"role": "worker", "state": "joined", "open_tasks": [{"id": 4}]}}}`
	page := finish(t, newListenState(true), `{"messages": [], "paused": true}`, status, 3, 0)
	if nextOf(page) != nextWhilePaused || page.Has("team") || page.Has("waiting_on") {
		t.Errorf("lead page %s", page.Compact())
	}
	workerStatus := strings.Replace(status, `"participant": "Lead"`, `"participant": "Worker"`, 1)
	if next := nextOf(finish(t, newListenState(true), `{"messages": [], "paused": true}`, workerStatus, 0, 0)); next != nextWhilePaused {
		t.Errorf("worker next = %q", next)
	}
}

func TestPauseThatTheWaitingPageMissedNeedsAFreshPage(t *testing.T) {
	status := progress.StatusFromValue(parse(t, `{"open": true, "paused": true, "participant": "Lead", "members": {"Lead": {"role": "lead"}}}`))
	if !needsFreshPage(parse(t, `{"messages": []}`), status) {
		t.Error("a page without paused did not ask for a fresh page")
	}
	if needsFreshPage(parse(t, `{"messages": [], "paused": true}`), status) {
		t.Error("a paused page asked for another page")
	}
}
