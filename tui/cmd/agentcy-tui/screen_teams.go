package main

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// teamsState is the window over the new chat form that applies, saves and deletes saved
// teams. The book stays after the window closes, so the form heading can mark the default.
type teamsState struct {
	open     bool
	book     *teamBook
	selected int
	// naming shows the name field that saves the form rows as a team.
	naming bool
	name   textinput.Model
	// confirming asks the user to confirm the delete of the selected team.
	confirming bool
}

// openTeams reads the saved teams again, because the file is hand-editable, and opens the
// window with the applied team selected. A file that does not load keeps the window closed,
// so a save cannot replace the user's hand edits.
func (m model) openTeams() (tea.Model, tea.Cmd) {
	book, err := m.teams.load()
	if err != nil {
		return m.showError("Saved teams not loaded: " + err.Error()), nil
	}
	selected := max(slices.Index(teamNames(book), m.form.team), 0)
	m.teamsWindow = teamsState{open: true, book: book, selected: selected}
	return m, nil
}

// closeTeams dismisses the window and returns the keys to the form.
func (m model) closeTeams() (tea.Model, tea.Cmd) {
	m.teamsWindow = teamsState{book: m.teamsWindow.book}
	return m, m.form.setFocus(m.form.focus)
}

// selectedTeam returns the name of the selected team, if there is one.
func (m model) selectedTeam() (string, bool) {
	names := teamNames(m.teamsWindow.book)
	if m.teamsWindow.selected < 0 || m.teamsWindow.selected >= len(names) {
		return "", false
	}
	return names[m.teamsWindow.selected], true
}

// teamsKey handles a key while the teams window shows.
func (m model) teamsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.teamsWindow.naming {
		return m.teamsNameKey(msg)
	}
	if m.teamsWindow.confirming {
		return m.teamsConfirmKey(msg)
	}
	switch msg.String() {
	case "esc":
		return m.closeTeams()
	case "up":
		m.teamsWindow.selected = max(m.teamsWindow.selected-1, 0)
	case "down":
		m.teamsWindow.selected = min(m.teamsWindow.selected+1, max(len(m.teamsWindow.book.Teams)-1, 0))
	case "enter":
		return m.applySelectedTeam()
	case "s":
		return m.startTeamName()
	case "d":
		return m.toggleDefaultTeam(), nil
	case "x":
		if _, found := m.selectedTeam(); found {
			m.teamsWindow.confirming = true
		}
	}
	return m, nil
}

// teamsNameKey handles a key while the name field shows: enter saves, esc goes back to the
// list, and every other key edits the name.
func (m model) teamsNameKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.teamsWindow.naming = false
		return m, nil
	case "enter":
		return m.saveFormAsTeam(strings.TrimSpace(m.teamsWindow.name.Value())), nil
	}
	var command tea.Cmd
	m.teamsWindow.name, command = m.teamsWindow.name.Update(msg)
	return m, command
}

// teamsConfirmKey deletes the selected team on enter and cancels on esc.
func (m model) teamsConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.teamsWindow.confirming = false
	case "enter":
		m.teamsWindow.confirming = false
		return m.deleteSelectedTeam(), nil
	}
	return m, nil
}

// applySelectedTeam fills the form with the selected team, keeps the brief and the
// toggles, and closes the window.
func (m model) applySelectedTeam() (tea.Model, tea.Cmd) {
	name, found := m.selectedTeam()
	if !found {
		return m, nil
	}
	missing := m.form.applyTeam(name, m.teamsWindow.book.Teams[name], m.plugins, m.width, m.height)
	m.form.focus = min(m.form.focus, m.form.fieldCount()-1)
	next, command := m.closeTeams()
	m = next.(model)
	if len(missing) > 0 {
		m = m.inform(missingPluginNotice(missing))
	}
	return m, command
}

// startTeamName opens the name field, filled with the applied team's name so enter
// replaces that team.
func (m model) startTeamName() (tea.Model, tea.Cmd) {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "Team name"
	input.CharLimit = maxNameLength
	input.SetValue(m.form.team)
	input.CursorEnd()
	m.teamsWindow.name = input
	m.teamsWindow.naming = true
	m.resizeInputs()
	return m, m.teamsWindow.name.Focus()
}

// formTeam returns the form rows as a saved team. A row that still waits for a plugin
// that is not configured keeps that plugin, so a save does not drop it.
func (f formState) formTeam(plugins []string) savedTeam {
	team := savedTeam{Lead: strings.TrimSpace(f.leadName.Value()), Workers: []savedWorker{}}
	for _, row := range f.workers {
		plugin := sourceName(row.source, plugins)
		if row.wantPlugin != "" {
			plugin = row.wantPlugin
		}
		team.Workers = append(team.Workers, savedWorker{Name: strings.TrimSpace(row.name.Value()), Plugin: plugin})
	}
	return team
}

// saveFormAsTeam saves the form rows under name, replacing a team of that name. The first
// saved team becomes the default.
func (m model) saveFormAsTeam(name string) model {
	if !validName(name) {
		return m.showError(fmt.Sprintf("Not saved: a team name has 1 to %d characters.", maxNameLength))
	}
	team := m.form.formTeam(m.plugins)
	names := []string{team.Lead}
	for _, worker := range team.Workers {
		names = append(names, worker.Name)
	}
	if err := checkNames(names); err != nil {
		return m.showError("Not saved: " + err.Error())
	}
	book := cloneBook(m.teamsWindow.book)
	if _, replaces := book.Teams[name]; !replaces && len(book.Teams) >= maxTeams {
		return m.showError(fmt.Sprintf("Not saved: at most %d teams.", maxTeams))
	}
	if len(book.Teams) == 0 {
		book.Default = name
	}
	book.Teams[name] = team
	m, saved := m.storeBook(book)
	if !saved {
		return m
	}
	m.form.team = name
	m.teamsWindow.naming = false
	m.teamsWindow.selected = slices.Index(teamNames(book), name)
	return m.inform("Team " + name + " saved.")
}

