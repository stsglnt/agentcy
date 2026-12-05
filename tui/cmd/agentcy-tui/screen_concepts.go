package main

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// conceptTimeLayout formats the times in the concept details.
const conceptTimeLayout = "2006-01-02 15:04"

// conceptsEmpty is the text of the window when the chat has no concepts.
const conceptsEmpty = "No concepts yet. Ask the lead to export the work."

// conceptsState is the window that lists the curated concepts of the open chat, if open.
// The human reviews them there and verifies the ones that are right.
type conceptsState struct {
	open         bool
	conversation string
	loaded       bool
	items        []ConceptSummary
	selected     int
	// detail shows the selected concept in full, scrolled down by scroll lines.
	detail bool
	shown  *Concept
	scroll int
	// confirming asks the user to confirm the verification of the selected concept.
	confirming bool
	// verifying is the path of the concept being verified, or "".
	verifying string
}

// Messages that the concepts window commands send back to Update.
type (
	conceptsMsg struct {
		conversation string
		path         string
		list         ConceptList
		concept      Concept
		err          error
	}
	conceptVerifiedMsg struct {
		conversation string
		path         string
		concept      Concept
		err          error
	}
)

// openConcepts opens the concepts window of the open chat and loads its concepts.
func (m model) openConcepts() (tea.Model, tea.Cmd) {
	if m.chat.id == "" {
		return m, nil
	}
	m.concepts = conceptsState{open: true, conversation: m.chat.id}
	m.chat.input.Blur()
	return m, m.loadConcepts("")
}

// closeConcepts dismisses the concepts window and returns keys to the chat.
func (m model) closeConcepts() (tea.Model, tea.Cmd) {
	m.concepts = conceptsState{}
	return m.setChatFocus(m.chat.focus)
}

// loadConcepts lists the concepts of the window's chat in the background.
func (m model) loadConcepts(path string) tea.Cmd {
	request := ConceptsRequest{Directory: m.directory, Conversation: m.concepts.conversation, Path: path}
	client := m.client
	return func() tea.Msg {
		if request.Path != "" {
			concept, err := client.ConceptDetail(request)
			return conceptsMsg{conversation: request.Conversation, path: request.Path, concept: concept, err: err}
		}
		list, err := client.Concepts(request)
		return conceptsMsg{conversation: request.Conversation, list: list, err: err}
	}
}

// verifyConcept records the human's review of one concept in the background.
func (m model) verifyConcept(concept Concept) tea.Cmd {
	request := VerifyConceptRequest{Directory: m.directory, Conversation: m.concepts.conversation, Path: concept.Path, Revision: concept.Revision}
	client := m.client
	return func() tea.Msg {
		concept, err := client.VerifyConcept(request)
		return conceptVerifiedMsg{conversation: request.Conversation, path: request.Path, concept: concept, err: err}
	}
}

// onConcepts shows the loaded concepts and keeps the selection in range.
func (m model) onConcepts(msg conceptsMsg) model {
	if !m.concepts.open || msg.conversation != m.concepts.conversation {
		return m
	}
	if msg.path != "" {
		if !m.concepts.detail || m.concepts.items[m.concepts.selected].Path != msg.path {
			return m
		}
		if msg.err != nil {
			m.concepts.detail = false
			return m.fail(msg.err)
		}
		m.concepts.shown = &msg.concept
		return m.succeed()
	}
	m.concepts.loaded = true
	if msg.err != nil {
		return m.fail(msg.err)
	}
	m.concepts.items = msg.list.Concepts
	if len(m.concepts.items) == 0 {
		m.concepts.confirming, m.concepts.detail, m.concepts.shown = false, false, nil
	}
	m.concepts.selected = min(max(m.concepts.selected, 0), max(len(m.concepts.items)-1, 0))
	return m.succeed()
}

