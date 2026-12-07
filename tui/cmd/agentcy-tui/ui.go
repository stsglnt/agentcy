package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// screen names the view that receives keys.
type screen int

const (
	// screenHome shows the chat list with no conversation open.
	screenHome screen = iota
	screenNew
	screenChat
	// screenSearch shows the search box and its results in the center.
	screenSearch
	// screenWorkplaces shows the stores of the core, one per project folder, in the center.
	screenWorkplaces
	// screenStation shows the station load and the busiest processes in the center.
	screenStation
)

const (
	sidebarWidth = 30
	teamWidth    = 32
	// Dragging a divider keeps each side column within these widths and the center wide
	// enough to read.
	minSideWidth   = 18
	maxSideWidth   = 60
	minCenterWidth = 40
	// Below these widths the side columns hide so the conversation keeps its room.
	sidebarMinWidth = 72
	teamMinWidth    = 104
)

const (
	// listRefreshTicks spaces list refreshes. Any request also keeps an idle core alive.
	listRefreshTicks = 2
	// statusDurationTicks clears transient notices so the top bar returns to live core status.
	statusDurationTicks = 6
	pollInterval        = time.Second
	offlineStatus       = "Core not reachable. Retrying every second. Run agentcy ui to start it again."
)

// showMode describes which page of the transcript a Show request asked for.
type showMode int

const (
	showAfter showMode = iota
	showTail
	showOlder
	showStart
	showJump
	showStatus
)

// Messages that commands send back to Update.
type (
	tickMsg time.Time
	infoMsg struct {
		info CoreInfo
		err  error
	}
	pluginsMsg struct {
		plugins PluginList
		err     error
	}
	listMsg struct {
		// directory is the folder the list was asked for, which changes with the workplace.
		directory string
		archived  bool
		all       bool
		list      ConversationList
		err       error
	}
	showMsg struct {
		conversation string
		mode         showMode
		after        int64
		before       int64
		view         ConversationView
		err          error
	}
	createdMsg struct {
		created       CreatedConversation
		pluginSlots   []string
		launchFailure []string
		err           error
	}
	invitedMsg struct {
		conversation string
		invitation   JoinInvitation
		err          error
	}
	openInviteMsg struct {
		conversation string
		status       OpenInviteStatus
		err          error
	}
	launchedMsg struct {
		name     string
		relaunch bool
		queued   LaunchQueued
		err      error
	}
	pingedMsg struct {
		name   string
		result PingResult
		err    error
	}
	retiredMsg struct {
		participant string
		err         error
	}
	roleChangedMsg struct {
		result ParticipantRoleChanged
		err    error
	}
	budgetUpdatedMsg struct {
		result MemberBudgetUpdated
		err    error
	}
	postedMsg   struct{ err error }
	closedMsg   struct{ err error }
	reopenedMsg struct {
		conversation string
		err          error
	}
	pauseChangedMsg struct {
		conversation string
		paused       bool
		relaunched   []string
		err          error
	}
	archivedMsg struct {
		conversation string
		archived     bool
		err          error
	}
	searchedMsg struct {
		query     string
		directory string
		all       bool
		results   SearchResults
		err       error
	}
	copiedMsg struct {
		name string
		err  error
	}
)