// toggleDefaultTeam makes the selected team the default, or clears the default when the
// selected team already is.
func (m model) toggleDefaultTeam() model {
	name, found := m.selectedTeam()
	if !found {
		return m
	}
	book := cloneBook(m.teamsWindow.book)
	book.Default = name
	if m.teamsWindow.book.Default == name {
		book.Default = ""
	}
	m, _ = m.storeBook(book)
	return m
}

// deleteSelectedTeam removes the selected team from the file. A deleted default leaves no
// default.
func (m model) deleteSelectedTeam() model {
	name, found := m.selectedTeam()
	if !found {
		return m
	}
	book := cloneBook(m.teamsWindow.book)
	delete(book.Teams, name)
	if book.Default == name {
		book.Default = ""
	}
	m, saved := m.storeBook(book)
	if !saved {
		return m
	}
	if m.form.team == name {
		m.form.team = ""
	}
	m.teamsWindow.selected = min(m.teamsWindow.selected, max(len(book.Teams)-1, 0))
	return m.inform("Team " + name + " deleted.")
}

// storeBook writes the whole book and keeps it as the window's book. On failure it shows
// the error and keeps the old book.
func (m model) storeBook(book *teamBook) (model, bool) {
	if err := m.teams.save(book); err != nil {
		return m.showError("Teams not saved: " + err.Error()), false
	}
	m.teamsWindow.book = book
	return m, true
}

// missingPluginNotice says which workers join by pasted prompt because their plugin is
// not configured.
func missingPluginNotice(missing []string) string {
	return "Plugin not configured, so these workers join by pasted prompt: " + strings.Join(missing, ", ") + "."
}

// teamsHelp lists the keys of the teams window.
func (m model) teamsHelp() []hint {
	switch {
	case m.teamsWindow.naming:
		return []hint{{"⏎", "save"}, {"esc", "back"}}
	case m.teamsWindow.confirming:
		return []hint{{"⏎", "delete team"}, {"esc", "cancel"}}
	}
	return []hint{{"↑↓", "choose"}, {"⏎", "apply"}, {"s", "save form"}, {"d", "default"}, {"x", "delete"}, {"esc", "close"}}
}

// teamsLines draws the content of the teams window: one row per team, then the name field
// or the delete confirmation, then the keys.
func (m model) teamsLines(width int) []string {
	book := m.teamsWindow.book
	names := teamNames(book)
	var lines []string
	if len(names) == 0 {
		lines = append(lines, dimStyle.Render("No saved teams. Press s to save the form rows as a team."))
	}
	for index, name := range names {
		lines = append(lines, m.teamRow(index, name, book))
	}
	if m.teamsWindow.naming {
		lines = append(lines, "", dimStyle.Render("Name ")+m.teamsWindow.name.View())
	}
	if name, found := m.selectedTeam(); found && m.teamsWindow.confirming {
		lines = append(lines, "", warnStyle.Render("Delete "+cleanLine(name)+"?"))
		for _, line := range wrapLines("The team leaves teams.json. Chats stay as they are.", width-4, "") {
			lines = append(lines, textStyle.Render(line))
		}
	}
	return append(lines, "", keyHints(hintPairs(m.teamsHelp())...))
}

// teamRow draws one saved team: its name, its size and a default mark. The name comes from
// a hand-editable file, so it is cleaned before it reaches the terminal.
func (m model) teamRow(index int, name string, book *teamBook) string {
	text := textStyle.Render(cleanLine(name)) +
		dimStyle.Render(fmt.Sprintf(" · lead and %d worker(s)", len(book.Teams[name].Workers)))
	if name == book.Default {
		text += accentStyle.Render(" (default)")
	}
	if index == m.teamsWindow.selected {
		return accentStyle.Render("▎") + text
	}
	return " " + text
}

// teamsLayout returns the teams window box and its top row and left column in the body.
func (m model) teamsLayout(bodyHeight int) ([]string, int, int, int) {
	width := popupWidth(m.width, popupMaxWidth)
	box := framedBox(" Saved teams ", accentStyle, m.teamsLines(width), width)
	return box, max((bodyHeight-len(box))/2, 0), max((m.width-width)/2, 0), width
}

// drawTeams places the teams window in the middle of the body.
func (m model) drawTeams(body []string) []string {
	box, row, col, _ := m.teamsLayout(len(body))
	return overlay(body, box, row, col, m.width)
}

// clickTeams selects the team row under a click inside the window. The rows start after
// the top border and the blank line under it.
func (m model) clickTeams(x int, row int, bodyHeight int) (tea.Model, tea.Cmd) {
	if m.teamsWindow.naming || m.teamsWindow.confirming {
		return m, nil
	}
	box, top, left, width := m.teamsLayout(bodyHeight)
	if x < left || x >= left+width || row < top || row >= top+len(box) {
		return m, nil
	}
	if index := row - top - 2; index >= 0 && index < len(m.teamsWindow.book.Teams) {
		m.teamsWindow.selected = index
	}
	return m, nil
}
