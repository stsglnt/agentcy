package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	manualSource = "paste prompt"
	maxFormWidth = 84
	// removeButtonWidth is the width of a worker row's remove button.
	removeButtonWidth = 3
	humanName         = "Human"
	maxWorkers        = 16
	maxNameLength     = 64
	maxBriefLength    = 8192
	nameFieldWidth    = 22
)

// fieldKind names what the focused form field edits.
type fieldKind int

const (
	fieldBrief fieldKind = iota
	fieldLeadName
	fieldOpenInvite
	fieldIsolated
	fieldWorkerName
	fieldWorkerSource
	fieldCreate
)

// leadFields counts the fields before the first worker row.
const leadFields = 4

// workerRow is one worker slot: a name and a source, where source 0 is manual and source i
// is the plugin at index i-1.
type workerRow struct {
	name   textinput.Model
	source int
	// wantPlugin is the plugin a saved team asked for, kept until the plugin list arrives
	// and cleared when the user changes the source.
	wantPlugin string
}

// formState holds the new chat form.
type formState struct {
	brief      textarea.Model
	leadName   textinput.Model
	openInvite bool
	isolated   bool
	workers    []workerRow
	focus      int
	submitting bool
	// team is the name of the applied saved team, or "" for none.
	team string
}

// slotLaunch names a slot to fill from a plugin after the conversation exists.
type slotLaunch struct {
	name   string
	plugin string
}

// newNameInput returns a single-line field for a participant name.
func newNameInput(value string) textinput.Model {
	input := textinput.New()
	input.Prompt = ""
	input.CharLimit = maxNameLength
	input.SetWidth(nameFieldWidth)
	input.SetValue(value)
	return input
}

// newForm returns the form with a lead named Lead and one worker row.
func newForm(width int, height int) formState {
	brief := textarea.New()
	brief.ShowLineNumbers = false
	brief.CharLimit = maxBriefLength
	brief.Placeholder = "What should the team find out or do? Enter adds a line."
	brief.Prompt = ""
	styles := textarea.DefaultDarkStyles()
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Focused.Text = textStyle
	styles.Blurred.Text = textStyle
	styles.Focused.Placeholder = dimStyle
	styles.Blurred.Placeholder = dimStyle
	brief.SetStyles(styles)
	form := formState{
		brief:    brief,
		leadName: newNameInput("Lead"),
		workers:  []workerRow{{name: newNameInput("Worker")}},
	}
	form.resize(width, height)
	return form
}

// openForm shows a fresh new chat form with the brief focused and reloads the plugin
// names, which may have changed or failed to load at start.
func (m model) openForm() (tea.Model, tea.Cmd) {
	m.form = newForm(m.width, m.height)
	m.screen = screenNew
	m.status = ""
	m = m.applyDefaultTeam()
	return m, tea.Batch(m.form.setFocus(0), m.loadPlugins())
}

// applyDefaultTeam fills the form with the default saved team, if there is one. A file
// that does not load keeps the built-in roster. The plugin notice waits for the plugin
// list that openForm reloads.
func (m model) applyDefaultTeam() model {
	book, err := m.teams.load()
	m.teamsWindow = teamsState{book: book}
	if err != nil {
		return m.showError("Saved teams not loaded: " + err.Error())
	}
	if book.Default != "" {
		m.form.applyTeam(book.Default, book.Teams[book.Default], m.plugins, m.width, m.height)
	}
	return m
}

// applyTeam replaces the lead and the worker rows with a saved team. The brief and both
// toggles stay as they are. It returns the workers whose plugin is not configured.
func (f *formState) applyTeam(name string, team savedTeam, plugins []string, width int, height int) []string {
	f.team = name
	f.leadName = newNameInput(team.Lead)
	f.workers = make([]workerRow, 0, len(team.Workers))
	for _, worker := range team.Workers {
		f.workers = append(f.workers, workerRow{name: newNameInput(worker.Name), wantPlugin: worker.Plugin})
	}
	missing := f.resolveSources(plugins)
	f.resize(width, height)
	return missing
}

