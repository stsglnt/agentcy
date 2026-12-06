package main

// This file draws the station load: the STATION line in the team panel footer and the
// Station screen, a light system monitor that polls operator_station while it is open.

import (
	"errors"
	"fmt"
	"math"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/witseko/agentcy/internal/station"
)

const (
	// stationUnsupported tells the human that the running core has no station view.
	stationUnsupported = "The running core does not support the station view."
	// stationLabelWidth is the width of the CORES, LOAD, RAM and SWAP labels.
	stationLabelWidth = 7
	// stationMaxBarCells is the widest a bar gets on a wide screen.
	stationMaxBarCells = 20
	// stationMaxLabelWidth caps the label column of the runs and queue tables.
	stationMaxLabelWidth = 20
	// megabytesPerGigabyte converts the core's MB values to the GB the views show.
	megabytesPerGigabyte = 1024.0
)

// stationState holds the Station screen.
type stationState struct {
	view   StationView
	loaded bool
	// loading is true while an operator_station request is in flight, so a slow core never
	// gets a second one. It survives a close, so a reopen waits for the late answer.
	loading bool
	// unsupported is true when the core rejected operator_station as an unknown action.
	unsupported bool
	// problem is the text of the last failed request, or "".
	problem string
	// returnTo is the screen that esc and s go back to.
	returnTo screen
}

// stationMsg carries one operator_station answer.
type stationMsg struct {
	view StationView
	err  error
}

// openStation shows the Station screen and asks for the first snapshot.
func (m model) openStation() (tea.Model, tea.Cmd) {
	m.station = stationState{returnTo: m.screen, loading: m.station.loading}
	m.screen = screenStation
	m.chat.input.Blur()
	return m.pollStation()
}

// closeStation goes back to the screen the Station screen opened over.
func (m model) closeStation() (tea.Model, tea.Cmd) {
	switch {
	case m.station.returnTo == screenChat && m.chat.id != "":
		m.screen = screenChat
		var refresh tea.Cmd
		m, refresh = m.refreshChat()
		next, focusCmd := m.setChatFocus(m.chat.focus)
		return next, tea.Batch(focusCmd, refresh, m.loadList())
	case m.station.returnTo == screenWorkplaces:
		m.screen = screenWorkplaces
		return m, m.loadWorkplaces()
	}
	m.screen = screenHome
	return m, m.loadList()
}

// pollStation asks for a snapshot unless one request is still in flight.
func (m model) pollStation() (model, tea.Cmd) {
	if m.station.loading {
		return m, nil
	}
	m.station.loading = true
	client := m.client
	return m, func() tea.Msg {
		view, err := client.Station()
		return stationMsg{view: view, err: err}
	}
}

// onStation stores a snapshot. An unknown action marks an older core; other errors show as
// one line on the screen instead of a popup every second.
func (m model) onStation(msg stationMsg) model {
	m.station.loading = false
	if m.screen != screenStation {
		return m
	}
	if msg.err != nil {
		var coreErr *CoreError
		switch {
		case errors.As(msg.err, &coreErr) && coreErr.Message == invalidArgumentsError:
			m.station.unsupported = true
			m.station.problem = ""
			return m.succeed()
		case errors.Is(msg.err, errCoreUnreachable):
			return m.fail(msg.err)
		}
		m.station.problem = cleanLine(msg.err.Error())
		return m
	}
	m.station.view = msg.view
	m.station.loaded = true
	m.station.unsupported = false
	m.station.problem = ""
	return m.succeed()
}

// stationKey handles a key on the Station screen.
func (m model) stationKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "s", "esc":
		return m.closeStation()
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

// stationHelp returns the key hints for the bottom bar on the Station screen.
func (m model) stationHelp() []hint {
	return []hint{{"s", "back"}, {"esc", "back"}, {"ctrl+o", m.mouseHint()}, {"q", "quit"}}
}

// stationLines draws the STATION line of the team panel footer, or nothing when the status
// has no station. The line uses the warning color under pressure and is cut to width.
func stationLines(station *Station, width int) []string {
	if station == nil {
		return nil
	}
	parts := []string{fmt.Sprintf("%d/%d cores", station.Granted, station.Budget)}
	if station.Queued > 0 {
		parts = append(parts, fmt.Sprintf("%d queued", station.Queued))
	}
	parts = append(parts, fmt.Sprintf("load %.1f/%d", station.CPU.Load1, station.Cores))
	if station.Memory.TotalMB > 0 {
		parts = append(parts, fmt.Sprintf("RAM %.1f of %.0f GB free",
			gigabytes(station.Memory.AvailableMB), gigabytes(station.Memory.TotalMB)))
	} else {
		parts = append(parts, "RAM n/a")
	}
	text := "STATION " + strings.Join(parts, ", ")
	pressured := underPressure(station.Pressure)
	if pressured && len(station.PressureReasons) > 0 {
		text += " (" + cleanReasons(station.PressureReasons) + ")"
	}
	text = ansi.Truncate(text, max(width-2, 1), "…")
	if pressured {
		return []string{" " + warnStyle.Render(text), ""}
	}
	heading, rest, _ := strings.Cut(text, " ")
	return []string{" " + headStyle.Render(heading) + " " + textStyle.Render(rest), ""}
}

