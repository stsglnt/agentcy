package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// maxGroupNameLength matches the core's repository group name limit.
	maxGroupNameLength = 80
	// kbUnavailableText is shown when talking to a core that does not support KB actions.
	kbUnavailableText = "Knowledge base unavailable"
	// kbHeaderRows is the number of fixed header rows above the KB body (title, toolbar, rule).
	kbHeaderRows = 3
)

// kbState holds the Knowledge Base & Federation view and its repository group editor modal.
type kbState struct {
	repo         string
	repoKey      string
	group        string
	claims       []KBClaim
	gaps         []KBGap
	loaded       bool
	loading      bool
	acting       bool
	unavailable  bool
	errDetail    string
	selected     int
	detailScroll int
	returnTo     screen
	editingGroup bool
	groupInput   textinput.Model
}

// Messages returned by Knowledge Base operator commands.
type (
	kbListMsg struct {
		result KBListResult
		err    error
	}
	kbApprovedMsg struct {
		claimID string
		result  KBApproveResult
		err     error
	}
	kbRejectedMsg struct {
		claimID string
		result  KBRejectResult
		err     error
	}
	kbGroupUpdatedMsg struct {
		result RepoGroupResult
		err    error
	}
)

// newKB returns an initialized Knowledge Base screen state.
func newKB() kbState {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "Group name (empty clears group)"
	input.CharLimit = maxGroupNameLength
	return kbState{groupInput: input}
}

// openKB opens the Knowledge Base screen and loads claims and open knowledge gaps.
func (m model) openKB() (tea.Model, tea.Cmd) {
	if m.screen != screenKB {
		m.kb.returnTo = m.screen
	}
	m.screen = screenKB
	m.kb.editingGroup = false
	m.kb.groupInput.Blur()
	m.chat.input.Blur()
	m.search.input.Blur()
	m.status = ""
	m.resizeInputs()
	return m.loadKB()
}

// closeKB returns to the chat or home screen that opened the Knowledge Base view.
func (m model) closeKB() (tea.Model, tea.Cmd) {
	m.kb.editingGroup = false
	m.kb.groupInput.Blur()
	if m.kb.returnTo == screenChat && m.chat.id != "" {
		m.screen = screenChat
		var refresh tea.Cmd
		m, refresh = m.refreshChat()
		next, focusCmd := m.setChatFocus(m.chat.focus)
		return next, tea.Batch(focusCmd, refresh, m.loadList())
	}
	m.screen = screenHome
	return m, m.loadList()
}

// loadKB fetches the repository's claims and knowledge gaps unless a fetch is in flight.
func (m model) loadKB() (model, tea.Cmd) {
	if m.kb.loading {
		return m, nil
	}
	m.kb.loading = true
	request := KBListRequest{Directory: m.directory, IncludeStale: true}
	client := m.client
	return m, func() tea.Msg {
		result, err := client.KBList(request)
		return kbListMsg{result: result, err: err}
	}
}

// isKBSchemaUnavailable reports whether an error indicates an older core without KB support.
func isKBSchemaUnavailable(err error) bool {
	var coreErr *CoreError
	return errors.As(err, &coreErr) && coreErr.Message == invalidArgumentsError
}

// onKBList updates the Knowledge Base state from an operator_kb_list response.
func (m model) onKBList(msg kbListMsg) model {
	m.kb.loading = false
	if msg.err != nil {
		return m.onKBListError(msg.err)
	}
	m.kb.unavailable = false
	m.kb.errDetail = ""
	m.kb.loaded = true
	m.kb.repo = msg.result.Repo
	m.kb.repoKey = msg.result.RepoKey
	m.kb.group = msg.result.Group
	m.kb.claims = msg.result.Claims
	m.kb.gaps = msg.result.Gaps
	m.clampKBSelection()
	return m.succeed()
}