// resolveSources points each row that waits for a plugin at that plugin's source index.
// A row whose plugin is not configured joins by pasted prompt. It returns those workers as
// "name (plugin)".
func (f *formState) resolveSources(plugins []string) []string {
	var missing []string
	for row := range f.workers {
		want := f.workers[row].wantPlugin
		if want == "" {
			continue
		}
		index := slices.Index(plugins, want)
		// Index -1 gives source 0, the pasted prompt.
		f.workers[row].source = index + 1
		if index < 0 {
			missing = append(missing, strings.TrimSpace(f.workers[row].name.Value())+" ("+want+")")
		}
	}
	return missing
}

// resize fits the brief to the terminal.
func (f *formState) resize(width int, height int) {
	f.brief.SetWidth(max(formWidth(width)-4, 20))
	f.brief.SetHeight(min(max(height-22-len(f.workers), 3), 6))
}

// fieldCount counts the focusable fields, the Create button included.
func (f formState) fieldCount() int {
	return leadFields + 2*len(f.workers) + 1
}

// field returns the kind of field at a focus index and its worker row, if any.
func (f formState) field(index int) (fieldKind, int) {
	if index < leadFields {
		return fieldKind(index), -1
	}
	if index == f.fieldCount()-1 {
		return fieldCreate, -1
	}
	offset := index - leadFields
	if offset%2 == 0 {
		return fieldWorkerName, offset / 2
	}
	return fieldWorkerSource, offset / 2
}

// setFocus moves focus to a field and focuses its text input, if it has one.
func (f *formState) setFocus(index int) tea.Cmd {
	f.focus = (index + f.fieldCount()) % f.fieldCount()
	f.brief.Blur()
	f.leadName.Blur()
	for row := range f.workers {
		f.workers[row].name.Blur()
	}
	kind, row := f.field(f.focus)
	switch kind {
	case fieldBrief:
		return f.brief.Focus()
	case fieldLeadName:
		return f.leadName.Focus()
	case fieldWorkerName:
		return f.workers[row].name.Focus()
	}
	return nil
}

// updateFocused sends a message to the focused text field.
func (f formState) updateFocused(msg tea.Msg) (formState, tea.Cmd) {
	var command tea.Cmd
	kind, row := f.field(f.focus)
	switch kind {
	case fieldBrief:
		f.brief, command = f.brief.Update(msg)
	case fieldLeadName:
		f.leadName, command = f.leadName.Update(msg)
	case fieldWorkerName:
		f.workers[row].name, command = f.workers[row].name.Update(msg)
	}
	return f, command
}

// formKey handles a key on the new chat form.
func (m model) formKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.form.submitting {
		return m, nil
	}
	kind, row := m.form.field(m.form.focus)
	switch key := msg.String(); {
	case key == "esc":
		m.screen = screenHome
		var refresh tea.Cmd
		if m.chat.id != "" {
			m.screen = screenChat
			m, refresh = m.refreshChat()
		}
		m.resizeInputs()
		return m, tea.Batch(refresh, m.loadList())
	case key == "ctrl+s":
		return m.submitForm()
	case key == "tab":
		return m, m.form.setFocus(m.form.focus + 1)
	case key == "shift+tab":
		return m, m.form.setFocus(m.form.focus - 1)
	case key == "down" && (kind != fieldBrief || m.form.briefCursorOnLastRow()):
		return m, m.form.setFocus(m.form.verticalNeighbor(1))
	case key == "up" && kind != fieldBrief:
		return m, m.form.setFocus(m.form.verticalNeighbor(-1))
	case key == "ctrl+v" && kind == fieldBrief:
		return m.pasteIntoBrief()
	case key == "ctrl+n":
		return m.addWorker()
	case key == "ctrl+t":
		return m.openTeams()
	case key == "ctrl+d" && row >= 0:
		return m.removeWorker(row)
	case key == "enter" && kind == fieldCreate:
		return m.submitForm()
	case key == "enter" && kind != fieldBrief:
		return m, m.form.setFocus(m.form.focus + 1)
	case isChoiceKey(key) && kind == fieldOpenInvite:
		m.form.toggleOpenInvite(m.width, m.height)
		return m, nil
	case isChoiceKey(key) && kind == fieldIsolated:
		m.form.toggleIsolated()
		return m, nil
	case isChoiceKey(key) && kind == fieldWorkerSource:
		m.form.changeSource(row, key, len(m.plugins))
		return m, nil
	}
	var command tea.Cmd
	m.form, command = m.form.updateFocused(msg)
	return m, command
}