// underPressure reports whether a pressure level asks for attention. An empty level comes
// from a core that sent none and counts as ok.
func underPressure(pressure string) bool {
	return pressure != "" && pressure != station.PressureOK
}

// cleanReasons joins the pressure reasons for drawing.
func cleanReasons(reasons []string) string {
	cleaned := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		cleaned = append(cleaned, cleanLine(reason))
	}
	return strings.Join(cleaned, ", ")
}

// gigabytes converts MB to GB.
func gigabytes(megabytes int64) float64 {
	return float64(megabytes) / megabytesPerGigabyte
}

// stationView draws the Station screen in the center within width columns and height rows.
// When rows run short, the process rows go first, then the queue rows.
func (m model) stationView(width int, height int) []string {
	hint := ansi.Truncate("s or esc back · updates every second", max(width-3, 10), "…")
	lines := []string{" " + headStyle.Render("STATION"), "   " + dimStyle.Render(hint), rule(width)}
	inner := max(width-2, 1)
	if m.station.problem != "" {
		lines = append(lines, " "+warnStyle.Render(ansi.Truncate(m.station.problem, inner, "…")))
	}
	switch {
	case m.station.unsupported:
		return append(lines, " "+warnStyle.Render(ansi.Truncate(stationUnsupported, inner, "…")))
	case !m.station.loaded:
		return append(lines, " "+dimStyle.Render("Loading."))
	}
	view := m.station.view
	lines = append(lines, stationSummary(view.Snapshot, inner)...)
	runs := stationRunsTable(view.Runs, m.home, inner)
	queue := stationQueueTable(view.Queue, inner)
	processes := stationProcessTable(view.Processes, inner)
	room := height - len(lines)
	runs = fitSection(runs, room)
	room -= len(runs)
	queue = fitSection(queue, room)
	room -= len(queue)
	processes = fitSection(processes, room)
	lines = append(lines, runs...)
	lines = append(lines, queue...)
	return append(lines, processes...)
}

// fitSection keeps the lines of a section that fit in room rows. A section is a blank line,
// its heading and its rows; it is dropped when not even its heading fits.
func fitSection(section []string, room int) []string {
	if room < 2 {
		return nil
	}
	return section[:min(len(section), room)]
}

// stationSummary draws the CORES, LOAD, RAM and SWAP lines and, under pressure, the
// PRESSURE line, each cut to width.
func stationSummary(snapshot Station, width int) []string {
	cells := min(stationMaxBarCells, max(width/4, 5))
	coresText := fmt.Sprintf(" %d/%d in use, %d total, %d queued", snapshot.Granted, snapshot.Budget, snapshot.Cores, snapshot.Queued)
	cores := meter(percentOf(int64(snapshot.Granted), int64(snapshot.Budget)), cells) + coresText
	load := fmt.Sprintf("1 min %.1f, 5 min %.1f (%d%% of %d cores)",
		snapshot.CPU.Load1, snapshot.CPU.Load5, snapshot.CPU.LoadPercent, snapshot.Cores)
	if snapshot.CPU.UsedPercent != nil {
		load += fmt.Sprintf(", CPU %d%%", *snapshot.CPU.UsedPercent)
	}
	memory := snapshot.Memory
	ram := "n/a"
	if memory.TotalMB > 0 {
		used := memory.TotalMB - memory.AvailableMB
		ram = meter(percentOf(used, memory.TotalMB), cells) + fmt.Sprintf(" %.1f of %.1f GB used, %.1f GB free (%d%%)",
			gigabytes(used), gigabytes(memory.TotalMB), gigabytes(memory.AvailableMB), memory.AvailablePercent)
	}
	lines := []string{
		summaryLine("CORES", cores, width),
		summaryLine("LOAD", load, width),
		summaryLine("RAM", ram, width),
	}
	if memory.SwapTotalMB > 0 {
		swap := meter(percentOf(memory.SwapUsedMB, memory.SwapTotalMB), cells) +
			fmt.Sprintf(" %.1f of %.1f GB", gigabytes(memory.SwapUsedMB), gigabytes(memory.SwapTotalMB))
		lines = append(lines, summaryLine("SWAP", swap, width))
	}
	if underPressure(snapshot.Pressure) {
		text := "PRESSURE " + cleanLine(snapshot.Pressure)
		if len(snapshot.PressureReasons) > 0 {
			text += ": " + cleanReasons(snapshot.PressureReasons)
		}
		style := warnStyle
		if snapshot.Pressure == station.PressureCritical {
			style = errorStyle
		}
		lines = append(lines, " "+style.Render(ansi.Truncate(text, width, "…")))
	}
	return lines
}

// summaryLine draws one labeled summary line cut to width.
func summaryLine(label string, text string, width int) string {
	line := ansi.Truncate(pad(label, stationLabelWidth)+text, width, "…")
	head, rest := ansi.Cut(line, 0, stationLabelWidth), ansi.Cut(line, stationLabelWidth, width)
	return " " + headStyle.Render(head) + textStyle.Render(rest)
}