// onKBListError records graceful fallback state when the KB cannot be loaded.
func (m model) onKBListError(err error) model {
	m.kb.loaded = true
	m.kb.unavailable = true
	if errors.Is(err, errCoreUnreachable) {
		m.kb.errDetail = "Core is not reachable."
		return m.fail(err)
	}
	if isKBSchemaUnavailable(err) {
		m.kb.errDetail = "The running core does not support the knowledge base yet."
		return m
	}
	m.kb.errDetail = cleanLine(err.Error())
	return m
}

// clampKBSelection keeps the selected claim index within the loaded slice bounds.
func (m *model) clampKBSelection() {
	if len(m.kb.claims) == 0 {
		m.kb.selected = 0
		m.kb.detailScroll = 0
		return
	}
	m.kb.selected = min(max(m.kb.selected, 0), len(m.kb.claims)-1)
}

// selectedKBClaim returns the currently selected claim, or false when no claims exist.
func (m model) selectedKBClaim() (KBClaim, bool) {
	if m.kb.selected < 0 || m.kb.selected >= len(m.kb.claims) {
		return KBClaim{}, false
	}
	return m.kb.claims[m.kb.selected], true
}

// moveKBSelection moves the selected claim by delta and resets the detail scroll.
func (m *model) moveKBSelection(delta int) {
	if len(m.kb.claims) == 0 {
		return
	}
	next := min(max(m.kb.selected+delta, 0), len(m.kb.claims)-1)
	if next != m.kb.selected {
		m.kb.selected = next
		m.kb.detailScroll = 0
	}
}

// scrollKBDetail shifts the selected claim detail scroll offset within valid bounds.
func (m *model) scrollKBDetail(delta int) {
	claim, ok := m.selectedKBClaim()
	if !ok {
		m.kb.detailScroll = 0
		return
	}
	_, center, _ := m.columnWidths()
	bodyHeight := max(m.height-2, 1)
	_, detailHeight := kbSectionHeights(max(bodyHeight-kbHeaderRows, 1), len(m.kb.gaps))
	total := len(m.kbClaimDetailLines(claim, center))
	maxScroll := max(total-detailHeight, 0)
	m.kb.detailScroll = min(max(m.kb.detailScroll+delta, 0), maxScroll)
}

// kbKey handles key presses while the Knowledge Base screen is active.
func (m model) kbKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.kbNavigateKey(key) {
		return m, nil
	}
	switch key {
	case "esc":
		return m.closeKB()
	case "a":
		return m.approveSelectedClaim()
	case "x":
		return m.rejectSelectedClaim()
	case "g":
		return m.startEditGroup()
	case "r":
		m = m.inform("Refreshing knowledge base.")
		return m.loadKB()
	}
	return m, nil
}

// kbNavigateKey moves claim selection or scrolls claim details for navigation keys.
func (m *model) kbNavigateKey(key string) bool {
	switch key {
	case "up", "k":
		m.moveKBSelection(-1)
		return true
	case "down", "j":
		m.moveKBSelection(1)
		return true
	case "pgup", "[":
		m.scrollKBDetail(-scrollPageSize)
		return true
	case "pgdown", "]":
		m.scrollKBDetail(scrollPageSize)
		return true
	}
	return false
}

// approveSelectedClaim sends operator_kb_approve for the currently selected claim.
func (m model) approveSelectedClaim() (tea.Model, tea.Cmd) {
	if m.kb.unavailable || m.kb.acting {
		return m, nil
	}
	claim, ok := m.selectedKBClaim()
	if !ok {
		return m.inform("No claim selected to approve."), nil
	}
	m.kb.acting = true
	request := KBApproveRequest{Directory: m.directory, ClaimID: claim.ID}
	client := m.client
	return m.inform("Publishing claim " + cleanLine(claim.ID) + "."), func() tea.Msg {
		result, err := client.KBApprove(request)
		return kbApprovedMsg{claimID: claim.ID, result: result, err: err}
	}
}