// pasteIntoBrief focuses the brief and reads the clipboard into it. The text area's own ctrl+v
// fails silently without a clipboard tool, for example on a Linux desktop reached over RDP.
func (m model) pasteIntoBrief() (tea.Model, tea.Cmd) {
	focus := m.form.setFocus(int(fieldBrief))
	if m.paste == nil {
		m = m.inform("Asked the terminal for the clipboard. If nothing appears, install xclip or wl-clipboard, or paste with ctrl+shift+v.")
	}
	return m, tea.Batch(focus, m.pasteCmd())
}

// onPasted inserts clipboard text at the brief's cursor while the new chat form is open.
func (m model) onPasted(msg pastedMsg) model {
	if msg.err != nil {
		return m.showError("Not pasted: " + msg.err.Error())
	}
	if m.screen != screenNew || m.form.submitting {
		return m
	}
	if msg.text == "" {
		return m.inform("The clipboard is empty.")
	}
	if kind, _ := m.form.field(m.form.focus); kind != fieldBrief {
		return m
	}
	m.form.brief, _ = m.form.brief.Update(tea.PasteMsg{Content: msg.text})
	return m
}

// toggleOpenInvite flips the shared open-invite toggle, restoring a default worker row when
// disabling open invite on a form with no preset workers.
func (f *formState) toggleOpenInvite(width int, height int) {
	f.openInvite = !f.openInvite
	if !f.openInvite && len(f.workers) == 0 {
		f.workers = append(f.workers, workerRow{name: newNameInput("Worker")})
		f.resize(width, height)
	}
}

// toggleIsolated flips isolated task mode on the new chat form.
func (f *formState) toggleIsolated() {
	f.isolated = !f.isolated
}

// isChoiceKey reports the keys that change a worker's source.
func isChoiceKey(key string) bool {
	return key == "left" || key == "right" || key == "space" || key == " "
}

// changeSource cycles a worker's source through manual and each plugin.
func (f *formState) changeSource(row int, key string, pluginCount int) {
	step := 1
	if key == "left" {
		step = -1
	}
	choices := pluginCount + 1
	f.workers[row].wantPlugin = ""
	f.workers[row].source = (f.workers[row].source + step + choices) % choices
}

// briefCursorOnLastRow reports whether the cursor is on the brief's last visual row, so down
// leaves the brief instead of moving inside it.
func (f formState) briefCursorOnLastRow() bool {
	info := f.brief.LineInfo()
	return f.brief.Line() == f.brief.LineCount()-1 && info.RowOffset >= info.Height-1
}

// verticalNeighbor returns the field one row up (step -1) or down (step 1). It keeps the
// column, so a worker's source moves to the next worker's source; the lead rows and the
// Create button have one column.
func (f formState) verticalNeighbor(step int) int {
	kind, row := f.field(f.focus)
	last := len(f.workers) - 1
	create := f.fieldCount() - 1
	if f.focus < leadFields {
		return f.leadVerticalNeighbor(step, create)
	}
	if kind == fieldCreate {
		return f.createVerticalNeighbor(step, last)
	}
	column := 0
	if kind == fieldWorkerSource {
		column = 1
	}
	next := row + step
	if next < 0 {
		return int(fieldIsolated)
	}
	if next > last {
		return create
	}
	return leadFields + 2*next + column
}

// leadVerticalNeighbor handles vertical navigation among the top-level fields before workers.
func (f formState) leadVerticalNeighbor(step int, create int) int {
	next := f.focus + step
	if next < 0 {
		return f.focus
	}
	if next < leadFields {
		return next
	}
	if len(f.workers) == 0 {
		return create
	}
	return leadFields
}

// createVerticalNeighbor handles vertical navigation from the Create button.
func (f formState) createVerticalNeighbor(step int, lastWorker int) int {
	if step >= 0 {
		return f.focus
	}
	if len(f.workers) == 0 {
		return int(fieldIsolated)
	}
	return leadFields + 2*lastWorker
}