// meter draws a bar of cells cells, filled to percent, between brackets.
func meter(percent float64, cells int) string {
	filled := int(math.Round(max(0, min(100, percent)) / 100 * float64(cells)))
	return "[" + strings.Repeat("▓", filled) + strings.Repeat("░", cells-filled) + "]"
}

// percentOf returns part in percent of whole, or 0 when whole is not positive.
func percentOf(part int64, whole int64) float64 {
	if whole <= 0 {
		return 0
	}
	return float64(part) * 100 / float64(whole)
}

// stationRunsTable draws the RUNS section: label, cores, age and folder of each run.
func stationRunsTable(runs []StationRun, home string, width int) []string {
	if len(runs) == 0 {
		return []string{"", " " + headStyle.Render("RUNS") + "  " + dimStyle.Render("none")}
	}
	labelWidth := labelColumnWidth(len("LABEL"), len(runs), func(index int) string { return runs[index].Label })
	folderWidth := max(width-labelWidth-1-6-8, 4)
	lines := []string{
		"", " " + headStyle.Render(fmt.Sprintf("RUNS (%d)", len(runs))),
		tableRow(width, dimStyle.Render, cell("LABEL", labelWidth), cell("CORES", 6), cell("AGE", 8), "FOLDER"),
	}
	for _, run := range runs {
		lines = append(lines, tableRow(width, textStyle.Render, cell(cleanLine(run.Label), labelWidth),
			cell(fmt.Sprint(run.Cores), 6), cell(duration(run.AgeSeconds), 8), folderLabel(run.Folder, home, folderWidth)))
	}
	return lines
}

// stationQueueTable draws the QUEUE section: position, label, cores, waiting time and reason.
func stationQueueTable(queue []StationQueued, width int) []string {
	if len(queue) == 0 {
		return []string{"", " " + headStyle.Render("QUEUE") + "  " + dimStyle.Render("none")}
	}
	labelWidth := labelColumnWidth(len("LABEL"), len(queue), func(index int) string { return queue[index].Label })
	lines := []string{
		"", " " + headStyle.Render(fmt.Sprintf("QUEUE (%d)", len(queue))),
		tableRow(width, dimStyle.Render, cell("#", 4), cell("LABEL", labelWidth), cell("CORES", 6), cell("WAITING", 9), "REASON"),
	}
	for index, waiting := range queue {
		lines = append(lines, tableRow(width, textStyle.Render, cell(fmt.Sprint(index+1), 4), cell(cleanLine(waiting.Label), labelWidth),
			cell(fmt.Sprint(waiting.Cores), 6), cell(duration(waiting.WaitingSeconds), 9), cleanLine(waiting.Reason)))
	}
	return lines
}

// stationProcessTable draws the PROCESSES section: PID, CPU percent, memory and command.
func stationProcessTable(processes []StationProcess, width int) []string {
	if len(processes) == 0 {
		return []string{"", " " + headStyle.Render("PROCESSES") + "  " + dimStyle.Render("not available")}
	}
	lines := []string{
		"", " " + headStyle.Render("PROCESSES"),
		tableRow(width, dimStyle.Render, cell("PID", 8), cell("CPU %", 7), cell("MEM", 10), "COMMAND"),
	}
	for _, process := range processes {
		lines = append(lines, tableRow(width, textStyle.Render, cell(fmt.Sprint(process.PID), 8),
			cell(fmt.Sprintf("%.1f", process.CPUPercent), 7), cell(memorySize(process.MemoryMB), 10), cleanLine(process.Command)))
	}
	return lines
}

// labelColumnWidth returns the width of a label column: the widest cleaned label or the
// heading, at most stationMaxLabelWidth, plus two columns of gap.
func labelColumnWidth(headingWidth int, count int, label func(int) string) int {
	widest := headingWidth
	for index := range count {
		widest = max(widest, ansi.StringWidth(cleanLine(label(index))))
	}
	return min(widest, stationMaxLabelWidth) + 2
}

// cell cuts text to width-1 columns and pads it to width, so one column of gap remains.
func cell(text string, width int) string {
	return pad(ansi.Truncate(text, max(width-1, 1), "…"), width)
}

// tableRow joins the cells of one table row, indents it under its heading and cuts it to width.
func tableRow(width int, render func(...string) string, cells ...string) string {
	return "   " + render(ansi.Truncate(strings.Join(cells, ""), max(width-2, 1), "…"))
}

// duration formats seconds as 41s, 3m12s or 1h05m.
func duration(seconds int64) string {
	seconds = max(seconds, 0)
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
	default:
		return fmt.Sprintf("%dh%02dm", seconds/3600, seconds%3600/60)
	}
}

// memorySize formats MB as MB below 1 GB and as GB with one decimal above.
func memorySize(megabytes int64) string {
	if megabytes < megabytesPerGigabyte {
		return fmt.Sprintf("%d MB", megabytes)
	}
	return fmt.Sprintf("%.1f GB", gigabytes(megabytes))
}
