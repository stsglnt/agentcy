package main

import (
	tea "charm.land/bubbletea/v2"
)

// divider names what the user drags: a column divider, the transcript scrollbar or the
// team panel scrollbar.
type divider int

const (
	noDivider divider = iota
	leftDivider
	rightDivider
	scrollbarDivider
	teamScrollbarDivider
)

// wheelLines is how far one wheel step scrolls the transcript.
const wheelLines = 2

// toggleMouse turns mouse capture off, so the terminal selects and copies text, or back on.
func (m model) toggleMouse() model {
	m.mouseOff = !m.mouseOff
	m.dragging = noDivider
	m.contextMenu = contextMenuState{}
	if m.mouseOff {
		return m.inform("Mouse off: select text with your terminal. ctrl+o turns it back on.")
	}
	return m.inform("Mouse on: click, scroll and drag the dividers. ctrl+o turns it off.")
}

// region names the part of the main screen under a point.
type region int

const (
	regionNone region = iota
	regionList
	regionCenter
	regionTeam
	regionLeftDivider
	regionRightDivider
)

// regionAt finds the column under screen column x on the main screen.
func (m model) regionAt(x int) region {
	list, center, team := m.columnWidths()
	switch {
	case list > 0 && x < list:
		return regionList
	case list > 0 && x == list:
		return regionLeftDivider
	}
	start := 0
	if list > 0 {
		start = list + 1
	}
	switch {
	case x < start+center:
		return regionCenter
	case team > 0 && x == start+center:
		return regionRightDivider
	case team > 0:
		return regionTeam
	}
	return regionNone
}

// onClick routes a left or right click to the window, form or main screen part under it.
// Row 0 is the top bar, so body rows start at 1.
func (m model) onClick(mouse tea.Mouse) (tea.Model, tea.Cmd) {
	if m.keysPanel.open {
		if id := m.zoneAt(mouse.X, mouse.Y); id != "" {
			return m.clickZone(id)
		}
		return m, nil
	}
	if m.rename.open || m.goal.open || m.taskAlert.open {
		// These dialogs are modal: only their keys act until enter or esc closes them.
		return m, nil
	}
	if m.teamsWindow.open {
		if mouse.Button != tea.MouseLeft {
			return m, nil
		}
		if id := m.zoneAt(mouse.X, mouse.Y); id != "" {
			return m.clickZone(id)
		}
		return m.clickTeams(mouse.X, mouse.Y-1, max(m.height-2, 1))
	}
	if mouse.Button == tea.MouseRight {
		return m.onRightClick(mouse)
	}
	if mouse.Button != tea.MouseLeft {
		return m, nil
	}
	if m.cores.open {
		if id := m.zoneAt(mouse.X, mouse.Y); id != "" {
			return m.clickZone(id)
		}
		return m.clickCores(mouse.X, mouse.Y-1, max(m.height-2, 1))
	}
	if m.concepts.open {
		if id := m.zoneAt(mouse.X, mouse.Y); id != "" {
			return m.clickZone(id)
		}
		return m.clickConcepts(mouse.X, mouse.Y-1, max(m.height-2, 1))
	}
	if m.contextMenu.open {
		if mouse.Y == m.height-1 {
			if id := m.zoneAt(mouse.X, mouse.Y); id != "" {
				return m.clickZone(id)
			}
		}
		return m.clickContextMenu(mouse.X, mouse.Y)
	}
	if id := m.zoneAt(mouse.X, mouse.Y); id != "" {
		return m.clickZone(id)
	}
	row := mouse.Y - 1
	bodyHeight := max(m.height-2, 1)
	if row < 0 || row >= bodyHeight {
		return m, nil
	}
	switch {
	case m.screen == screenNew:
		return m.clickForm(mouse.X, row, bodyHeight)
	case m.inviteWindow.open:
		return m.clickInvite(mouse.X, row, bodyHeight)
	}
	switch m.regionAt(mouse.X) {
	case regionLeftDivider:
		m.dragging = leftDivider
	case regionRightDivider:
		m.dragging = rightDivider
	case regionList:
		return m.clickList(row, bodyHeight)
	case regionTeam:
		if m.onTeamScrollbar(mouse.X, bodyHeight) {
			m.dragging = teamScrollbarDivider
			return m.scrollTeamToBarRow(row, bodyHeight), nil
		}
		return m.clickTeam(row, bodyHeight)
	case regionCenter:
		if m.screen == screenSearch {
			return m.clickSearch(row, bodyHeight)
		}
		if m.screen == screenWorkplaces {
			return m.clickWorkplace(row, bodyHeight)
		}
		if m.screen == screenChat && m.chat.tab == tabTasks {
			return m.clickTasks(row, bodyHeight)
		}
		if fileID, found := m.transcriptFileAt(mouse.X, row, bodyHeight); found {
			return m.openSharedFile(fileID)
		}
		if barRow, found := m.scrollbarRowAt(mouse.X, row); found {
			m.dragging = scrollbarDivider
			return m.scrollTranscriptToBarRow(barRow)
		}
		if m.screen == screenChat && row >= bodyHeight-3 && !m.chat.closing && m.chat.retiring == "" {
			return m.setChatFocus(focusInput)
		}
	}
	return m, nil
}