// addWorker appends a worker row with an unused default name and focuses it.
func (m model) addWorker() (tea.Model, tea.Cmd) {
	if len(m.form.workers) >= maxWorkers {
		return m.showError(fmt.Sprintf("A conversation has at most %d workers.", maxWorkers)), nil
	}
	name := fmt.Sprintf("Worker %d", len(m.form.workers)+1)
	m.form.workers = append(m.form.workers, workerRow{name: newNameInput(name)})
	m.form.resize(m.width, m.height)
	return m, m.form.setFocus(leadFields + 2*(len(m.form.workers)-1))
}

// removeWorker removes a worker row. At least one worker is kept unless open invite is enabled.
func (m model) removeWorker(row int) (tea.Model, tea.Cmd) {
	if len(m.form.workers) == 1 && !m.form.openInvite {
		return m.showError("A conversation needs at least one worker unless open invite is on."), nil
	}
	m.form.workers = append(m.form.workers[:row:row], m.form.workers[row+1:]...)
	m.form.resize(m.width, m.height)
	return m, m.form.setFocus(min(m.form.focus, m.form.fieldCount()-2))
}

// sourceName returns the plugin chosen by a source index, or "" for manual.
func sourceName(source int, plugins []string) string {
	if source <= 0 || source > len(plugins) {
		return ""
	}
	return plugins[source-1]
}

// sourceLabel shows a source index as its plugin name or "manual".
func sourceLabel(source int, plugins []string) string {
	if name := sourceName(source, plugins); name != "" {
		return name
	}
	return manualSource
}

// request validates the form and builds the create request and the plugin launches.
func (f formState) request(directory string, plugins []string) (CreateRequest, []slotLaunch, error) {
	brief := strings.TrimSpace(f.brief.Value())
	if brief == "" {
		return CreateRequest{}, nil, errors.New("write a brief first")
	}
	lead := strings.TrimSpace(f.leadName.Value())
	names := []string{lead}
	var launches []slotLaunch
	request := CreateRequest{
		Directory:  directory,
		Brief:      brief,
		Lead:       lead,
		Invitees:   []string{},
		OpenInvite: f.openInvite,
		Isolated:   f.isolated,
	}
	for _, row := range f.workers {
		name := strings.TrimSpace(row.name.Value())
		names = append(names, name)
		request.Invitees = append(request.Invitees, name)
		if plugin := sourceName(row.source, plugins); plugin != "" {
			launches = append(launches, slotLaunch{name: name, plugin: plugin})
		}
	}
	if len(request.Invitees) == 0 && !request.OpenInvite {
		return CreateRequest{}, nil, errors.New("add a worker or turn on open invite")
	}
	if err := checkNames(names); err != nil {
		return CreateRequest{}, nil, err
	}
	return request, launches, nil
}

// checkNames requires non-empty, distinct names that the human's name does not take.
func checkNames(names []string) error {
	seen := map[string]bool{}
	for _, name := range names {
		folded := foldName(name)
		switch {
		case name == "":
			return errors.New("every slot needs a name")
		case folded == foldName(humanName):
			return fmt.Errorf("the name %s belongs to you", humanName)
		case seen[folded]:
			return fmt.Errorf("the name %s is used twice", name)
		}
		seen[folded] = true
	}
	return nil
}

// submitForm creates the conversation and then launches every plugin slot.
func (m model) submitForm() (tea.Model, tea.Cmd) {
	request, launches, err := m.form.request(m.directory, m.plugins)
	if err != nil {
		return m.showError("Cannot create: " + err.Error()), nil
	}
	m.form.submitting = true
	m.status = "Creating the conversation."
	client, directory := m.client, m.directory
	return m, func() tea.Msg {
		created, err := client.Create(request)
		if err != nil {
			return createdMsg{err: err}
		}
		result := createdMsg{created: created}
		for _, slot := range launches {
			result.pluginSlots = append(result.pluginSlots, slot.name)
			_, err := client.Launch(LaunchRequest{
				Directory: directory, Conversation: created.Conversation,
				Name: slot.name, Plugin: slot.plugin,
			})
			if err != nil {
				result.launchFailure = append(result.launchFailure, slot.name+": "+describe(err))
			}
		}
		return result
	}
}