// onConceptVerified replaces the verified concept and confirms the verification.
func (m model) onConceptVerified(msg conceptVerifiedMsg) model {
	if !m.concepts.open || msg.conversation != m.concepts.conversation || msg.path != m.concepts.verifying {
		return m
	}
	m.concepts.verifying = ""
	if msg.err != nil {
		return m.fail(msg.err)
	}
	for index := range m.concepts.items {
		if m.concepts.items[index].Path == msg.path {
			m.concepts.items[index] = msg.concept.ConceptSummary
			break
		}
	}
	if m.concepts.shown != nil && m.concepts.shown.Path == msg.path {
		m.concepts.shown = &msg.concept
	}
	return m.succeed().showSuccess("Concept verified: " + msg.path)
}

// conceptsKey handles a key while the concepts window shows.
func (m model) conceptsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.concepts.confirming {
		m.concepts.confirming = false
		if key == "enter" && m.concepts.shown != nil {
			m.concepts.verifying = m.concepts.shown.Path
			return m, m.verifyConcept(*m.concepts.shown)
		}
		return m, nil
	}
	switch key {
	case "esc":
		if m.concepts.detail {
			m.concepts.detail, m.concepts.shown = false, nil
			return m, nil
		}
		return m.closeConcepts()
	case "up", "k", "down", "j", "pgup", "pgdown":
		m.moveConcepts(key)
	case "enter":
		if !m.concepts.detail && len(m.concepts.items) > 0 {
			return m.showConcept()
		}
	case "r":
		if m.concepts.detail {
			return m.showConcept()
		}
		return m, m.loadConcepts("")
	case "v":
		if m.concepts.shown != nil && m.concepts.verifying == "" {
			m.concepts.confirming = true
		}
	}
	return m, nil
}

// showConcept reads the selected concept before the human can verify it.
func (m model) showConcept() (model, tea.Cmd) {
	m.concepts.detail, m.concepts.shown, m.concepts.scroll = true, nil, 0
	return m, m.loadConcepts(m.concepts.items[m.concepts.selected].Path)
}

// moveConcepts moves the list selection, or scrolls the detail view, for a key.
func (m *model) moveConcepts(key string) {
	step := 1
	switch key {
	case "up", "k":
		step = -1
	case "pgup":
		step = -m.conceptsRows()
	case "pgdown":
		step = m.conceptsRows()
	}
	if m.concepts.detail {
		m.scrollConceptDetail(step)
		return
	}
	m.concepts.selected = min(max(m.concepts.selected+step, 0), max(len(m.concepts.items)-1, 0))
}

// scrollConceptDetail scrolls the detail view by step lines and keeps it in range.
func (m *model) scrollConceptDetail(step int) {
	width := m.conceptsWidth()
	limit := max(len(m.conceptDetailLines(width))-m.conceptsRows(), 0)
	m.concepts.scroll = min(max(m.concepts.scroll+step, 0), limit)
}

// conceptsHelp lists the keys of the concepts window.
func (m model) conceptsHelp() []hint {
	switch {
	case m.concepts.confirming:
		return []hint{{"⏎", "verify"}, {"esc", "cancel"}}
	case m.concepts.detail:
		return []hint{{"↑↓", "scroll"}, {"v", "verify"}, {"r", "refresh"}, {"esc", "back"}}
	}
	return []hint{{"↑↓", "choose"}, {"⏎", "details"}, {"r", "refresh"}, {"esc", "close"}}
}

// conceptsRows returns how many content rows the window shows above its footer.
func (m model) conceptsRows() int {
	bodyHeight := max(m.height-2, 1)
	// The border and the blank rows inside it take 4 rows, the footer 2, the
	// confirmation up to 5.
	return max(bodyHeight-4-2-5, 3)
}

