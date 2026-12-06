package main

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// maxGoalLength is the core's limit for a goal text, in characters.
const maxGoalLength = 2000

// goalStates lists the goal states in the order the tab key cycles through them.
var goalStates = []string{goalActive, goalMet, goalDropped}

// goalDialog is the goal dialog over the chat screen, if open. Member is empty for the team
// goal. HadGoal says whether a goal exists now, so an empty text has something to clear.
type goalDialog struct {
	open         bool
	conversation string
	member       string
	hadGoal      bool
	state        string
	input        textinput.Model
}

// goalSetMsg reports the result of a goal request. Cleared says the request removed the goal.
type goalSetMsg struct {
	member  string
	cleared bool
	err     error
}

// currentGoal returns the text and state of the team goal, or of a member's goal when member
// is not empty. The text is empty when there is no goal.
func (m model) currentGoal(member string) (string, string) {
	if member == "" {
		status := m.chat.view.Status
		return status.Goal, status.GoalState
	}
	entry := m.chat.view.Status.Members[member]
	return entry.Goal, entry.GoalState
}

// startGoal opens the goal dialog for the team goal (member "") or a member's goal, with the
// current text and state filled in.
func (m model) startGoal(member string) (tea.Model, tea.Cmd) {
	if !m.chat.loaded || m.chat.id == "" {
		return m, nil
	}
	if !m.chat.view.Status.Open {
		return m.showError("This chat is closed. Reopen it to change goals."), nil
	}
	if member != "" {
		entry, found := m.chat.view.Status.Members[member]
		switch {
		case !found:
			return m.inform("Select a member in the team panel first."), nil
		case entry.Role == "human":
			return m.showError("A goal cannot be set for the human."), nil
		case entry.State == "retired":
			return m.showError(cleanLine(member) + " is archived and cannot have a goal."), nil
		}
	}
	text, state := m.currentGoal(member)
	if state == "" {
		state = goalActive
	}
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "The outcome to reach"
	input.CharLimit = maxGoalLength
	input.SetValue(cleanLine(text))
	input.CursorEnd()
	m.goal = goalDialog{
		open: true, conversation: m.chat.id, member: member, hadGoal: text != "", state: state, input: input,
	}
	m.resizeInputs()
	m.chat.input.Blur()
	return m, m.goal.input.Focus()
}

// startSelectedGoal opens the goal dialog for the member selected in the team panel.
func (m model) startSelectedGoal() (tea.Model, tea.Cmd) {
	name := m.selectedMember()
	if name == "" {
		return m.inform("Select a member in the team panel first."), nil
	}
	return m.startGoal(name)
}

// closeGoal dismisses the goal dialog and returns keys to the chat under it.
func (m model) closeGoal() (tea.Model, tea.Cmd) {
	m.goal = goalDialog{}
	return m.setChatFocus(m.chat.focus)
}

// goalKey handles a key while the goal dialog shows. Tab cycles the state. Enter saves the
// text, and an empty text clears the goal.
func (m model) goalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return m.closeGoal()
	case "tab":
		m.goal.state = nextGoalState(m.goal.state)
		return m, nil
	case "enter":
		return m.saveGoal()
	}
	var command tea.Cmd
	m.goal.input, command = m.goal.input.Update(msg)
	return m, command
}

// nextGoalState returns the state after state in the cycle active, met, dropped.
func nextGoalState(state string) string {
	for index, candidate := range goalStates {
		if candidate == state {
			return goalStates[(index+1)%len(goalStates)]
		}
	}
	return goalActive
}

// saveGoal sends the dialog's text and state to the core, or clears the goal when the text
// is empty. An empty text with no goal to clear only closes the dialog.
func (m model) saveGoal() (tea.Model, tea.Cmd) {
	dialog := m.goal
	text := strings.TrimSpace(dialog.input.Value())
	if text == "" && !dialog.hadGoal {
		return m.closeGoal()
	}
	request := SetGoalRequest{Directory: m.directory, Conversation: dialog.conversation, Text: text}
	if dialog.member != "" {
		member := dialog.member
		request.Member = &member
	}
	if text != "" {
		state := dialog.state
		request.State = &state
	}
	client := m.client
	next, focus := m.closeGoal()
	return next.(model).inform("Saving the goal."), tea.Batch(focus, func() tea.Msg {
		_, err := client.SetGoal(request)
		return goalSetMsg{member: dialog.member, cleared: text == "", err: err}
	})
}

// onGoalSet confirms the change and refreshes the chat so the header and team panel show it.
func (m model) onGoalSet(msg goalSetMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		return m.fail(msg.err), nil
	}
	notice := "Goal saved."
	if msg.cleared {
		notice = "Goal cleared."
	}
	m, poll := m.refreshChat()
	return m.showSuccess(notice), poll
}

// goalStateBadge draws a goal's state: active in the accent color, met in green, dropped dim.
func goalStateBadge(state string) string {
	switch state {
	case goalMet:
		return okStyle.Render("met")
	case goalDropped:
		return dimStyle.Render("dropped")
	}
	return accentStyle.Render("active")
}

// goalHeaderLine draws the team goal row of the chat header: a label, the state and the
// text, cut to width columns. It returns "" when the team has no goal.
func goalHeaderLine(text string, state string, width int) string {
	if text == "" {
		return ""
	}
	prefix := " " + dimStyle.Render("Goal") + " " + goalStateBadge(state) + "  "
	room := max(width-ansi.StringWidth(prefix), 1)
	return prefix + textStyle.Render(ansi.Truncate(cleanLine(text), room, "…"))
}

// goalMemberLine draws a member's goal row for the team panel, cut to width columns. It
// returns "" when the member has no goal.
func goalMemberLine(text string, state string, width int) string {
	if text == "" {
		return ""
	}
	prefix := dimStyle.Render("goal") + " " + goalStateBadge(state) + " "
	room := max(width-ansi.StringWidth(prefix), 1)
	return prefix + textStyle.Render(ansi.Truncate(cleanLine(text), room, "…"))
}

// goalDialogTitle names whose goal the dialog edits.
func (m model) goalDialogTitle() string {
	if m.goal.member == "" {
		return " Team goal "
	}
	return " Goal of " + cleanLine(m.goal.member) + " "
}

// drawGoal places the goal dialog in the middle of the body.
func (m model) drawGoal(body []string) []string {
	width := popupWidth(m.width, popupMaxWidth)
	description := "A goal states an outcome that outlasts a task. Leave the text empty to clear it."
	var lines []string
	for _, line := range wrapLines(description, width-4, "") {
		lines = append(lines, textStyle.Render(line))
	}
	lines = append(lines, "", dimStyle.Render("Goal  ")+m.goal.input.View())
	var states []string
	for _, state := range goalStates {
		label := " " + state + " "
		if state == m.goal.state {
			label = buttonStyle.Render(label)
		} else {
			label = dimStyle.Render(label)
		}
		states = append(states, label)
	}
	lines = append(lines, dimStyle.Render("State ")+strings.Join(states, " "))
	lines = append(lines, "", keyHints("⏎", "save", "tab", "state", "esc", "cancel"))
	box := framedBox(m.goalDialogTitle(), accentStyle, lines, width)
	row := max((len(body)-len(box))/2, 0)
	return overlay(body, box, row, max((m.width-width)/2, 0), m.width)
}
