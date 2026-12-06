package main

// This file draws the workplace screen: one entry per store of the core, so the human can open
// the UI from any folder, see every project folder with chats, and switch to one of them.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// workplaceHeaderRows are the title, hint and rule rows above the workplaces.
	workplaceHeaderRows = 3
	// workplaceRows are the name, detail and folder rows of a workplace and the gap after it.
	workplaceRows = 4
	// oldCoreWorkplaces tells the human that the running core cannot list its stores.
	oldCoreWorkplaces = "The running core is too old to list workplaces. Stop it with c and run agentcy ui again."
	// workplacesKey opens the workplace screen from every screen, also while the human types.
	// It takes ctrl+w from the text fields, where alt+backspace still deletes a word.
	workplacesKey = "ctrl+w"
	// workplacesCrumb is the first part of the top bar breadcrumb. A click opens the screen.
	workplacesCrumb = "Workplaces"
)

// workplacesState holds the workplace screen.
type workplacesState struct {
	items    []Workplace
	selected int
	loaded   bool
	// returnTo is the screen that esc and w go back to.
	returnTo screen
	// openWhenEmpty opens the screen once if the first chat list of the start folder is empty.
	openWhenEmpty bool
}

// Messages of the workplace screen.
type (
	workplacesMsg struct {
		list WorkplaceList
		err  error
	}
	// workplaceCheckedMsg says whether the folder of a chosen workplace still exists.
	workplaceCheckedMsg struct {
		workplace Workplace
		newChat   bool
		err       error
	}
)

// loadWorkplaces asks the core for its stores.
func (m model) loadWorkplaces() tea.Cmd {
	client := m.client
	return func() tea.Msg {
		list, err := client.Stores()
		return workplacesMsg{list: list, err: err}
	}
}

// openWorkplaces shows the workplace screen and reloads it.
func (m model) openWorkplaces() (tea.Model, tea.Cmd) {
	if m.screen != screenWorkplaces {
		m.workplaces.returnTo = m.screen
	}
	m.workplaces.openWhenEmpty = false
	m.screen = screenWorkplaces
	m.chat.input.Blur()
	return m, m.loadWorkplaces()
}

// canOpenWorkplaces reports whether ctrl+w or the breadcrumb may leave the current screen
// for the workplace screen. The new chat form and the chat's dialogs keep the human in
// place, so leaving never drops a draft brief or skips a confirm.
func (m model) canOpenWorkplaces() bool {
	switch m.screen {
	case screenNew:
		return false
	case screenChat:
		return !m.chat.closing && m.chat.retiring == "" && !m.inviteWindow.open
	}
	return true
}

// closeWorkplaces goes back to the open chat or the chat list.
func (m model) closeWorkplaces() (tea.Model, tea.Cmd) {
	if m.workplaces.returnTo == screenChat && m.chat.id != "" {
		m.screen = screenChat
		var refresh tea.Cmd
		m, refresh = m.refreshChat()
		next, focusCmd := m.setChatFocus(m.chat.focus)
		return next, tea.Batch(focusCmd, refresh, m.loadList())
	}
	m.screen = screenHome
	return m, m.loadList()
}

// openWorkplacesWhenEmpty opens the workplace screen when the first chat list of the start
// folder arrives empty and the human has not moved on yet.
func (m model) openWorkplacesWhenEmpty(msg listMsg) (tea.Model, tea.Cmd) {
	if !m.workplaces.openWhenEmpty || msg.err != nil || msg.archived || msg.all || msg.directory != m.directory {
		return m, nil
	}
	m.workplaces.openWhenEmpty = false
	if m.screen != screenHome || len(msg.list.Conversations) > 0 {
		return m, nil
	}
	return m.openWorkplaces()
}

// onWorkplaces replaces the workplace list. The first answer selects the workplace of the
// current folder; later answers keep the selection on the same store.
func (m model) onWorkplaces(msg workplacesMsg) (tea.Model, tea.Cmd) {
	if m.screen != screenWorkplaces {
		return m, nil
	}
	if msg.err != nil {
		var coreErr *CoreError
		if errors.As(msg.err, &coreErr) && coreErr.Message == invalidArgumentsError {
			next, command := m.closeWorkplaces()
			return next.(model).inform(oldCoreWorkplaces), command
		}
		return m.fail(msg.err), nil
	}
	previous, hadSelection := m.selectedWorkplace()
	m.workplaces.items = msg.list.Stores
	m.workplaces.selected = clampIndex(m.workplaces.selected, len(m.workplaces.items))
	for index, item := range m.workplaces.items {
		sameStore := hadSelection && m.workplaces.loaded && item.Key == previous.Key
		startFolder := !m.workplaces.loaded && item.Directory != "" && item.Directory == m.directory
		if sameStore || startFolder {
			m.workplaces.selected = index
			break
		}
	}
	m.workplaces.loaded = true
	return m.succeed(), nil
}

// selectedWorkplace returns the selected workplace, or false when the list is empty.
func (m model) selectedWorkplace() (Workplace, bool) {
	if m.workplaces.selected < 0 || m.workplaces.selected >= len(m.workplaces.items) {
		return Workplace{}, false
	}
	return m.workplaces.items[m.workplaces.selected], true
}

// moveWorkplaceSelection moves the selection by step and stops at both ends.
func (m *model) moveWorkplaceSelection(step int) {
	m.workplaces.selected = clampIndex(m.workplaces.selected+step, len(m.workplaces.items))
}

// clampIndex keeps index within a list of count items, or at 0 for an empty list.
func clampIndex(index int, count int) int {
	return min(max(index, 0), max(count-1, 0))
}