// model is the whole UI state. Bubble Tea passes it by value through Update.
type model struct {
	client    Operator
	directory string
	// home is the user's home directory, drawn as ~ in folder paths, or "" when unknown.
	home string
	// allFolders shows the chats and search results of every folder instead of only the
	// chats of directory.
	allFolders   bool
	version      string
	coreVersion  string
	coreLegacy   bool
	infoLoaded   bool
	clipboard    func(string) error
	paste        func() (string, error)
	now          func() time.Time
	width        int
	height       int
	screen       screen
	status       string
	statusTicks  int
	offline      bool
	ticks        int
	plugins      []string
	list         listState
	workplaces   workplacesState
	station      stationState
	form         formState
	chat         chatState
	search       searchState
	inviteWindow inviteState
	contextMenu  contextMenuState
	rename       renameState
	goal         goalDialog
	// teams reads and writes the saved teams file; teamsWindow is the window over the new
	// chat form that applies, saves and deletes them.
	teams       teamStore
	teamsWindow teamsState
	// cores is the window that lists and stops the running agentcy cores.
	cores coresState
	// concepts is the window that lists the curated concepts of the open chat for review.
	concepts conceptsState
	// processes finds and stops core processes; dataDir is the data directory of this UI's
	// core, used to mark it in the cores window.
	processes CoreProcesses
	dataDir   string
	// viewer starts the desktop viewer on a verified shared file, or is nil when this
	// machine has none. remote is set in an SSH session, where the human's screen is on
	// another machine, so the UI shows the file's path instead of starting a viewer.
	viewer func(string) error
	remote bool
	// popup is the error or success notice drawn over the screen.
	popup popupState
	// taskAlert stops a close or an archive while tasks are unfinished.
	taskAlert taskAlertState
	// keysPanel lists every key hint when the bottom bar is too narrow for them.
	keysPanel keysPanelState
	// mouseOff hands the mouse back to the terminal so its own text selection works.
	mouseOff bool
	// sidebarCols and teamCols are the side column widths, changed by dragging a divider.
	sidebarCols int
	teamCols    int
	dragging    divider
	// archivedCollapsed hides the archived members of the team panel under their header.
	archivedCollapsed bool
	// hover is the id of the clickable part under the pointer, or "".
	hover string
	// invitations holds the join codes this UI session received, by conversation and
	// folded participant name. Codes stay in memory and appear only in the invite window.
	invitations map[string]map[string]JoinInvitation
	// openInvites holds reusable room-level join prompts this session received, by conversation.
	openInvites map[string]OpenInviteInvitation
}

// newModel returns the UI on the chat list for one checkout directory.
func newModel(client Operator, directory string) model {
	return model{
		client:            client,
		directory:         directory,
		home:              userHome(),
		version:           version,
		clipboard:         systemClipboard(),
		paste:             systemPaste(),
		now:               time.Now,
		width:             80,
		height:            24,
		sidebarCols:       sidebarWidth,
		teamCols:          teamWidth,
		archivedCollapsed: true,
		search:            newSearch(),
		processes:         systemCores{},
		invitations:       map[string]map[string]JoinInvitation{},
		openInvites:       map[string]OpenInviteInvitation{},
	}
}

// userHome returns the user's home directory, or "" when it is unknown.
func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// Init loads core info, plugins, and the chat list and starts the poll clock.
func (m model) Init() tea.Cmd {
	return tea.Batch(m.loadInfo(), m.loadPlugins(), m.loadList(), tick())
}