// onCreated keeps the manual slots' join codes and opens the new conversation.
func (m model) onCreated(msg createdMsg) (tea.Model, tea.Cmd) {
	m.form.submitting = false
	if msg.err != nil {
		return m.fail(msg.err), nil
	}
	launched := map[string]bool{}
	for _, name := range msg.pluginSlots {
		launched[foldName(name)] = true
	}
	codes := map[string]JoinInvitation{}
	for _, invitation := range msg.created.Invitations {
		// A launch reissues its slot's code, so only manual slots keep the create result.
		if !launched[foldName(invitation.Participant)] {
			codes[foldName(invitation.Participant)] = invitation
		}
	}
	m.invitations[msg.created.Conversation] = codes
	if msg.created.OpenInvite != nil {
		m.openInvites[msg.created.Conversation] = *msg.created.OpenInvite
	}
	next, command := m.openChat(msg.created.Conversation)
	m = next.(model)
	command = tea.Batch(command, m.loadList())
	promptCount := len(codes)
	if msg.created.OpenInvite != nil {
		promptCount++
	}
	if promptCount > 0 {
		m = m.openInvite("")
	}
	switch {
	case len(msg.launchFailure) > 0:
		m = m.showError("Created. Launch failed for " + cleanLine(strings.Join(msg.launchFailure, "; ")))
	case promptCount > 0:
		m = m.inform(fmt.Sprintf("Created. %d join prompt(s) to paste.", promptCount))
	default:
		m = m.showSuccess("Created. Plugins are starting.")
	}
	return m, command
}

// describe turns an error into one status line without sensitive detail.
func describe(err error) string {
	if errors.Is(err, errCoreUnreachable) {
		return "core not reachable"
	}
	return err.Error()
}

// formWidth returns the width of the centered form for a terminal width.
func formWidth(width int) int {
	return max(min(maxFormWidth, width-4), 40)
}

// formHelp returns the key hints for the bottom bar of the new chat form.
func (m model) formHelp() []hint {
	return []hint{{"↑↓", "move"}, {"tab", "next field"}, {"⏎", "new line in brief"}, {"← →", "how a worker joins"},
		{"ctrl+n", "add worker"}, {"ctrl+t", "teams"}, {"ctrl+s", "create"}, {"esc", "cancel"}}
}

// Form line targets that are not a focusable field.
const (
	formLineNone      = -1
	formLineAddWorker = -2
)

// formView draws the centered form and scrolls to keep the focused field visible.
func (m model) formView(height int) []string {
	lines, _, focusLine := m.formLayout()
	first := scrollFirst(len(lines), focusLine, height)
	return lines[first:min(first+height, len(lines))]
}