// rejectSelectedClaim sends operator_kb_reject for the currently selected claim.
func (m model) rejectSelectedClaim() (tea.Model, tea.Cmd) {
	if m.kb.unavailable || m.kb.acting {
		return m, nil
	}
	claim, ok := m.selectedKBClaim()
	if !ok {
		return m.inform("No claim selected to reject."), nil
	}
	m.kb.acting = true
	request := KBRejectRequest{Directory: m.directory, ClaimID: claim.ID}
	client := m.client
	return m.inform("Rejecting claim " + cleanLine(claim.ID) + "."), func() tea.Msg {
		result, err := client.KBReject(request)
		return kbRejectedMsg{claimID: claim.ID, result: result, err: err}
	}
}

// onKBApproved handles the response of operator_kb_approve and reloads the KB list.
func (m model) onKBApproved(msg kbApprovedMsg) (tea.Model, tea.Cmd) {
	m.kb.acting = false
	if msg.err != nil {
		return m.failKBAction(msg.err), nil
	}
	notice := "Published claim " + cleanLine(msg.claimID) + "."
	if msg.result.TargetPath != "" {
		notice = fmt.Sprintf("Published claim %s to %s.", cleanLine(msg.claimID), cleanLine(msg.result.TargetPath))
	}
	m = m.showSuccess(notice)
	return m.loadKB()
}

// onKBRejected handles the response of operator_kb_reject and reloads the KB list.
func (m model) onKBRejected(msg kbRejectedMsg) (tea.Model, tea.Cmd) {
	m.kb.acting = false
	if msg.err != nil {
		return m.failKBAction(msg.err), nil
	}
	m = m.showSuccess("Rejected claim " + cleanLine(msg.claimID) + ".")
	return m.loadKB()
}

// failKBAction surfaces a KB mutation failure cleanly, handling older cores without schema support.
func (m model) failKBAction(err error) model {
	if isKBSchemaUnavailable(err) {
		m.kb.unavailable = true
		m.kb.errDetail = "The running core does not support the knowledge base yet."
		return m.showError(kbUnavailableText)
	}
	return m.fail(err)
}

// startEditGroup opens the repository group editor modal pre-filled with the current group.
func (m model) startEditGroup() (tea.Model, tea.Cmd) {
	if m.kb.unavailable || m.kb.acting {
		return m, nil
	}
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "Group name (empty clears group)"
	input.CharLimit = maxGroupNameLength
	input.SetValue(cleanLine(m.kb.group))
	input.CursorEnd()
	m.kb.groupInput = input
	m.kb.editingGroup = true
	m.resizeInputs()
	return m, m.kb.groupInput.Focus()
}

// kbGroupKey handles keys inside the repository group editor modal.
func (m model) kbGroupKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.kb.editingGroup = false
		m.kb.groupInput.Blur()
		return m, nil
	case "enter":
		return m.submitRepoGroup()
	}
	var command tea.Cmd
	m.kb.groupInput, command = m.kb.groupInput.Update(msg)
	return m, command
}

// submitRepoGroup sends operator_repo_group with the trimmed group name.
func (m model) submitRepoGroup() (tea.Model, tea.Cmd) {
	group := strings.TrimSpace(m.kb.groupInput.Value())
	m.kb.editingGroup = false
	m.kb.groupInput.Blur()
	m.kb.acting = true
	request := RepoGroupRequest{Directory: m.directory, Group: group}
	client := m.client
	return m.inform("Updating repository group."), func() tea.Msg {
		result, err := client.RepoGroup(request)
		return kbGroupUpdatedMsg{result: result, err: err}
	}
}

// onKBGroupUpdated applies the updated group name and refreshes the federated KB list.
func (m model) onKBGroupUpdated(msg kbGroupUpdatedMsg) (tea.Model, tea.Cmd) {
	m.kb.acting = false
	if msg.err != nil {
		return m.failKBAction(msg.err), nil
	}
	m.kb.group = msg.result.Group
	if msg.result.Repo != "" {
		m.kb.repo = msg.result.Repo
	}
	notice := "Repository group cleared."
	if msg.result.Group != "" {
		notice = "Repository group set to " + cleanLine(msg.result.Group) + "."
	}
	m = m.showSuccess(notice)
	return m.loadKB()
}