// Update routes one message to the handler for its type.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.resizeInputs()
		m.clampChatScroll()
		return m, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "ctrl+o":
			return m.toggleMouse(), nil
		}
		return m.handleKey(msg)
	case tea.MouseClickMsg:
		// A click dismisses an error and stops there; a success notice lets the click through.
		dismissedError := m.popup.kind == popupError
		m.popup = popupState{}
		if dismissedError {
			return m, nil
		}
		return m.onClick(msg.Mouse())
	case tea.MouseMotionMsg:
		if m.dragging == scrollbarDivider {
			return m.dragScrollbar(msg.Mouse().Y)
		}
		if m.dragging == teamScrollbarDivider {
			return m.scrollTeamToBarRow(msg.Mouse().Y-1, max(m.height-2, 1)), nil
		}
		if m.dragging != noDivider {
			return m.onDrag(msg.Mouse()), nil
		}
		m.hover = m.hoverAt(msg.Mouse().X, msg.Mouse().Y)
		return m, nil
	case tea.MouseReleaseMsg:
		m.dragging = noDivider
		return m, nil
	case tea.MouseWheelMsg:
		return m.onWheel(msg.Mouse())
	case tickMsg:
		return m.onTick(time.Time(msg))
	case infoMsg:
		return m.onInfo(msg), nil
	case pluginsMsg:
		return m.onPlugins(msg), nil
	case listMsg:
		return m.onList(msg).openWorkplacesWhenEmpty(msg)
	case workplacesMsg:
		return m.onWorkplaces(msg)
	case workplaceCheckedMsg:
		return m.onWorkplaceChecked(msg)
	case stationMsg:
		return m.onStation(msg), nil
	case showMsg:
		return m.onShow(msg)
	case tasksMsg:
		return m.onTasks(msg), nil
	case createdMsg:
		return m.onCreated(msg)
	case invitedMsg:
		return m.onInvited(msg)
	case openInviteMsg:
		return m.onOpenInvite(msg)
	case launchedMsg:
		return m.onLaunched(msg)
	case pingedMsg:
		return m.onPinged(msg)
	case retiredMsg:
		return m.onRetired(msg)
	case roleChangedMsg:
		return m.onRoleChanged(msg)
	case budgetUpdatedMsg:
		return m.onBudgetUpdated(msg)
	case postedMsg:
		return m.onPosted(msg)
	case closedMsg:
		return m.onClosed(msg)
	case reopenedMsg:
		return m.onReopened(msg)
	case pauseChangedMsg:
		return m.onPauseChanged(msg)
	case archiveCheckMsg:
		return m.onArchiveCheck(msg)
	case archivedMsg:
		return m.onArchived(msg)
	case renamedMsg:
		return m.onRenamed(msg)
	case goalSetMsg:
		return m.onGoalSet(msg)
	case memberRenamedMsg:
		return m.onMemberRenamed(msg)
	case searchedMsg:
		return m.onSearched(msg), nil
	case coresMsg:
		return m.onCores(msg), nil
	case coreStoppedMsg:
		return m.onCoreStopped(msg)
	case conceptsMsg:
		return m.onConcepts(msg), nil
	case conceptVerifiedMsg:
		return m.onConceptVerified(msg), nil
	case copiedMsg:
		return m.onCopied(msg), nil
	case textCopiedMsg:
		return m.onTextCopied(msg), nil
	case fileOpenedMsg:
		return m.onFileOpened(msg), nil
	case pastedMsg:
		return m.onPasted(msg), nil
	case tea.ClipboardMsg:
		return m.onPasted(pastedMsg{text: msg.Content}), nil
	}
	return m.updateFocusedInput(msg)
}

// handleKey sends a key press to the active screen.
func (m model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.popup.kind != popupNone {
		return m.popupKey(msg)
	}
	if m.keysPanel.open {
		return m.keysPanelInput(msg)
	}
	if m.opensKeysPanel(msg) {
		return m.openKeysPanel(), nil
	}
	if m.cores.open {
		return m.coresKey(msg)
	}
	if m.concepts.open {
		return m.conceptsKey(msg)
	}
	if m.taskAlert.open {
		return m.taskAlertKey(msg)
	}
	if m.contextMenu.open {
		return m.contextMenuKey(msg)
	}
	if m.rename.open {
		return m.renameKey(msg)
	}
	if m.goal.open {
		return m.goalKey(msg)
	}
	if m.teamsWindow.open {
		return m.teamsKey(msg)
	}
	if msg.String() == workplacesKey && m.screen != screenWorkplaces && m.canOpenWorkplaces() {
		return m.openWorkplaces()
	}
	switch m.screen {
	case screenNew:
		return m.formKey(msg)
	case screenSearch:
		return m.searchKey(msg)
	case screenWorkplaces:
		return m.workplacesKey(msg)
	case screenStation:
		return m.stationKey(msg)
	case screenChat:
		if m.inviteWindow.open {
			return m.inviteKey(msg)
		}
		return m.chatKey(msg)
	default:
		return m.homeKey(msg)
	}
}

// updateFocusedInput forwards other messages, such as cursor blinks and pastes, to the
// text field that has focus.
func (m model) updateFocusedInput(msg tea.Msg) (tea.Model, tea.Cmd) {
	var command tea.Cmd
	if m.cores.open || m.concepts.open {
		return m, nil
	}
	if m.rename.open {
		m.rename.input, command = m.rename.input.Update(msg)
		return m, command
	}
	if m.goal.open {
		m.goal.input, command = m.goal.input.Update(msg)
		return m, command
	}
	if m.teamsWindow.open {
		if m.teamsWindow.naming {
			m.teamsWindow.name, command = m.teamsWindow.name.Update(msg)
		}
		return m, command
	}
	switch m.screen {
	case screenNew:
		m.form, command = m.form.updateFocused(msg)
	case screenChat:
		m.chat, command = m.chat.updateInput(msg)
	case screenSearch:
		m.search.input, command = m.search.input.Update(msg)
	}
	return m, command
}

