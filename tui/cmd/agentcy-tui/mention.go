package main

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// mentionGap separates the names in the suggestion line.
const mentionGap = "  "

// mentionState holds the user's choice among the @Name suggestions of the message line.
type mentionState struct {
	// selected is the index of the highlighted suggestion.
	selected int
	// dismissed hides the suggestions until the message line changes.
	dismissed bool
}

// mentionPrefix finds the @Name being typed before the cursor. It returns the rune index
// after the @ and the name typed so far. Like parsePost, it accepts the @ only at the
// start of the line, after an optional ?.
func mentionPrefix(value string, cursor int) (int, string, bool) {
	runes := []rune(value)
	cursor = min(max(cursor, 0), len(runes))
	start := skipSpaces(runes, 0)
	if start < len(runes) && runes[start] == '?' {
		start = skipSpaces(runes, start+1)
	}
	if start >= cursor || runes[start] != '@' {
		return 0, "", false
	}
	return start + 1, string(runes[start+1 : cursor]), true
}

// skipSpaces returns the index of the first rune at or after start that is not a space.
func skipSpaces(runes []rune, start int) int {
	for start < len(runes) && runes[start] == ' ' {
		start++
	}
	return start
}

// mentionCandidates returns the active members whose names start with the @Name being
// typed, in team order. It returns nothing when the suggestions do not apply.
func (m model) mentionCandidates() []string {
	chat := m.chat
	if chat.mention.dismissed || chat.focus != focusInput || chat.tab != tabChat || !chat.view.Status.Open {
		return nil
	}
	_, typed, found := mentionPrefix(chat.input.Value(), chat.input.Position())
	if !found {
		return nil
	}
	members := chat.view.Status.Members
	active, _ := partitionMembers(members)
	// A name followed by a space is finished, also when a longer name starts the same way.
	finished, hasSpace := strings.CutSuffix(typed, " ")
	var candidates []string
	for _, name := range active {
		if members[name].Role == "human" {
			continue
		}
		if hasSpace && foldName(name) == foldName(finished) {
			return nil
		}
		if strings.HasPrefix(foldName(name), foldName(typed)) {
			candidates = append(candidates, name)
		}
	}
	return candidates
}

// mentionKey handles a key while the @Name suggestions show. It reports false when the
// key is not for the suggestions.
func (m model) mentionKey(msg tea.KeyPressMsg) (model, bool) {
	candidates := m.mentionCandidates()
	if len(candidates) == 0 {
		return m, false
	}
	selected := min(m.chat.mention.selected, len(candidates)-1)
	switch msg.String() {
	case "tab", "enter":
		return m.completeMention(candidates[selected]), true
	case "up":
		m.chat.mention.selected = (selected + len(candidates) - 1) % len(candidates)
	case "down":
		m.chat.mention.selected = (selected + 1) % len(candidates)
	case "esc":
		m.chat.mention.dismissed = true
	default:
		return m, false
	}
	return m, true
}

// completeMention replaces the @Name being typed with name and one space, and keeps the
// text after the cursor.
func (m model) completeMention(name string) model {
	runes := []rune(m.chat.input.Value())
	cursor := min(m.chat.input.Position(), len(runes))
	start, _, found := mentionPrefix(string(runes), cursor)
	if !found {
		return m
	}
	head := string(runes[:start]) + name + " "
	m.chat.input.SetValue(head + strings.TrimLeft(string(runes[cursor:]), " "))
	m.chat.input.SetCursor(len([]rune(head)))
	m.chat.mention = mentionState{}
	return m
}

// mentionLine draws the suggestions on one line and marks the selected one. It drops
// names from the left until the selected name fits in width.
func (m model) mentionLine(candidates []string, width int) string {
	selected := min(m.chat.mention.selected, len(candidates)-1)
	labels := make([]string, len(candidates))
	for index, name := range candidates {
		labels[index] = "@" + cleanLine(name)
	}
	first := 0
	for first < selected && ansi.StringWidth(strings.Join(labels[first:selected+1], mentionGap)) > width {
		first++
	}
	parts := make([]string, 0, len(labels)-first)
	for index := first; index < len(labels); index++ {
		style := dimStyle
		if index == selected {
			style = brightStyle
		}
		parts = append(parts, style.Render(labels[index]))
	}
	return fit(strings.Join(parts, mentionGap), width)
}