// formLayout draws every form line and returns, for each line, the field index a click on
// it focuses (or a formLine value), and the line that holds the focused field.
func (m model) formLayout() ([]string, []int, int) {
	f := m.form
	width := formWidth(m.width)
	margin := strings.Repeat(" ", max((m.width-width)/2, 0))
	title := brightStyle.Render("New chat")
	hint := dimStyle.Render("ctrl+s creates from any field")
	lines := []string{"", title + strings.Repeat(" ", max(width-ansi.StringWidth(title)-ansi.StringWidth(hint), 1)) + hint, ""}

	lines = append(lines, headStyle.Render("BRIEF")+"  "+dimStyle.Render("what should the team find out or do?"))
	focusLine := len(lines)
	border := borderStyle
	if kind, _ := f.field(f.focus); kind == fieldBrief {
		border = accentStyle
	}
	lines = append(lines, border.Render("┌"+strings.Repeat("─", width-2)+"┐"))
	for _, line := range strings.Split(f.brief.View(), "\n") {
		lines = append(lines, border.Render("│")+" "+pad(line, width-4)+" "+border.Render("│"))
	}
	lines = append(lines, border.Render("└"+strings.Repeat("─", width-2)+"┘"), "")
	fieldOf := make([]int, len(lines))
	for index := range fieldOf {
		fieldOf[index] = formLineNone
		if index >= focusLine && index < len(lines)-1 {
			fieldOf[index] = int(fieldBrief)
		}
	}

	lines = append(lines, m.teamHeading(),
		dimStyle.Render(fmt.Sprintf("  %-*s  %-8s  %s", nameFieldWidth, "NAME", "ROLE", "JOINS VIA")))
	fieldOf = append(fieldOf, formLineNone, formLineNone)
	if f.focus == int(fieldLeadName) {
		focusLine = len(lines)
	}
	lines = append(lines, m.leadLine(width))
	fieldOf = append(fieldOf, int(fieldLeadName))
	if f.focus == int(fieldOpenInvite) {
		focusLine = len(lines)
	}
	lines = append(lines, m.openInviteLine(width))
	fieldOf = append(fieldOf, int(fieldOpenInvite))
	if f.focus == int(fieldIsolated) {
		focusLine = len(lines)
	}
	lines = append(lines, m.isolatedLine(width))
	fieldOf = append(fieldOf, int(fieldIsolated))
	for row := range f.workers {
		if f.focus == leadFields+2*row || f.focus == leadFields+2*row+1 {
			focusLine = len(lines)
		}
		lines = append(lines, m.workerLine(row, width))
		fieldOf = append(fieldOf, leadFields+2*row)
	}
	addButton, _ := m.buttons(button{id: "add", label: "+ Add worker"})
	lines = append(lines, "  "+addButton+"   "+keyHints("ctrl+n", "add", "ctrl+d", "remove", "← →", "how it joins"), "")
	fieldOf = append(fieldOf, formLineAddWorker, formLineNone)

	lines = append(lines, m.createSummary()...)
	lines = append(lines, "")
	for len(fieldOf) < len(lines) {
		fieldOf = append(fieldOf, formLineNone)
	}
	actions, _ := m.formButtons()
	marker := "  "
	if kind, _ := f.field(f.focus); kind == fieldCreate {
		marker = accentStyle.Render("› ")
		focusLine = len(lines)
	}
	if f.submitting {
		actions = dimStyle.Render("Creating...")
	}
	lines = append(lines, marker+actions)
	fieldOf = append(fieldOf, f.fieldCount()-1)
	for index, line := range lines {
		lines[index] = margin + line
	}
	return lines, fieldOf, focusLine
}

// teamHeading draws the TEAM heading with the applied team's name, marked when it is the
// default. The name comes from a hand-editable file, so it is cleaned.
func (m model) teamHeading() string {
	heading := headStyle.Render("TEAM")
	if m.form.team == "" {
		return heading
	}
	heading += "  " + textStyle.Render(cleanLine(m.form.team))
	if book := m.teamsWindow.book; book != nil && book.Default == m.form.team {
		heading += dimStyle.Render(" (default)")
	}
	return heading
}

// formButtons draws the Create and Cancel buttons.
func (m model) formButtons() (string, []span) {
	return m.buttons(button{id: "create", label: "Create  ctrl+s", primary: true}, button{id: "cancel", label: "Cancel"})
}

// removeButton draws the button that removes a worker row.
func (m model) removeButton(row int) (string, []span) {
	if len(m.form.workers) < 2 && !m.form.openInvite {
		return "", nil
	}
	return m.buttons(button{id: fmt.Sprintf("remove:%d", row), label: "×"})
}

// formLeft returns the column where the centered form starts.
func formLeft(width int) int {
	return max((width-formWidth(width))/2, 0)
}

// sourceColumn is where a worker row's join source starts, counted from the form's left edge:
// marker, name field, gap, role, gap.
const sourceColumn = 2 + nameFieldWidth + 2 + 8 + 2

// createSummary says what pressing create will do: which plugins start and which join
// prompts the user gets to paste.
func (m model) createSummary() []string {
	f := m.form
	bar := accentStyle.Render("▎ ")
	lines := []string{bar + headStyle.Render("WHAT HAPPENS ON CREATE")}
	prompts := []string{roleStyle("lead").Render(cleanLine(strings.TrimSpace(f.leadName.Value())))}
	for _, row := range f.workers {
		name := cleanLine(strings.TrimSpace(row.name.Value()))
		if plugin := sourceName(row.source, m.plugins); plugin != "" {
			lines = append(lines, bar+roleStyle("worker").Render(cleanLine(plugin))+textStyle.Render(" starts ")+
				brightStyle.Render(name)+textStyle.Render(" right away."))
		} else {
			prompts = append(prompts, textStyle.Render(name))
		}
	}
	lines = append(lines, bar+textStyle.Render(fmt.Sprintf("You get %d join prompt(s) to paste: ", len(prompts)))+
		strings.Join(prompts, dimStyle.Render(", "))+textStyle.Render("."))
	if f.openInvite {
		lines = append(lines, bar+accentStyle.Render("Open invite on")+
			textStyle.Render(": one shared prompt works for everyone who joins while the chat is open."))
	}
	if f.isolated {
		lines = append(lines, bar+accentStyle.Render("Isolated tasks on")+
			textStyle.Render(": workers see only their own tasks, leader updates, and claimable pool tasks."))
	}
	return append(lines, bar+dimStyle.Render("Named slot codes work once and expire in one hour."))
}