// onTick polls the open conversation, expires transient notices, and refreshes the list.
func (m model) onTick(now time.Time) (tea.Model, tea.Cmd) {
	m.ticks++
	m = m.expirePopup()
	if m.statusTicks > 0 {
		m.statusTicks--
		if m.statusTicks == 0 && !m.offline {
			m.status = ""
		}
	}
	commands := []tea.Cmd{tick()}
	if m.chat.id != "" && m.screen == screenChat {
		m.expireChatFiles(now)
		var poll tea.Cmd
		switch {
		case !m.chat.loaded:
			m, poll = m.loadTail()
		case m.chat.hasNewer:
			m, poll = m.pollStatus()
		default:
			m, poll = m.pollChat()
		}
		commands = append(commands, poll)
		if m.chat.tab == tabTasks {
			var pollTasks tea.Cmd
			m, pollTasks = m.loadTasks()
			commands = append(commands, pollTasks)
		}
	}
	if m.screen == screenStation {
		var pollStation tea.Cmd
		m, pollStation = m.pollStation()
		commands = append(commands, pollStation)
	}
	if m.ticks%listRefreshTicks == 0 {
		commands = append(commands, m.loadList())
		if m.screen == screenWorkplaces {
			commands = append(commands, m.loadWorkplaces())
		}
		if !m.offline && (!m.infoLoaded || m.ticks%(listRefreshTicks*5) == 0) {
			commands = append(commands, m.loadInfo())
		}
	}
	return m, tea.Batch(commands...)
}

// onInfo stores the running core's version, or marks an older core that rejects
// operator_info without showing an error popup.
func (m model) onInfo(msg infoMsg) model {
	if msg.err != nil {
		var coreErr *CoreError
		if errors.As(msg.err, &coreErr) && coreErr.Message == invalidArgumentsError {
			m.coreVersion = ""
			m.coreLegacy = true
			m.infoLoaded = true
			return m.succeed()
		}
		return m.fail(msg.err)
	}
	m.coreVersion = msg.info.Version
	m.coreLegacy = false
	m.infoLoaded = true
	return m.succeed()
}

// onPlugins stores the configured plugin names for the source pickers. On the new chat
// form it points the saved team's rows at their plugins, which load after the form opens.
func (m model) onPlugins(msg pluginsMsg) model {
	if msg.err != nil {
		return m.fail(msg.err)
	}
	m.plugins = nil
	for _, plugin := range msg.plugins.Plugins {
		m.plugins = append(m.plugins, plugin.Name)
	}
	if m.screen == screenNew && !m.form.submitting {
		if missing := m.form.resolveSources(m.plugins); len(missing) > 0 {
			m = m.inform(missingPluginNotice(missing))
		}
	}
	return m.succeed()
}

// fail shows an error in a popup. A lost core shows in the top bar instead, because the
// poll retries every second. The program keeps running.
func (m model) fail(err error) model {
	if errors.Is(err, errCoreUnreachable) {
		m.offline = true
		m.coreVersion = ""
		m.coreLegacy = false
		m.infoLoaded = false
		m.status = offlineStatus
		m.statusTicks = 0
		return m
	}
	return m.showError(err.Error())
}

// succeed clears the offline notice after the core answers again.
func (m model) succeed() model {
	if m.offline {
		m.offline = false
		m.status = ""
		m.statusTicks = 0
	}
	return m
}

// inform shows a transient notice in the status line.
func (m model) inform(text string) model {
	m.status = text
	m.statusTicks = statusDurationTicks
	return m
}

// resizeInputs fits the text fields that exist to the terminal size. The form and the chat
// input are created when their screen first opens.
func (m *model) resizeInputs() {
	if m.screen == screenNew {
		m.form.resize(m.width, m.height)
	}
	_, center, _ := m.columnWidths()
	if m.chat.id != "" {
		m.chat.resize(center)
		// The summary field sits in the close dialog after its "Summary " label and a cursor.
		m.chat.summary.SetWidth(max(popupWidth(m.width, popupMaxWidth)-4-len("Summary ")-1, 10))
	}
	m.search.input.SetWidth(max(center-6, 10))
	if m.rename.open {
		m.rename.input.SetWidth(max(popupWidth(m.width, popupMaxWidth)-4-len("Title ")-1, 10))
	}
	if m.goal.open {
		m.goal.input.SetWidth(max(popupWidth(m.width, popupMaxWidth)-4-len("Goal  ")-1, 10))
	}
	if m.teamsWindow.naming {
		m.teamsWindow.name.SetWidth(max(popupWidth(m.width, popupMaxWidth)-4-len("Name ")-1, 10))
	}
}