// clickList opens the clicked chat, or collapses or expands the CLOSED section on its header.
// The buttons above and below the list are zones.
func (m model) clickList(row int, height int) (tea.Model, tea.Cmd) {
	entry, found := m.listEntryAt(row, height)
	if !found {
		return m, nil
	}
	if entry == closedHeader {
		return m.toggleClosed(), nil
	}
	m.selectEntry(entry)
	if m.screen == screenChat && m.list.items[entry].Conversation == m.chat.id {
		return m.setChatFocus(focusInput)
	}
	return m.openChat(m.list.items[entry].Conversation)
}

// clickTeam selects the clicked member, copies its join prompt on the copy line, collapses
// or expands the ARCHIVED section on its header, or opens a clicked open task in the Tasks tab.
func (m model) clickTeam(row int, bodyHeight int) (tea.Model, tea.Cmd) {
	row += m.teamScrollOffset(bodyHeight)
	names := m.slotNames()
	blocks, archivedHeaderRow := m.teamLayout()
	if row == archivedHeaderRow {
		return m.toggleArchived(), nil
	}
	for _, block := range blocks {
		if row < block.top || row >= block.top+block.size {
			continue
		}
		for index, name := range names {
			if name != block.name {
				continue
			}
			m.chat.selected = index
			next, command := m.setChatFocus(focusTeam)
			if row == block.copyRow {
				copied, copyCommand := next.(model).copyMemberPrompt()
				return copied, tea.Batch(command, copyCommand)
			}
			return next, command
		}
	}
	for _, item := range m.teamTaskRows(bodyHeight) {
		if row == item.row {
			return m.openTaskInTab(item.id)
		}
	}
	return m, nil
}

// clickInvite selects and copies the clicked prompt. A click outside the window closes it.
func (m model) clickInvite(x int, row int, height int) (tea.Model, tea.Cmd) {
	box, top, left, slotOf := m.inviteLayout(height)
	width := min(inviteBoxWidth, m.width-4)
	inside := row >= top && row < top+len(box) && x >= left && x < left+width
	if !inside {
		m.inviteWindow.open = false
		return m, nil
	}
	slot := slotOf[row-top]
	slots := m.promptSlots()
	if slot < 0 || slot >= len(slots) {
		return m, nil
	}
	m.inviteWindow.selected = slot
	if slots[slot] == openInviteCard {
		if _, found := m.knownOpenInvite(); !found {
			return m.inform("Open invite is active from another session. Press r to rotate and get a prompt."), nil
		}
		return m.copyOpenPrompt()
	}
	if _, found := m.knownInvitation(slots[slot]); !found {
		return m.inform("No prompt for " + cleanLine(slots[slot]) + " in this session. Press r for a new code."), nil
	}
	return m.copyPrompt(slots[slot])
}

// clickForm focuses the clicked field. A click on a worker's source changes it, and a click
// on the Create line creates the chat.
func (m model) clickForm(x int, row int, height int) (tea.Model, tea.Cmd) {
	if m.form.submitting {
		return m, nil
	}
	_, fieldOf, focusLine := m.formLayout()
	line := scrollFirst(len(fieldOf), focusLine, height) + row
	if line >= len(fieldOf) {
		return m, nil
	}
	field := fieldOf[line]
	switch {
	case field == formLineAddWorker:
		return m.addWorker()
	case field == formLineNone:
		return m, nil
	case field == m.form.fieldCount()-1:
		return m.submitForm()
	}
	kind, workerRow := m.form.field(field)
	if kind == fieldOpenInvite {
		command := m.form.setFocus(field)
		m.form.toggleOpenInvite(m.width, m.height)
		return m, command
	}
	if kind == fieldIsolated {
		command := m.form.setFocus(field)
		m.form.toggleIsolated()
		return m, command
	}
	if kind == fieldWorkerName && x-formLeft(m.width) >= sourceColumn {
		command := m.form.setFocus(field + 1)
		m.form.changeSource(workerRow, "right", len(m.plugins))
		return m, command
	}
	return m, m.form.setFocus(field)
}