// leadLine draws the lead's row. The lead always joins with a pasted join prompt.
func (m model) leadLine(width int) string {
	marker := "  "
	if m.form.focus == int(fieldLeadName) {
		marker = accentStyle.Render("› ")
	}
	return marker + pad(m.form.leadName.View(), nameFieldWidth) + "  " + dimStyle.Render(fmt.Sprintf("%-8s", "lead")) +
		"  " + dimStyle.Render("a chat you paste the prompt into")
}

// openInviteLine draws the toggle for a reusable room-level join code.
func (m model) openInviteLine(width int) string {
	focused := m.form.focus == int(fieldOpenInvite)
	marker := "  "
	if focused {
		marker = accentStyle.Render("› ")
	}
	state := "off"
	if m.form.openInvite {
		state = "on"
	}
	line := marker + pad(textStyle.Render("Open invite"), nameFieldWidth) + "  " +
		dimStyle.Render(fmt.Sprintf("%-8s", "anyone")) + "  " + choice(state, focused) + "  " +
		dimStyle.Render("one code works for everyone")
	if focused {
		return fill(line, width, colorSelect)
	}
	return line
}

// isolatedLine draws the toggle for isolated task lanes and claimable pool tasks.
func (m model) isolatedLine(width int) string {
	focused := m.form.focus == int(fieldIsolated)
	marker := "  "
	if focused {
		marker = accentStyle.Render("› ")
	}
	check, state := "[ ]", "off"
	if m.form.isolated {
		check, state = "[x]", "on"
	}
	line := marker + pad(textStyle.Render(check+" Isolated tasks"), nameFieldWidth) + "  " +
		dimStyle.Render(fmt.Sprintf("%-8s", "mode")) + "  " + choice(state, focused) + "  " +
		dimStyle.Render("workers see own tasks, claim pool tasks")
	if focused {
		return fill(line, width, colorSelect)
	}
	return line
}

// workerLine draws one worker row with its join source.
func (m model) workerLine(row int, width int) string {
	worker := m.form.workers[row]
	nameFocused := m.form.focus == leadFields+2*row
	sourceFocused := m.form.focus == leadFields+2*row+1
	marker := "  "
	if nameFocused || sourceFocused {
		marker = accentStyle.Render("› ")
	}
	note := ""
	if sourceName(worker.source, m.plugins) != "" {
		note = dimStyle.Render("starts on create")
	}
	line := marker + pad(worker.name.View(), nameFieldWidth) + "  " + dimStyle.Render(fmt.Sprintf("%-8s", "worker")) +
		"  " + choice(sourceLabel(worker.source, m.plugins), sourceFocused) + "  " + note
	if remove, _ := m.removeButton(row); remove != "" {
		line = pad(line, width-removeButtonWidth) + remove
	}
	if nameFocused || sourceFocused {
		return fill(line, width, colorSelect)
	}
	return line
}

// choice draws a value that left and right change, highlighted when focused.
func choice(value string, focused bool) string {
	if focused {
		return accentStyle.Render("‹ ") + brightStyle.Render(cleanLine(value)) + accentStyle.Render(" ›")
	}
	return dimStyle.Render("‹ ") + textStyle.Render(cleanLine(value)) + dimStyle.Render(" ›")
}

// scrollFirst returns the first of count lines to show in height rows around line focus.
func scrollFirst(count int, focus int, height int) int {
	if count <= height {
		return 0
	}
	return min(max(focus-height/2, 0), count-height)
}