// workplacesKey handles a key on the workplace screen.
func (m model) workplacesKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		m.moveWorkplaceSelection(-1)
	case "down", "j":
		m.moveWorkplaceSelection(1)
	case "enter":
		return m.chooseWorkplace(false)
	case "n":
		return m.chooseWorkplace(true)
	case "w", "esc", workplacesKey:
		return m.closeWorkplaces()
	case "c":
		return m.openCores()
	case "s":
		return m.openStation()
	case "r":
		return m.inform("Refreshing."), tea.Batch(m.loadWorkplaces(), m.loadInfo())
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

// chooseWorkplace checks that the selected workplace's folder exists before switching to it.
// The check runs as a command so a slow mount does not stall the UI.
func (m model) chooseWorkplace(newChat bool) (tea.Model, tea.Cmd) {
	item, found := m.selectedWorkplace()
	if !found {
		return m, nil
	}
	if item.Directory == "" {
		return m.showError("This workplace has no project folder."), nil
	}
	return m, func() tea.Msg {
		info, err := os.Stat(item.Directory)
		if err == nil && !info.IsDir() {
			err = errors.New("not a directory")
		}
		return workplaceCheckedMsg{workplace: item, newChat: newChat, err: err}
	}
}

// onWorkplaceChecked switches the UI to the checked workplace's folder. It drops what belongs
// to the previous folder: its chat list, the open chat and the last search. With newChat it
// opens the new chat form there.
func (m model) onWorkplaceChecked(msg workplaceCheckedMsg) (tea.Model, tea.Cmd) {
	if m.screen != screenWorkplaces {
		return m, nil
	}
	if msg.err != nil {
		return m.showError("Folder " + msg.workplace.Directory + " no longer exists. Press f in the chat list to see its chats among all folders."), nil
	}
	m.directory = msg.workplace.Directory
	m.allFolders = false
	m.list = listState{}
	m.chat = chatState{}
	m.search = newSearch()
	m.inviteWindow = inviteState{}
	m.screen = screenHome
	m.resizeInputs()
	if !msg.newChat {
		return m.inform("Showing chats in " + folderLabel(m.directory, m.home, 60) + "."), m.loadList()
	}
	next, command := m.openForm()
	return next, tea.Batch(command, m.loadList())
}

// visibleWorkplaces returns how many workplaces fit under the header.
func visibleWorkplaces(height int) int {
	return max((height-workplaceHeaderRows)/workplaceRows, 1)
}

// workplaceAt returns the workplace drawn at a center body row.
func (m model) workplaceAt(row int, height int) (int, bool) {
	if row < workplaceHeaderRows || (row-workplaceHeaderRows)%workplaceRows == workplaceRows-1 {
		return 0, false
	}
	rows := visibleWorkplaces(height)
	first := scrollFirst(len(m.workplaces.items), m.workplaces.selected, rows)
	offset := (row - workplaceHeaderRows) / workplaceRows
	if offset >= rows || first+offset >= len(m.workplaces.items) {
		return 0, false
	}
	return first + offset, true
}

// clickWorkplace selects the clicked workplace and switches to it.
func (m model) clickWorkplace(row int, height int) (tea.Model, tea.Cmd) {
	index, found := m.workplaceAt(row, height)
	if !found {
		return m, nil
	}
	m.workplaces.selected = index
	return m.chooseWorkplace(false)
}

// workplacesView draws the workplace screen in the center.
func (m model) workplacesView(width int, height int) []string {
	title := "WORKPLACES"
	if m.workplaces.loaded {
		title = fmt.Sprintf("WORKPLACES (%d)", len(m.workplaces.items))
	}
	hint := ansi.Truncate("⏎ show its chats · n new chat in it · w back", max(width-3, 10), "…")
	lines := []string{" " + headStyle.Render(title), "   " + dimStyle.Render(hint), rule(width)}
	switch {
	case !m.workplaces.loaded:
		return append(lines, "", "   "+dimStyle.Render("Loading."))
	case len(m.workplaces.items) == 0:
		lines = append(lines, "", "   "+brightStyle.Render("No workplaces yet."), "")
		for _, line := range wrapLines("A workplace appears when a chat starts its first conversation in a project folder.", width, "   ") {
			lines = append(lines, dimStyle.Render(line))
		}
		return lines
	}
	now := m.now()
	rows := visibleWorkplaces(height)
	first := scrollFirst(len(m.workplaces.items), m.workplaces.selected, rows)
	for index := first; index < len(m.workplaces.items) && index < first+rows; index++ {
		block := workplaceLines(m.workplaces.items[index], m.home, width, now)
		selected, hovered := index == m.workplaces.selected, m.hover == fmt.Sprintf("workplace:%d", index)
		lines = append(lines, highlightBlock(block, selected, hovered, width)...)
		lines = append(lines, "")
	}
	return lines
}

// workplaceLines draws a workplace as its folder name, chat count and activity, and path.
func workplaceLines(item Workplace, home string, width int, now time.Time) []string {
	name := filepath.Base(item.Directory)
	if item.Directory == "" {
		name = item.Key
	}
	chats := "chats"
	if item.Conversations == 1 {
		chats = "chat"
	}
	return []string{
		brightStyle.Render(ansi.Truncate(cleanLine(name), max(width-3, 10), "…")),
		dimStyle.Render(fmt.Sprintf("%d %s · last activity %s", item.Conversations, chats, age(item.LastActivity, now))),
		dimStyle.Render(folderLabel(item.Directory, home, max(width-3, 10))),
	}
}

// workplacesHelp returns the key hints for the bottom bar on the workplace screen.
func (m model) workplacesHelp() []hint {
	return []hint{{"↑↓", "choose"}, {"⏎", "open"}, {"n", "new chat"}, {"w", "back"}, {"c", "cores"}, {"s", "station"},
		{"ctrl+o", m.mouseHint()}, {"q", "quit"}}
}