// columnWidths returns the widths of the chat list, the center and the team panel. A side
// column that does not fit has width zero.
func (m model) columnWidths() (int, int, int) {
	list, team := 0, 0
	if m.screen != screenNew && m.width >= sidebarMinWidth {
		list = m.sidebarCols
	}
	if m.screen == screenChat && m.width >= teamMinWidth {
		team = m.teamCols
	}
	center := m.width
	for _, side := range []int{list, team} {
		if side > 0 {
			center -= side + 1
		}
	}
	return list, max(center, 1), team
}

// View draws a top bar, the active screen and a key bar at the bottom.
func (m model) View() tea.View {
	if m.screen == screenChat && m.inviteWindow.open && m.inviteWindow.viewing {
		return m.promptView()
	}
	bodyHeight := max(m.height-2, 1)
	var body []string
	if m.screen == screenNew {
		body = column(m.formView(bodyHeight), m.width, bodyHeight)
	} else {
		body = m.mainView(bodyHeight)
	}
	if m.screen == screenChat && (m.chat.closing || m.chat.retiring != "") {
		body = m.drawConfirm(body)
	}
	if m.rename.open {
		body = m.drawRename(body)
	}
	if m.goal.open {
		body = m.drawGoal(body)
	}
	if m.teamsWindow.open {
		body = m.drawTeams(body)
	}
	if m.concepts.open {
		body = m.drawConcepts(body)
	}
	if m.cores.open {
		body = m.drawCores(body)
	}
	if m.contextMenu.open {
		body = m.drawContextMenu(body)
	}
	if m.taskAlert.open {
		body = m.drawTaskAlert(body)
	}
	if m.keysPanel.open {
		body = m.drawKeysPanel(body)
	}
	if m.popup.kind != popupNone {
		body = m.drawPopup(body)
	}
	help := m.currentHelp()
	lines := make([]string, 0, m.height)
	lines = append(lines, m.topBar())
	lines = append(lines, body...)
	bar, _ := m.hintBar(help, m.hintBarWidth())
	lines = append(lines, fill(" "+bar, m.width, colorBar))
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	if !m.mouseOff {
		view.MouseMode = tea.MouseModeAllMotion
	}
	return view
}

// currentHelp returns the hints of the bottom bar: those of the top window, else those of
// the screen.
func (m model) currentHelp() []hint {
	switch {
	case m.popup.kind != popupNone:
		return []hint{{"esc", "dismiss"}}
	case m.keysPanel.open:
		return m.keysPanelHelp()
	case m.taskAlert.open:
		return m.taskAlertHelp()
	case m.contextMenu.open:
		return m.contextMenuHelp()
	case m.cores.open:
		return m.coresHelp()
	case m.concepts.open:
		return m.conceptsHelp()
	case m.rename.open:
		return []hint{{"⏎", "rename"}, {"esc", "cancel"}}
	case m.goal.open:
		return []hint{{"⏎", "save goal"}, {"tab", "state"}, {"esc", "cancel"}}
	case m.teamsWindow.open:
		return m.teamsHelp()
	}
	switch m.screen {
	case screenNew:
		return m.formHelp()
	case screenSearch:
		return m.searchHelp()
	case screenWorkplaces:
		return m.workplacesHelp()
	case screenStation:
		return m.stationHelp()
	}
	return m.mainHelp()
}

