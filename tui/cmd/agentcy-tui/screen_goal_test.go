package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// goalChatModel opens the test chat with a team goal and a met goal on the joined reviewer.
func goalChatModel(t *testing.T, fake *fakeOperator) model {
	t.Helper()
	m := sized(chatModel(t, fake), 140, 30)
	fake.view.Status.Goal, fake.view.Status.GoalState = "Ship the retry fix", "active"
	reviewer := fake.view.Status.Members["Reviewer"]
	reviewer.State, reviewer.Goal, reviewer.GoalState = "joined", "Review every change", "met"
	fake.view.Status.Members["Reviewer"] = reviewer
	m, command := m.refreshChat()
	return drive(t, m, command)
}

func TestHeaderAndTeamPanelShowTheGoals(t *testing.T) {
	m := goalChatModel(t, &fakeOperator{})

	view := ansi.Strip(m.View().Content)

	for _, want := range []string{"Goal active  Ship the retry fix", "goal met Review every change"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

func TestHeaderShowsNoGoalRowWithoutATeamGoal(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 140, 30)

	if view := ansi.Strip(m.View().Content); strings.Contains(view, "Goal ") {
		t.Fatalf("view shows a goal row without a goal:\n%s", view)
	}
}

func TestGoalMessagesGetAGoalTag(t *testing.T) {
	message := TranscriptMessage{ID: 3, Label: "Human", Body: "active: Ship the retry fix", Kind: "goal"}

	lines := singleMessageLines(message, map[string]MemberStatus{"Human": {Role: "human"}}, taskNumbers{}, 80, 0)

	if text := ansi.Strip(strings.Join(lines, "\n")); !strings.Contains(text, "GOAL") ||
		!strings.Contains(text, "active: Ship the retry fix") {
		t.Fatalf("goal message renders as %q", text)
	}
}

func TestTeamGoalKeyEditsTextAndStateAndSends(t *testing.T) {
	fake := &fakeOperator{}
	m := goalChatModel(t, fake)

	m, _ = press(t, m, "tab")
	m, _ = press(t, m, "G")
	if !m.goal.open || m.goal.member != "" || m.goal.input.Value() != "Ship the retry fix" || m.goal.state != goalActive {
		t.Fatalf("dialog = %+v", m.goal)
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "Team goal") {
		t.Fatalf("the goal dialog is not drawn:\n%s", view)
	}
	// Typing goes to the field, so g and G do not reopen anything.
	m = typeText(t, m, " now")
	m, _ = press(t, m, "tab")
	m, command := press(t, m, "enter")
	m = drive(t, m, command)

	if len(fake.goals) != 1 {
		t.Fatalf("goals = %+v", fake.goals)
	}
	got := fake.goals[0]
	if got.Member != nil || got.Text != "Ship the retry fix now" || got.State == nil || *got.State != goalMet ||
		got.Conversation != testConversation || got.Directory != "/work" {
		t.Fatalf("request = %+v", got)
	}
	if m.goal.open || !strings.Contains(m.popup.text, "Goal saved") {
		t.Fatalf("open %v, popup %q", m.goal.open, m.popup.text)
	}
}

func TestMemberGoalKeyUsesTheSelectedMember(t *testing.T) {
	fake := &fakeOperator{}
	m := goalChatModel(t, fake)

	m, _ = press(t, m, "tab")
	m, _ = press(t, m, "down")
	m, _ = press(t, m, "g")
	if !m.goal.open || m.goal.member != "Reviewer" || m.goal.state != goalMet || m.goal.input.Value() != "Review every change" {
		t.Fatalf("dialog = %+v", m.goal)
	}
	m, _ = press(t, m, "tab")
	m, command := press(t, m, "enter")
	m = drive(t, m, command)

	got := fake.goals[0]
	if got.Member == nil || *got.Member != "Reviewer" || got.State == nil || *got.State != goalDropped {
		t.Fatalf("request = %+v", got)
	}
}

func TestEmptyGoalTextClearsAndEscCancels(t *testing.T) {
	fake := &fakeOperator{}
	m := goalChatModel(t, fake)
	m, _ = press(t, m, "tab")

	m, _ = press(t, m, "G")
	m = typeText(t, m, "x")
	m, _ = press(t, m, "esc")
	if m.goal.open || len(fake.goals) != 0 {
		t.Fatalf("esc left the dialog open %v or sent %+v", m.goal.open, fake.goals)
	}

	m, _ = press(t, m, "G")
	m.goal.input.SetValue("  ")
	m, command := press(t, m, "enter")
	m = drive(t, m, command)
	if len(fake.goals) != 1 || fake.goals[0].Text != "" || fake.goals[0].State != nil {
		t.Fatalf("goals = %+v, want one clear without a state", fake.goals)
	}
	if !strings.Contains(m.popup.text, "cleared") {
		t.Fatalf("popup = %q", m.popup.text)
	}
}

func TestGoalErrorShowsInAPopup(t *testing.T) {
	fake := &fakeOperator{goalErr: errors.New("Only a lead, co-lead or the human can set goals")}
	m := goalChatModel(t, fake)
	m, _ = press(t, m, "tab")

	m, _ = press(t, m, "G")
	m, command := press(t, m, "enter")
	m = drive(t, m, command)

	if m.popup.kind != popupError || !strings.Contains(m.popup.text, "can set goals") {
		t.Fatalf("popup = %+v", m.popup)
	}
}

func TestGoalCannotBeSetForTheHumanOrInAClosedChat(t *testing.T) {
	fake := &fakeOperator{}
	m := goalChatModel(t, fake)

	next, _ := m.startGoal("Human")
	if next.(model).goal.open || next.(model).popup.kind != popupError {
		t.Fatal("the human got a goal dialog")
	}

	m.chat.view.Status.Open = false
	next, _ = m.startGoal("")
	if next.(model).goal.open || next.(model).popup.kind != popupError {
		t.Fatal("a closed chat got a goal dialog")
	}
}