// conceptsLines draws the content of the concepts window: the list or the details, then
// the confirmation or progress text and the keys.
func (m model) conceptsLines(width int) []string {
	var lines []string
	switch {
	case !m.concepts.loaded:
		lines = append(lines, dimStyle.Render("Loading concepts."))
	case len(m.concepts.items) == 0:
		lines = append(lines, dimStyle.Render(conceptsEmpty))
	case m.concepts.detail:
		detail := m.conceptDetailLines(width)
		start := min(m.concepts.scroll, max(len(detail)-1, 0))
		lines = append(lines, detail[start:min(start+m.conceptsRows(), len(detail))]...)
	default:
		lines = append(lines, m.conceptRows(width)...)
	}
	if m.concepts.verifying != "" {
		lines = append(lines, "", warnStyle.Render("Verifying "+cleanLine(m.concepts.verifying)+"."))
	}
	if m.concepts.confirming {
		concept := m.concepts.shown
		lines = append(lines, "", warnStyle.Render("Verify and mark stable?"))
		description := "Records your review of " + concept.Path + " now. A draft becomes stable; a deprecated concept stays deprecated. A later change of its text makes it unverified again."
		for _, line := range wrapLines(description, width-4, "") {
			lines = append(lines, textStyle.Render(line))
		}
	}
	return append(lines, "", keyHints(hintPairs(m.conceptsHelp())...))
}

// conceptRows draws the visible part of the list, one row per concept, keeping the
// selected row in view.
func (m model) conceptRows(width int) []string {
	rows := m.conceptsRows()
	first := max(m.concepts.selected-rows+1, 0)
	newest := m.newestConcept()
	var lines []string
	for index := first; index < len(m.concepts.items) && index < first+rows; index++ {
		lines = append(lines, m.conceptRow(index, index == newest, width))
	}
	return lines
}

// newestConcept returns the index of the concept updated last, or -1 without concepts.
func (m model) newestConcept() int {
	newest := -1
	for index, concept := range m.concepts.items {
		if newest < 0 || concept.Updated > m.concepts.items[newest].Updated {
			newest = index
		}
	}
	return newest
}

// conceptRow draws one concept: its path, title, type, status and trust. A stale
// concept, and a draft that the human has not verified, show in the warning color, and
// the newest concept has a mark.
func (m model) conceptRow(index int, newest bool, width int) string {
	concept := m.concepts.items[index]
	mark := " "
	if newest {
		mark = accentStyle.Render("*")
	}
	text := cleanLine(concept.Path) + "  " + cleanLine(concept.Title) + " · " + cleanLine(concept.Type) + " · " +
		cleanLine(concept.Status) + " · " + cleanLine(concept.Trust)
	if concept.Stale {
		text += " · stale"
	}
	text = ansi.Truncate(text, max(width-6, 1), "…")
	style := textStyle
	if concept.Stale || (concept.Status == "draft" && concept.Trust != "human-reviewed") {
		style = warnStyle
	}
	selection := " "
	if index == m.concepts.selected {
		selection = accentStyle.Render("▎")
	}
	return selection + mark + style.Render(text)
}

// conceptDetailLines draws every field of the selected concept, wrapped to the window.
func (m model) conceptDetailLines(width int) []string {
	if m.concepts.shown == nil {
		return []string{dimStyle.Render("Loading concept.")}
	}
	concept := *m.concepts.shown
	inner := width - 4
	var lines []string
	add := func(style func(...string) string, text string, indent string) {
		for _, line := range wrapLines(text, inner, indent) {
			lines = append(lines, style(line))
		}
	}
	add(brightStyle.Render, concept.Title, "")
	add(dimStyle.Render, concept.Path, "")
	add(textStyle.Render, "Type: "+cleanLine(concept.Type)+" · Status: "+concept.Status+" · Trust: "+concept.Trust, "")
	if concept.Stale {
		add(warnStyle.Render, "Stale: the cited lines changed in "+cleanLine(strings.Join(concept.StaleSources, ", "))+". Ask the lead to update it before verifying.", "")
	}
	if concept.Description != nil {
		add(textStyle.Render, "Description: "+cleanLine(*concept.Description), "")
	}
	if len(concept.Tags) > 0 {
		add(textStyle.Render, "Tags: "+cleanLine(strings.Join(concept.Tags, ", ")), "")
	}
	if concept.SupersededBy != nil {
		add(textStyle.Render, "Superseded by: "+cleanLine(*concept.SupersededBy), "")
	}
	author := cleanLine(concept.Author)
	if concept.AuthorModel != nil {
		author += " (" + cleanLine(*concept.AuthorModel) + ")"
	}
	add(textStyle.Render, "Author: "+author, "")
	add(dimStyle.Render, "Text changed "+conceptTime(concept.Generated)+" · Saved "+conceptTime(concept.Updated), "")
	lines = append(lines, "", headStyle.Render("Body"))
	add(textStyle.Render, concept.Body, "")
	lines = append(lines, "", headStyle.Render("Sources"))
	for _, source := range concept.Sources {
		add(textStyle.Render, conceptSourceLine(source), "")
		if source.Excerpt != nil {
			add(dimStyle.Render, *source.Excerpt, "    ")
		}
	}
	lines = append(lines, "", headStyle.Render("Verifications"))
	if len(concept.Verifications) == 0 {
		lines = append(lines, dimStyle.Render("Not verified yet."))
	}
	for _, verification := range concept.Verifications {
		text := cleanLine(verification.By) + " at " + conceptTime(verification.At)
		if verification.Revision != concept.Revision {
			text += " (previous revision)"
		}
		add(textStyle.Render, text, "")
	}
	return lines
}