// mainView draws the chat list beside the open conversation and its team.
func (m model) mainView(height int) []string {
	listWidth, centerWidth, team := m.columnWidths()
	var center []string
	switch m.screen {
	case screenChat:
		center = m.chatView(centerWidth, height)
	case screenSearch:
		center = m.searchView(centerWidth, height)
	case screenWorkplaces:
		center = m.workplacesView(centerWidth, height)
	case screenStation:
		center = m.stationView(centerWidth, height)
	default:
		center = m.homeView(centerWidth, height)
	}
	columns := [][]string{}
	if listWidth > 0 {
		columns = append(columns, column(m.sidebarView(listWidth, height), listWidth, height))
	}
	columns = append(columns, column(center, centerWidth, height))
	if team > 0 {
		columns = append(columns, column(m.teamView(team, height), team, height))
	}
	body := joinColumns(m.dividers(listWidth > 0, team > 0), columns...)
	if m.inviteWindow.open {
		body = m.drawInvite(body)
	}
	return body
}

// dividers draws the column dividers, lit while the pointer is over one or drags it.
func (m model) dividers(hasList bool, hasTeam bool) []string {
	plain, lit := borderStyle.Render("│"), accentStyle.Render("┃")
	left, right := plain, plain
	if m.hover == "divider:left" || m.dragging == leftDivider {
		left = lit
	}
	if m.hover == "divider:right" || m.dragging == rightDivider {
		right = lit
	}
	switch {
	case hasList && hasTeam:
		return []string{left, right}
	case hasList:
		return []string{left}
	case hasTeam:
		return []string{right}
	}
	return nil
}

// topBar draws the top bar line.
func (m model) topBar() string {
	line, _ := m.topBarLayout()
	return line
}

// topBarLayout names the app, TUI version, and checkout on the left and shows the core
// status, core version, and Cores button on the right. The active view counts only open
// chats. It returns the line and the button's zone on row 0.
func (m model) topBarLayout() (string, []zone) {
	kind, count := "chats", 0
	for _, item := range m.list.items {
		if item.Open {
			count++
		}
	}
	if m.list.archived {
		kind, count = "archived chats", len(m.list.items)
	}
	right := m.topBarCoreStatus(count, kind)
	switch {
	case m.offline:
		right = warnStyle.Render("▲ core not reachable, retrying ")
	case m.status != "":
		right = textStyle.Render(cleanLine(m.status) + " ")
	}
	coresButton, spans := m.buttons(button{id: "cores", label: "Cores"})
	buttonStart := ansi.StringWidth(right)
	right += coresButton + " "
	left, leftSpans := m.topBarLeft(m.width - ansi.StringWidth(right) - 1)
	if left == "" {
		return fill(right, m.width, colorBar), place(visibleSpans(spans, m.width-buttonStart), buttonStart, 0)
	}
	gap := m.width - ansi.StringWidth(left) - ansi.StringWidth(right)
	buttonStart += ansi.StringWidth(left) + gap
	zones := append(place(leftSpans, 0, 0), place(spans, buttonStart, 0)...)
	return fill(left+strings.Repeat(" ", gap)+right, m.width, colorBar), zones
}

// topBarCoreStatus renders the live core status, core version, and chat counter on the
// right of the top bar.
func (m model) topBarCoreStatus(count int, kind string) string {
	chats := dimStyle.Render(fmt.Sprintf(" · %d %s ", count, kind))
	coreLabel := m.connectedCoreLabel()
	if coreLabel == "" {
		return okStyle.Render("●") + dimStyle.Render(" core running") + chats
	}
	if m.coreMismatch() {
		return warnStyle.Render("▲ "+coreLabel) + chats
	}
	return okStyle.Render("●") + dimStyle.Render(" "+coreLabel) + chats
}

// connectedCoreLabel formats the connected core's version for status displays, or "" when
// unknown.
func (m model) connectedCoreLabel() string {
	if m.coreLegacy {
		return "core older"
	}
	if coreVer := formatVersion(m.coreVersion); coreVer != "" {
		return "core " + coreVer
	}
	return ""
}

// coreMismatch reports whether the connected core predates operator_info or differs from
// the TUI's non-empty version.
func (m model) coreMismatch() bool {
	if m.coreLegacy {
		return true
	}
	tuiVer, coreVer := formatVersion(m.version), formatVersion(m.coreVersion)
	return tuiVer != "" && coreVer != "" && tuiVer != coreVer
}