// kbHelp returns the bottom-bar key hints for the Knowledge Base screen.
func (m model) kbHelp() []hint {
	if m.kb.editingGroup {
		return []hint{{"⏎", "save group"}, {"esc", "cancel"}}
	}
	return []hint{
		{"j/k", "select"}, {"a", "approve md"}, {"x", "reject"},
		{"g", "set group"}, {"r", "refresh"}, {"esc", "back"},
	}
}

// kbRepoName returns the sanitized display name for the current repository.
func (m model) kbRepoName() string {
	if name := cleanLine(strings.TrimSpace(m.kb.repo)); name != "" {
		return name
	}
	if base := cleanLine(filepath.Base(m.directory)); base != "" && base != "." && base != "/" {
		return base
	}
	return cleanLine(m.directory)
}

// kbToolbarButtons draws the clickable toolbar buttons on the Knowledge Base header.
func (m model) kbToolbarButtons() (string, []span) {
	return m.buttons(
		button{id: "kb-approve", label: "Approve (a)", primary: len(m.kb.claims) > 0 && !m.kb.unavailable},
		button{id: "kb-reject", label: "Reject (x)"},
		button{id: "kb-group", label: "Group (g)"},
		button{id: "kb-refresh", label: "Refresh (r)"},
	)
}

// kbHeaderLines builds the fixed 3-row header of the Knowledge Base screen.
func (m model) kbHeaderLines(width int) []string {
	groupBadge := tag("NO GROUP", colorDim)
	if group := cleanLine(strings.TrimSpace(m.kb.group)); group != "" {
		groupBadge = badge("GROUP: "+group, colorAccent)
	}
	title := " " + brightStyle.Render("KNOWLEDGE BASE") + "  " +
		textStyle.Render(m.kbRepoName()) + "  " + groupBadge
	buttons, _ := m.kbToolbarButtons()
	return []string{title, " " + buttons, rule(width)}
}

// kbSectionHeights computes the row budget for the claims list and detail pane.
func kbSectionHeights(contentHeight int, gapCount int) (int, int) {
	gapRows := 0
	if gapCount > 0 {
		gapRows = min(gapCount, 4) + 2
	}
	avail := max(contentHeight-gapRows-2, 2)
	listHeight := max(avail*42/100, 3)
	if listHeight > avail-2 {
		listHeight = max(avail/2, 1)
	}
	detailHeight := max(avail-listHeight, 1)
	return listHeight, detailHeight
}

// kbView draws the Knowledge Base & Federation view in the center column.
func (m model) kbView(width int, height int) []string {
	lines := m.kbHeaderLines(width)
	contentHeight := max(height-len(lines), 1)
	if !m.kb.loaded && m.kb.loading {
		return append(lines, " "+dimStyle.Render("Loading knowledge base…"))
	}
	if m.kb.unavailable {
		return append(lines, m.kbUnavailableLines(width)...)
	}
	if len(m.kb.claims) == 0 && len(m.kb.gaps) == 0 {
		return append(lines, m.kbEmptyLines()...)
	}
	if len(m.kb.claims) == 0 {
		lines = append(lines, " "+dimStyle.Render("No verified claims recorded yet."), "")
		return append(lines, m.kbGapLines(width, max(contentHeight-2, 1))...)
	}
	return append(lines, m.kbPopulatedLines(width, contentHeight)...)
}

// kbUnavailableLines renders the graceful fallback when the core does not support KB actions.
func (m model) kbUnavailableLines(width int) []string {
	lines := []string{
		"",
		" " + warnStyle.Render(kbUnavailableText),
	}
	if m.kb.errDetail != "" {
		lines = append(lines, "")
		for _, line := range wrapLines(m.kb.errDetail, max(width-2, 10), " ") {
			lines = append(lines, dimStyle.Render(line))
		}
	}
	return append(lines, "", " "+dimStyle.Render("Press r to retry or esc to go back."))
}

