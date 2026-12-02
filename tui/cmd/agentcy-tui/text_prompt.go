package main

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// promptKind names the request a text prompt dialog sends on enter.
type promptKind int

const (
	// promptNone means no text prompt dialog is open.
	promptNone promptKind = iota
	// promptRename renames the conversation in textPrompt.target.
	promptRename
	// promptRepoGroup sets or clears the repository group of the checkout.
	promptRepoGroup
)

// textPrompt is a dialog over the screen with a description and one text field, such as
// the rename dialog or the repository group editor.
type textPrompt struct {
	kind promptKind
	// target is the conversation a rename prompt renames.
	target      string
	title       string
	description string
	// label is the field name drawn before the text field.
	label string
	// boxHint and barHint describe the enter key in the dialog and in the key bar.
	boxHint string
	barHint string
	input   textinput.Model
}

// isOpen reports whether the text prompt dialog shows.
func (prompt textPrompt) isOpen() bool {
	return prompt.kind != promptNone
}

// newPromptInput returns a text field for a prompt dialog filled with value.
func newPromptInput(placeholder string, charLimit int, value string) textinput.Model {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = placeholder
	input.CharLimit = charLimit
	input.SetValue(cleanLine(value))
	input.CursorEnd()
	return input
}

// openPrompt shows a text prompt dialog and gives its text field the keys.
func (m model) openPrompt(prompt textPrompt) (tea.Model, tea.Cmd) {
	m.prompt = prompt
	m.resizeInputs()
	if m.chat.id != "" {
		m.chat.input.Blur()
	}
	return m, m.prompt.input.Focus()
}

// closePrompt dismisses the text prompt dialog and returns keys to the screen under it.
func (m model) closePrompt() (tea.Model, tea.Cmd) {
	m.prompt = textPrompt{}
	if m.screen == screenChat {
		return m.setChatFocus(m.chat.focus)
	}
	return m, nil
}

// promptKey handles a key while the text prompt dialog shows: esc cancels, enter sends the
// request and other keys edit the text field.
func (m model) promptKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return m.closePrompt()
	case "enter":
		return m.submitPrompt()
	}
	var command tea.Cmd
	m.prompt.input, command = m.prompt.input.Update(msg)
	return m, command
}

// submitPrompt closes the dialog and sends the request of its kind with the trimmed text.
func (m model) submitPrompt() (tea.Model, tea.Cmd) {
	prompt := m.prompt
	value := strings.TrimSpace(prompt.input.Value())
	next, focus := m.closePrompt()
	m = next.(model)
	var request tea.Cmd
	switch prompt.kind {
	case promptRename:
		m, request = m.sendRename(prompt.target, value)
	case promptRepoGroup:
		m, request = m.sendRepoGroup(value)
	}
	return m, tea.Batch(focus, request)
}

// promptHelp returns the key bar hints of the text prompt dialog.
func (m model) promptHelp() []hint {
	return []hint{{"⏎", m.prompt.barHint}, {"esc", "cancel"}}
}

// promptInputWidth returns the text field width that fits the dialog after its label.
func (m model) promptInputWidth() int {
	return max(popupWidth(m.width, popupMaxWidth)-4-len(m.prompt.label+" ")-1, 10)
}

// drawPrompt places the text prompt dialog in the middle of the body.
func (m model) drawPrompt(body []string) []string {
	width := popupWidth(m.width, popupMaxWidth)
	var lines []string
	for _, line := range wrapLines(m.prompt.description, width-4, "") {
		lines = append(lines, textStyle.Render(line))
	}
	lines = append(lines, "", dimStyle.Render(m.prompt.label+" ")+m.prompt.input.View())
	lines = append(lines, "", keyHints("⏎", m.prompt.boxHint, "esc", "cancel"))
	box := framedBox(" "+m.prompt.title+" ", accentStyle, lines, width)
	row := max((len(body)-len(box))/2, 0)
	return overlay(body, box, row, max((m.width-width)/2, 0), m.width)
}
