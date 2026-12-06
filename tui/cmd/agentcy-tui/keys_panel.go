package main

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// keysPanelState is the window that lists every key hint of the screen it opened over, for
// a bottom bar too narrow to show them all.
type keysPanelState struct {
	open  bool
	hints []hint
}

// typing reports whether keys go to a text field, so a plain ? is text and not a command.
func (m model) typing() bool {
	switch {
	case m.teamsWindow.open:
		return m.teamsWindow.naming
	case m.rename.open, m.goal.open, m.screen == screenNew, m.screen == screenSearch:
		return true
	case m.screen == screenChat:
		if m.chat.closing {
			return true
		}
		return m.chat.focus == focusInput && m.chat.tab != tabTasks && !m.inviteWindow.open
	}
	return false
}

// keysPanelKey returns the key that opens the keys panel now: ? or, in a text field, f1.
func (m model) keysPanelKey() string {
	if m.typing() {
		return "f1"
	}
	return "?"
}

// opensKeysPanel reports whether a key press opens the keys panel.
func (m model) opensKeysPanel(msg tea.KeyPressMsg) bool {
	key := msg.String()
	return key == "f1" || (key == "?" && !m.typing())
}

// openKeysPanel shows every hint of the current bottom bar.
func (m model) openKeysPanel() model {
	m.keysPanel = keysPanelState{open: true, hints: m.currentHelp()}
	return m
}

// keysPanelInput closes the keys panel on esc, enter, q, ? or f1. Other keys are ignored.
func (m model) keysPanelInput(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "enter", "q", "?", "f1":
		m.keysPanel = keysPanelState{}
	}
	return m, nil
}

// keysPanelHelp returns the key hints of the keys panel.
func (m model) keysPanelHelp() []hint {
	return []hint{{"esc", "close"}}
}

// drawKeysPanel places the list of keys in the middle of the body, one key per line.
func (m model) drawKeysPanel(body []string) []string {
	keyWidth := 0
	for _, item := range m.keysPanel.hints {
		keyWidth = max(keyWidth, ansi.StringWidth(item.key))
	}
	var lines []string
	wanted := 0
	for _, item := range m.keysPanel.hints {
		gap := strings.Repeat(" ", keyWidth-ansi.StringWidth(item.key)+2)
		lines = append(lines, keyStyle.Render(item.key)+gap+textStyle.Render(item.action))
		wanted = max(wanted, keyWidth+2+ansi.StringWidth(item.action)+4)
	}
	width := popupWidth(m.width, wanted)
	// The frame takes four rows: the top and bottom edges and a blank row inside each.
	if limit := max(len(body)-4, 1); len(lines) > limit {
		lines = lines[:limit]
	}
	box := framedBox(" Keys ", accentStyle, lines, width)
	row := max((len(body)-len(box))/2, 0)
	return overlay(body, box, row, max((m.width-width)/2, 0), m.width)
}