// topBarLeft renders the brand, TUI version, and a breadcrumb within maxWidth columns:
// "Workplaces / " and the scope of the list, which is the checkout path, or "all folders"
// while every folder shows. "Workplaces" opens the workplace screen. A long checkout path
// truncates from the left before it is dropped. It returns the line and the breadcrumb's
// clickable span.
func (m model) topBarLeft(maxWidth int) (string, []span) {
	brand := " " + brightStyle.Render("agentcy")
	if formatted := formatVersion(m.version); formatted != "" {
		brand += " " + dimStyle.Render("tui "+formatted)
	}
	brandWidth := ansi.StringWidth(brand)
	if brandWidth > maxWidth {
		return "", nil
	}
	crumbStart := brandWidth + 2
	if crumbStart+len(workplacesCrumb) > maxWidth {
		return brand, nil
	}
	left := brand + "  " + m.workplacesCrumbText()
	var spans []span
	if m.screen != screenWorkplaces && m.canOpenWorkplaces() {
		spans = []span{{id: "workplaces", x0: crumbStart, x1: crumbStart + len(workplacesCrumb)}}
	}
	dir := cleanLine(m.directory)
	if m.allFolders {
		dir = "all folders"
	}
	separator := " / "
	dirBudget := maxWidth - crumbStart - len(workplacesCrumb) - len(separator)
	if m.screen == screenWorkplaces || dir == "" || dirBudget < 4 {
		return left, spans
	}
	if dirWidth := ansi.StringWidth(dir); dirWidth > dirBudget {
		dir = truncateLeft(dir, dirWidth, dirBudget)
	}
	return left + dimStyle.Render(separator+dir), spans
}

// workplacesCrumbText draws the first breadcrumb part: bright on the workplace screen,
// where the human already is, dim where it cannot open now, and a link everywhere else.
func (m model) workplacesCrumbText() string {
	switch {
	case m.screen == screenWorkplaces:
		return brightStyle.Render(workplacesCrumb)
	case !m.canOpenWorkplaces():
		return dimStyle.Render(workplacesCrumb)
	case m.hover == "workplaces":
		return buttonStyle.Render(workplacesCrumb)
	}
	return accentStyle.Render(workplacesCrumb)
}

// formatVersion formats a build version for display, prefixing numeric versions with "v".
func formatVersion(raw string) string {
	cleaned := cleanLine(strings.TrimSpace(raw))
	if cleaned == "" {
		return ""
	}
	if cleaned[0] >= '0' && cleaned[0] <= '9' {
		return "v" + cleaned
	}
	return cleaned
}

// truncateLeft keeps the rightmost budget columns of line, prefixed with an ellipsis.
func truncateLeft(line string, lineWidth int, budget int) string {
	tail := ansi.Cut(line, lineWidth-(budget-1), lineWidth)
	if ansi.StringWidth(tail) > budget-1 {
		tail = ansi.Cut(line, lineWidth-(budget-2), lineWidth)
	}
	return "…" + tail
}

// tick schedules the next poll.
func tick() tea.Cmd {
	return tea.Tick(pollInterval, func(now time.Time) tea.Msg { return tickMsg(now) })
}

// loadInfo asks the running core daemon for its version.
func (m model) loadInfo() tea.Cmd {
	client := m.client
	return func() tea.Msg {
		info, err := client.Info()
		return infoMsg{info: info, err: err}
	}
}

// loadPlugins asks the core for the configured plugins.
func (m model) loadPlugins() tea.Cmd {
	client := m.client
	return func() tea.Msg {
		plugins, err := client.Plugins()
		return pluginsMsg{plugins: plugins, err: err}
	}
}

// loadList asks the core for the active or archived conversations of this checkout's
// folder, or of every folder.
func (m model) loadList() tea.Cmd {
	client := m.client
	request := ListRequest{Directory: m.directory, Archived: m.list.archived, All: m.allFolders}
	return func() tea.Msg {
		list, err := client.List(request)
		return listMsg{directory: request.Directory, archived: request.Archived, all: request.All, list: list, err: err}
	}
}

// submissionID returns a random ID that protects one post against duplicate delivery.
func submissionID() string {
	random := make([]byte, 16)
	_, _ = rand.Read(random) // crypto/rand.Read never returns an error.
	return "ui-" + hex.EncodeToString(random)
}

// foldName returns the key under which a participant name is stored.
func foldName(name string) string {
	return strings.ToLower(name)
}