// onDrag resizes a side column while its divider is held.
func (m model) onDrag(mouse tea.Mouse) model {
	switch m.dragging {
	case leftDivider:
		m.sidebarCols = m.clampSide(mouse.X, m.teamCols)
	case rightDivider:
		m.teamCols = m.clampSide(m.width-mouse.X-1, m.sidebarCols)
	default:
		return m
	}
	m.resizeInputs()
	m.clampChatScroll()
	return m
}

// onTeamScrollbar reports whether screen column x is on the team panel scrollbar. The
// scrollbar is the last screen column and shows only while the panel is taller than its view.
func (m model) onTeamScrollbar(x int, bodyHeight int) bool {
	_, _, team := m.columnWidths()
	return team >= 2 && x == m.width-1 && len(m.teamContent(m.teamCols, bodyHeight)) > bodyHeight
}

// scrollbarRowAt returns the transcript row of a body row when screen column x is on the
// transcript scrollbar. The scrollbar is the last center column and shows only while the
// transcript is taller than its view.
func (m model) scrollbarRowAt(x int, row int) (int, bool) {
	if m.screen != screenChat || m.chat.tab != tabChat || m.chat.id == "" {
		return 0, false
	}
	list, center, _ := m.columnWidths()
	centerStart := 0
	if list > 0 {
		centerStart = list + 1
	}
	if x != centerStart+center-1 || m.maxTranscriptScroll() == 0 || center < 2 {
		return 0, false
	}
	barRow := row - m.chatHeaderHeight(center)
	if barRow < 0 || barRow >= m.transcriptHeight(center) {
		return 0, false
	}
	return barRow, true
}

// scrollTranscriptToBarRow scrolls the transcript so the scrollbar thumb centers on a bar
// row. Rows past either end of the bar clamp to the top or the tail.
func (m model) scrollTranscriptToBarRow(barRow int) (model, tea.Cmd) {
	_, center, _ := m.columnWidths()
	height := m.transcriptHeight(center)
	total := len(m.transcriptLines(center))
	hiddenRows := total - height
	if hiddenRows <= 0 {
		return m, nil
	}
	thumbSize := max(height*height/total, 1)
	track := height - thumbSize
	if track <= 0 {
		return m, nil
	}
	thumbTop := min(max(barRow-thumbSize/2, 0), track)
	topLine := (thumbTop*hiddenRows + track/2) / track
	return m.scrollTranscriptBy(hiddenRows - topLine - m.chat.scroll)
}

// dragScrollbar moves the transcript while the scrollbar is held at screen row y.
func (m model) dragScrollbar(y int) (model, tea.Cmd) {
	_, center, _ := m.columnWidths()
	return m.scrollTranscriptToBarRow(y - 1 - m.chatHeaderHeight(center))
}

// clampSide keeps a side column width in range and leaves the center its minimum width.
func (m model) clampSide(width int, other int) int {
	room := m.width - other - 2 - minCenterWidth
	return max(min(width, maxSideWidth, room), minSideWidth)
}

// onWheel scrolls the chat list, the transcript or the team selection under the pointer.
func (m model) onWheel(mouse tea.Mouse) (model, tea.Cmd) {
	step := 0
	switch mouse.Button {
	case tea.MouseWheelUp:
		step = -1
	case tea.MouseWheelDown:
		step = 1
	default:
		return m, nil
	}
	if m.contextMenu.open {
		m.contextMenu.selected = min(max(m.contextMenu.selected+step, 0), max(len(m.contextMenu.items)-1, 0))
		return m, nil
	}
	if m.concepts.open {
		return m.wheelConcepts(step), nil
	}
	if m.screen == screenNew || m.inviteWindow.open {
		return m, nil
	}
	switch m.regionAt(mouse.X) {
	case regionList:
		m.moveListSelection(step)
	case regionCenter:
		switch m.screen {
		case screenChat:
			if m.chat.tab == tabTasks {
				row := mouse.Y - 1
				bodyHeight := max(m.height-2, 1)
				if m.isTaskDetailRow(row, bodyHeight) {
					m.scrollTaskDetail(step * wheelLines)
				} else {
					m.moveTaskSelection(step)
				}
				return m, nil
			}
			return m.scrollTranscriptBy(-step * wheelLines)
		case screenSearch:
			m.search.selected = min(max(m.search.selected+step, 0), max(len(m.search.hits)-1, 0))
		case screenWorkplaces:
			m.moveWorkplaceSelection(step)
		}
	case regionTeam:
		bodyHeight := max(m.height-2, 1)
		if len(m.teamContent(m.teamCols, bodyHeight)) > bodyHeight {
			return m.scrollTeamBy(step*wheelLines, bodyHeight), nil
		}
		m.chat.selected = min(max(m.chat.selected+step, 0), max(len(m.slotNames())-1, 0))
	}
	return m, nil
}