// conceptSourceLine describes one source on one line: its ID, then the message or the
// resource and commit, and whether the core checked a file quote against the repository.
func conceptSourceLine(source ConceptSource) string {
	line := "[" + cleanLine(source.ID) + "] "
	switch {
	case source.Message != nil:
		line += fmt.Sprintf("message %d", *source.Message)
	case source.Resource != nil:
		line += cleanLine(*source.Resource)
	}
	if source.Commit != nil {
		line += " at commit " + cleanLine(*source.Commit)
	}
	if source.Resource != nil {
		if source.Checked {
			line += " · checked"
		} else {
			line += " · unchecked"
		}
	}
	return line
}

// conceptTime formats Unix seconds in local time.
func conceptTime(unix int64) string {
	return time.Unix(unix, 0).Format(conceptTimeLayout)
}

// conceptsMaxWidth is the widest the concepts window gets. It is wider than other popups,
// because a row shows five fields and the details show a document.
const conceptsMaxWidth = 100

// conceptsWidth returns the width of the concepts window for the terminal.
func (m model) conceptsWidth() int {
	return min(max(m.width-8, 24), conceptsMaxWidth)
}

// conceptsLayout returns the concepts window box and its top row, left column and width
// in the body.
func (m model) conceptsLayout(bodyHeight int) ([]string, int, int, int) {
	width := m.conceptsWidth()
	box := framedBox(" Concepts ", accentStyle, m.conceptsLines(width), width)
	return box, max((bodyHeight-len(box))/2, 0), max((m.width-width)/2, 0), width
}

// drawConcepts places the concepts window in the middle of the body.
func (m model) drawConcepts(body []string) []string {
	box, row, col, _ := m.conceptsLayout(len(body))
	return overlay(body, box, row, col, m.width)
}

// clickConcepts selects the concept row under a click in the list. The rows start after
// the top border and the blank line under it.
func (m model) clickConcepts(x int, row int, bodyHeight int) (tea.Model, tea.Cmd) {
	box, top, left, width := m.conceptsLayout(bodyHeight)
	if m.concepts.detail || m.concepts.confirming || x < left || x >= left+width || row < top || row >= top+len(box) {
		return m, nil
	}
	first := max(m.concepts.selected-m.conceptsRows()+1, 0)
	index := first + row - top - 2
	if index >= first && index < len(m.concepts.items) && index < first+m.conceptsRows() {
		m.concepts.selected = index
	}
	return m, nil
}

// wheelConcepts moves the list selection or scrolls the details for a wheel step.
func (m model) wheelConcepts(step int) model {
	if m.concepts.detail {
		m.scrollConceptDetail(step * wheelLines)
		return m
	}
	m.concepts.selected = min(max(m.concepts.selected+step, 0), max(len(m.concepts.items)-1, 0))
	return m
}