// kbEmptyLines renders the empty state when no claims or knowledge gaps exist yet.
func (m model) kbEmptyLines() []string {
	return []string{
		"",
		" " + brightStyle.Render("No verified claims or open knowledge gaps yet."),
		"",
		" " + dimStyle.Render("Agents populate Tier 1 claims with record_finding and request_kb."),
		" " + dimStyle.Render("Press g to join a cross-repo federation group."),
	}
}

// kbPopulatedLines draws the claims list, selected claim details, and open knowledge gaps.
func (m model) kbPopulatedLines(width int, contentHeight int) []string {
	listHeight, detailHeight := kbSectionHeights(contentHeight, len(m.kb.gaps))
	lines := make([]string, 0, contentHeight)
	first := scrollFirst(len(m.kb.claims), m.kb.selected, listHeight)
	for offset := 0; offset < listHeight; offset++ {
		index := first + offset
		if index >= len(m.kb.claims) {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, m.kbClaimRow(m.kb.claims[index], index == m.kb.selected, index, width))
	}
	if claim, ok := m.selectedKBClaim(); ok {
		lines = append(lines, kbDivider("Claim "+cleanLine(claim.ID), width))
		detail := m.kbClaimDetailLines(claim, width)
		maxScroll := max(len(detail)-detailHeight, 0)
		start := min(max(m.kb.detailScroll, 0), maxScroll)
		end := min(start+detailHeight, len(detail))
		lines = append(lines, detail[start:end]...)
	}
	if len(m.kb.gaps) > 0 {
		gapBudget := max(contentHeight-len(lines), 2)
		lines = append(lines, m.kbGapLines(width, gapBudget)...)
	}
	return lines
}

// kbDivider draws a horizontal section divider with an inline title.
func kbDivider(title string, width int) string {
	label := " " + title + " "
	fillWidth := max(width-ansi.StringWidth(label)-3, 0)
	return borderStyle.Render("───") + headStyle.Render(label) + borderStyle.Render(strings.Repeat("─", fillWidth))
}

// kbTierBadgeText returns the canonical plain-text tier/status badge for a claim.
func kbTierBadgeText(claim KBClaim) string {
	switch claim.Status {
	case "contested":
		return "[CONTESTED]"
	case "stale":
		return "[STALE]"
	}
	switch claim.Tier {
	case "pending_publish":
		return "[PENDING MD]"
	case "published":
		return "[PUBLISHED]"
	case "rejected":
		return "[REJECTED]"
	default:
		return "[LIVE]"
	}
}

// kbTierBadge renders a styled tier/status badge for a claim.
func kbTierBadge(claim KBClaim) string {
	label := kbTierBadgeText(claim)
	switch label {
	case "[CONTESTED]":
		return warnStyle.Bold(true).Render(label)
	case "[STALE]":
		return warnStyle.Render(label)
	case "[PENDING MD]":
		return accentStyle.Bold(true).Render(label)
	case "[PUBLISHED]":
		return okStyle.Bold(true).Render(label)
	case "[REJECTED]":
		return dimStyle.Render(label)
	default:
		return okStyle.Render(label)
	}
}

// kbCitationSummary formats the primary verified file:line citation for a claim.
func kbCitationSummary(evidence []KBEvidence) string {
	if len(evidence) == 0 {
		return "no citation"
	}
	first := evidence[0]
	path := cleanLine(first.Path)
	citation := formatLineRange(path, first.StartLine, first.EndLine)
	if len(evidence) > 1 {
		citation += fmt.Sprintf(" (+%d)", len(evidence)-1)
	}
	return citation
}

// formatLineRange renders path:start-end (or path:start for a single line).
func formatLineRange(path string, start int, end int) string {
	if start <= 0 {
		return path
	}
	if end > start {
		return fmt.Sprintf("%s:%d-%d", path, start, end)
	}
	return fmt.Sprintf("%s:%d", path, start)
}

