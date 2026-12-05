package main

// This file draws the workplace list: one entry per store of the core, so the human can open
// the UI from any folder, see every project folder with chats, and switch to one of them.

import (
	"fmt"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// workplaceEntrySize is the rows one workplace takes in the sidebar: name, chat count and
// activity, folder, and a blank separator.
const workplaceEntrySize = 4

// workplacesState holds the workplace list that replaces the chat list on the home screen.
type workplacesState struct {
	open     bool
	items    []Workplace
	selected int
	loaded   bool
	// openWhenEmpty opens the list once if the first chat list of the start folder is empty.
	openWhenEmpty bool
}

// workplacesMsg carries the answer of a store list request.
type workplacesMsg struct {
	list WorkplaceList
	err  error
}

// showingWorkplaces reports whether the sidebar shows the workplace list.
func (m model) showingWorkplaces() bool {
	return m.workplaces.open && m.screen == screenHome
}

// loadWorkplaces asks the core for its stores.
func (m model) loadWorkplaces() tea.Cmd {
	client := m.client
	return func() tea.Msg {
		list, err := client.Stores()
		return workplacesMsg{list: list, err: err}
	}
}

// openWorkplaces shows the workplace list on the home screen and reloads it.
func (m model) openWorkplaces() (tea.Model, tea.Cmd) {
	if m.screen == screenChat {
		m.chat.input.Blur()
	}
	m.screen = screenHome
	m.workplaces.open = true
	return m, m.loadWorkplaces()
}

// onWorkplaces replaces the workplace list. The first answer selects the workplace of the
// current folder; later answers keep the selection on the same store.
func (m model) onWorkplaces(msg workplacesMsg) model {
	if msg.err != nil {
		return m.fail(msg.err)
	}
	target := m.directory
	if item, found := m.selectedWorkplace(); found && m.workplaces.loaded {
		target = item.Directory
	}
	m.workplaces.items = msg.list.Stores
	m.workplaces.loaded = true
	m.workplaces.selected = min(max(m.workplaces.selected, 0), max(len(m.workplaces.items)-1, 0))
	for index, item := range m.workplaces.items {
		if item.Directory != "" && item.Directory == target {
			m.workplaces.selected = index
			break
		}
	}
	return m.succeed()
}

// selectedWorkplace returns the selected workplace, or false when the list is empty.
func (m model) selectedWorkplace() (Workplace, bool) {
	if m.workplaces.selected < 0 || m.workplaces.selected >= len(m.workplaces.items) {
		return Workplace{}, false
	}
	return m.workplaces.items[m.workplaces.selected], true
}

// workplacesKey handles a key while the workplace list shows.
func (m model) workplacesKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		m.workplaces.selected = max(m.workplaces.selected-1, 0)
	case "down", "j":
		m.workplaces.selected = min(m.workplaces.selected+1, max(len(m.workplaces.items)-1, 0))
	case "enter":
		return m.enterSelectedWorkplace(false)
	case "n":
		return m.enterSelectedWorkplace(true)
	case "w", "esc":
		m.workplaces.open = false
		return m, m.loadList()
	case "c":
		return m.openCores()
	case "r":
		return m.inform("Refreshing."), tea.Batch(m.loadWorkplaces(), m.loadInfo())
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

// enterSelectedWorkplace shows the chats of the selected workplace and, with newChat, opens
// the new chat form in its folder.
func (m model) enterSelectedWorkplace(newChat bool) (tea.Model, tea.Cmd) {
	item, found := m.selectedWorkplace()
	if !found {
		return m, nil
	}
	if item.Directory == "" {
		return m.showError("This workplace has no project folder."), nil
	}
	if info, err := os.Stat(item.Directory); err != nil || !info.IsDir() {
		return m.showError("Folder " + item.Directory + " no longer exists. Press f in the chat list to see its chats among all folders."), nil
	}
	m.directory = item.Directory
	m.allFolders = false
	m.workplaces.open = false
	m.list = listState{}
	if !newChat {
		return m.inform("Showing chats in " + folderLabel(item.Directory, m.home, 60) + "."), m.loadList()
	}
	next, command := m.openForm()
	return next, tea.Batch(command, m.loadList())
}

// workplaceAt returns the workplace drawn at a sidebar body row.
func (m model) workplaceAt(row int, height int) (int, bool) {
	first := m.firstVisibleWorkplace(height)
	if row < 2 {
		return 0, false
	}
	offset := row - 2
	if offset%workplaceEntrySize == workplaceEntrySize-1 {
		return 0, false
	}
	index := first + offset/workplaceEntrySize
	if index >= len(m.workplaces.items) || offset/workplaceEntrySize >= m.visibleWorkplaces(height) {
		return 0, false
	}
	return index, true
}

// clickWorkplace selects the clicked workplace and shows its chats.
func (m model) clickWorkplace(row int, height int) (tea.Model, tea.Cmd) {
	index, found := m.workplaceAt(row, height)
	if !found {
		return m, nil
	}
	m.workplaces.selected = index
	return m.enterSelectedWorkplace(false)
}

// visibleWorkplaces returns how many workplaces fit under the two header rows and above the
// bottom row.
func (m model) visibleWorkplaces(height int) int {
	return max((height-3)/workplaceEntrySize, 1)
}

// firstVisibleWorkplace returns the first workplace drawn, scrolled so the selection shows.
func (m model) firstVisibleWorkplace(height int) int {
	return max(m.workplaces.selected-m.visibleWorkplaces(height)+1, 0)
}

// workplacesSidebarView draws the workplace list in the sidebar.
func (m model) workplacesSidebarView(width int, height int) []string {
	title := "WORKPLACES"
	if m.workplaces.loaded {
		title = fmt.Sprintf("WORKPLACES (%d)", len(m.workplaces.items))
	}
	lines := []string{" " + headStyle.Render(title), ""}
	switch {
	case !m.workplaces.loaded:
		lines = append(lines, " "+dimStyle.Render("Loading."))
	case len(m.workplaces.items) == 0:
		lines = append(lines, " "+dimStyle.Render("No workplaces yet."))
	}
	now := m.now()
	first := m.firstVisibleWorkplace(height)
	last := min(first+m.visibleWorkplaces(height), len(m.workplaces.items))
	for index := first; index < last; index++ {
		item := m.workplaces.items[index]
		name := filepath.Base(item.Directory)
		if item.Directory == "" {
			name = item.Key
		}
		chats := "chats"
		if item.Conversations == 1 {
			chats = "chat"
		}
		rows := []string{
			ansi.Truncate(cleanLine(name), width-2, "…"),
			dimStyle.Render(fmt.Sprintf("%d %s · %s", item.Conversations, chats, age(item.LastActivity, now))),
			dimStyle.Render(folderLabel(item.Directory, m.home, width-2)),
		}
		drawRow := func(row string) string { return " " + row }
		switch {
		case index == m.workplaces.selected:
			drawRow = func(row string) string { return fill(accentStyle.Render("▎")+row, width, colorSelect) }
		case m.hover == fmt.Sprintf("workplace:%d", index):
			drawRow = func(row string) string { return fill(dimStyle.Render("▎")+row, width, colorBand) }
		}
		rows[0] = brightStyle.Render(rows[0])
		for _, row := range rows {
			lines = append(lines, drawRow(row))
		}
		lines = append(lines, "")
	}
	for len(lines) < height-1 {
		lines = append(lines, "")
	}
	return append(lines[:max(height-1, 0)], " "+dimStyle.Render("⏎ open · n new chat"))
}

// workplacesHomeView fills the center while the workplace list shows.
func (m model) workplacesHomeView(height int) []string {
	lines := make([]string, max(height/3, 1))
	if m.workplaces.loaded && len(m.workplaces.items) == 0 {
		return append(lines,
			"  "+brightStyle.Render("No workplaces yet."),
			"",
			"  "+dimStyle.Render("A workplace appears when a chat starts its first conversation in a project folder."))
	}
	return append(lines,
		"  "+brightStyle.Render("Choose a workplace."),
		"",
		"  "+accentStyle.Render("↑ ↓")+dimStyle.Render(" choose   ")+accentStyle.Render("⏎")+dimStyle.Render(" show its chats   ")+
			accentStyle.Render("n")+dimStyle.Render(" new chat in it   ")+accentStyle.Render("w")+dimStyle.Render(" back"))
}

// workplacesHelp returns the key hints for the bottom bar while the workplace list shows.
func (m model) workplacesHelp() []hint {
	return []hint{{"↑↓", "choose"}, {"⏎", "open"}, {"n", "new chat"}, {"w", "chats"}, {"c", "cores"},
		{"ctrl+o", m.mouseHint()}, {"q", "quit"}}
}