// kbRepoScope formats the sanitized repo and scope label for a claim.
func kbRepoScope(repo string, scope string) string {
	cleanRepo := cleanLine(strings.TrimSpace(repo))
	cleanScope := cleanLine(strings.TrimSpace(scope))
	if cleanRepo != "" && cleanScope != "" {
		return cleanRepo + "/" + cleanScope
	}
	if cleanScope != "" {
		return cleanScope
	}
	return cleanRepo
}

// kbClaimRow renders one compact row in the Knowledge Base claims list.
func (m model) kbClaimRow(claim KBClaim, selected bool, index int, width int) string {
	badgeText := kbTierBadge(claim)
	kind := cleanLine(claim.Kind)
	if kind == "" {
		kind = "fact"
	}
	scope := ansi.Truncate(kbRepoScope(claim.Repo, claim.Scope), 24, "…")
	citeLimit := max(min(width/3, 44), 20)
	cite := ansi.Truncate(kbCitationSummary(claim.Evidence), citeLimit, "…")
	prefix := badgeText + " " + dimStyle.Render(kind) + " " + accentStyle.Render(scope) + "  "
	suffix := "  " + dimStyle.Render(cite)
	claimRoom := max(width-2-ansi.StringWidth(prefix)-ansi.StringWidth(suffix), 10)
	text := ansi.Truncate(cleanLine(claim.Claim), claimRoom, "…")
	row := prefix + textStyle.Render(text) + suffix
	switch {
	case selected:
		return fill(accentStyle.Render("▎")+row, width, colorSelect)
	case m.hover == fmt.Sprintf("kb-claim:%d", index):
		return fill(dimStyle.Render("▎")+row, width, colorBand)
	default:
		return " " + row
	}
}

// kbClaimDetailLines renders full sanitized metadata, text, and evidence citations for one claim.
func (m model) kbClaimDetailLines(claim KBClaim, width int) []string {
	kind := cleanLine(claim.Kind)
	if kind == "" {
		kind = "fact"
	}
	header := fmt.Sprintf(" %s  %s  %s",
		kbTierBadge(claim),
		tag(strings.ToUpper(kind), colorAccent),
		brightStyle.Render(kbRepoScope(claim.Repo, claim.Scope)),
	)
	meta := kbClaimMeta(claim)
	lines := []string{header}
	if meta != "" {
		for _, line := range wrapLines(meta, max(width-2, 10), " ") {
			lines = append(lines, dimStyle.Render(line))
		}
	}
	for _, line := range wrapLines(claim.Claim, max(width-2, 10), " ") {
		lines = append(lines, textStyle.Render(line))
	}
	if len(claim.Evidence) > 0 {
		lines = append(lines, " "+headStyle.Render("VERIFIED EVIDENCE"))
		for _, item := range claim.Evidence {
			lines = append(lines, kbEvidenceLines(item, width)...)
		}
	}
	return lines
}

// kbClaimMeta summarizes author, target note path, and conflict links for a claim.
func kbClaimMeta(claim KBClaim) string {
	var parts []string
	if author := cleanLine(strings.TrimSpace(claim.Author)); author != "" {
		parts = append(parts, "Author: "+author)
	}
	if target := cleanLine(strings.TrimSpace(claim.TargetPath)); target != "" {
		parts = append(parts, "Target: "+target)
	}
	if contradicts := cleanLine(strings.TrimSpace(claim.ContradictsID)); contradicts != "" {
		parts = append(parts, "Contradicts: "+contradicts)
	}
	if supersedes := cleanLine(strings.TrimSpace(claim.SupersedesID)); supersedes != "" {
		parts = append(parts, "Supersedes: "+supersedes)
	}
	return strings.Join(parts, "  ·  ")
}

// kbEvidenceLines formats one evidence citation and its sanitized excerpt.
func kbEvidenceLines(item KBEvidence, width int) []string {
	loc := formatLineRange(cleanLine(item.Path), item.StartLine, item.EndLine)
	if repo := cleanLine(strings.TrimSpace(item.Repo)); repo != "" {
		loc = repo + ":" + loc
	}
	if commit := cleanLine(strings.TrimSpace(item.Commit)); commit != "" {
		if len(commit) > 10 {
			commit = commit[:10]
		}
		loc += " @" + commit
	}
	lines := []string{"  " + accentStyle.Render("• "+loc)}
	if strings.TrimSpace(item.Excerpt) != "" {
		for _, line := range wrapLines(item.Excerpt, max(width-4, 10), "    ") {
			lines = append(lines, dimStyle.Render(line))
		}
	}
	return lines
}

// kbGapLines renders the open cross-repo knowledge gaps section within maxRows lines.
func (m model) kbGapLines(width int, maxRows int) []string {
	header := kbDivider(fmt.Sprintf("OPEN KNOWLEDGE GAPS (%d)", len(m.kb.gaps)), width)
	lines := []string{header}
	limit := max(maxRows-1, 1)
	for index, gap := range m.kb.gaps {
		if index >= limit {
			break
		}
		lines = append(lines, kbGapRow(gap, width))
	}
	return lines
}

// kbGapRow formats one open cross-repo knowledge gap with all fields sanitized.
func kbGapRow(gap KBGap, width int) string {
	target := cleanLine(strings.TrimSpace(gap.TargetRepo))
	if target == "" {
		target = "unknown"
	}
	prefix := warnStyle.Render("[GAP -> "+target+"]") + " "
	scope := cleanLine(strings.TrimSpace(gap.Scope))
	question := cleanLine(strings.TrimSpace(gap.Question))
	body := question
	if scope != "" {
		body = scope + ": " + question
	}
	room := max(width-2-ansi.StringWidth(prefix), 10)
	return " " + prefix + textStyle.Render(ansi.Truncate(body, room, "…"))
}

// drawKBGroupModal places the repository group editor modal in the center of the body.
func (m model) drawKBGroupModal(body []string) []string {
	width := popupWidth(m.width, popupMaxWidth)
	description := "Repositories in the same group share verified claims and knowledge gaps. Leave empty to remove this repository from its group."
	var lines []string
	for _, line := range wrapLines(description, width-4, "") {
		lines = append(lines, textStyle.Render(line))
	}
	lines = append(lines, "", dimStyle.Render("Group ")+m.kb.groupInput.View())
	lines = append(lines, "", keyHints("⏎", "save", "esc", "cancel"))
	box := framedBox(" Set repository group ", accentStyle, lines, width)
	row := max((len(body)-len(box))/2, 0)
	return overlay(body, box, row, max((m.width-width)/2, 0), m.width)
}

// kbClaimRowAt maps a body row in the center column to a claim index on screenKB.
func (m model) kbClaimRowAt(row int, bodyHeight int) (int, bool) {
	if m.kb.unavailable || len(m.kb.claims) == 0 {
		return 0, false
	}
	contentRow := row - kbHeaderRows
	listHeight, _ := kbSectionHeights(max(bodyHeight-kbHeaderRows, 1), len(m.kb.gaps))
	if contentRow < 0 || contentRow >= listHeight {
		return 0, false
	}
	first := scrollFirst(len(m.kb.claims), m.kb.selected, listHeight)
	index := first + contentRow
	if index < 0 || index >= len(m.kb.claims) {
		return 0, false
	}
	return index, true
}

// clickKB selects a clicked claim row on the Knowledge Base screen.
func (m model) clickKB(row int, bodyHeight int) (tea.Model, tea.Cmd) {
	if index, found := m.kbClaimRowAt(row, bodyHeight); found {
		if m.kb.selected != index {
			m.kb.selected = index
			m.kb.detailScroll = 0
		}
	}
	return m, nil
}
