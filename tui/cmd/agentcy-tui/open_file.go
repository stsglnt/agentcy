package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/paths"
)

// Workers share images and long texts as files on their messages. The transcript draws one
// line per file with an Open button, ctrl+y lists the live files of the loaded messages,
// and opening asks the core for the stored file's path, checks that the path is a stored
// file in <data directory>/files, and hands it to the desktop viewer. The worker-supplied
// name is display text only: it never reaches a path or a command line.

// openFilesKey opens the menu of the live files in the loaded messages.
const openFilesKey = "ctrl+y"

// openFileLabel is the label of the button on a file line.
const openFileLabel = "Open"

// macOSViewer is the program that opens a file with its default application on macOS.
const macOSViewer = "/usr/bin/open"

// viewerEnvironment names the variables a desktop viewer gets. Everything else in the UI's
// environment stays out of the viewer process.
var viewerEnvironment = []string{
	"HOME", "USER", "LOGNAME", "PATH", "LANG", "LC_ALL", "TMPDIR",
	"DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE",
	"XDG_DATA_DIRS", "XDG_CONFIG_DIRS", "DBUS_SESSION_BUS_ADDRESS",
}

// errFileLocation is the refusal of a path that is not a stored shared file. It does not
// repeat the path, which came from another process.
var errFileLocation = errors.New("The core named a file outside the shared files folder; it was not opened")

// fileOpenedMsg reports how opening a shared file ended. Path is the verified path, empty
// when err is set. Launched is set when the launcher reports success.
type fileOpenedMsg struct {
	conversation string
	file         int64
	path         string
	launched     bool
	err          error
}

// systemViewer returns a function that starts the desktop viewer on a file, or nil when
// this machine has none: /usr/bin/open on macOS and xdg-open from the absolute PATH entries
// elsewhere.
func systemViewer() func(string) error {
	if runtime.GOOS == "darwin" {
		return startViewer(macOSViewer)
	}
	pathValue, pathSet := os.LookupEnv("PATH")
	program := paths.FindOnPath("xdg-open", pathValue, pathSet)
	if program == "" {
		return nil
	}
	return startViewer(program)
}

// startViewer returns a function that runs the desktop launcher with an allow-listed
// environment and the file path as its only argument.
func startViewer(program string) func(string) error {
	return func(path string) error {
		command := exec.Command(program, path)
		command.Env = allowedEnvironment()
		return command.Run()
	}
}

// allowedEnvironment returns the set variables of viewerEnvironment as NAME=value entries.
func allowedEnvironment() []string {
	var environment []string
	for _, name := range viewerEnvironment {
		if value, set := os.LookupEnv(name); set {
			environment = append(environment, name+"="+value)
		}
	}
	return environment
}

// verifiedFilePath checks the path the core returned for a shared file and returns the path
// to open, built from the UI's own data directory and the checked base name. The path must
// be absolute and clean, its folder must resolve to the same folder as <dataDir>/files, its
// base name must have the form of a stored file name, and the file must be a regular file,
// not a symbolic link.
func verifiedFilePath(dataDir string, returned string) (string, error) {
	if dataDir == "" || !filepath.IsAbs(returned) || filepath.Clean(returned) != returned {
		return "", errFileLocation
	}
	name := filepath.Base(returned)
	if !files.IsBlobName(name) {
		return "", errFileLocation
	}
	want, err := paths.RealPath(filepath.Join(dataDir, files.Directory), true)
	if err != nil {
		return "", errFileLocation
	}
	got, err := paths.RealPath(filepath.Dir(returned), true)
	if err != nil || got != want {
		return "", errFileLocation
	}
	path := filepath.Join(want, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errFileLocation
	}
	return path, nil
}

// openSharedFile asks the core for a shared file of the open chat, verifies the returned
// path and starts the viewer. In a remote session, or without a viewer, it only reports the
// path.
func (m model) openSharedFile(fileID int64) (tea.Model, tea.Cmd) {
	client := m.client
	request := FileRequest{Directory: m.directory, Conversation: m.chat.id, File: fileID}
	dataDir, viewer, remote := m.dataDir, m.viewer, m.remote
	m = m.inform(fmt.Sprintf("Opening file #%d…", fileID))
	return m, func() tea.Msg {
		result := fileOpenedMsg{conversation: request.Conversation, file: fileID}
		location, err := client.File(request)
		if err != nil {
			result.err = err
			return result
		}
		if result.path, result.err = verifiedFilePath(dataDir, location.Path); result.err != nil {
			return result
		}
		if remote || viewer == nil {
			return result
		}
		result.err = viewer(result.path)
		result.launched = result.err == nil
		return result
	}
}

// onFileOpened reports the outcome of openSharedFile. A file that the core reports as
// expired or unknown is drawn as expired from now on.
func (m model) onFileOpened(msg fileOpenedMsg) model {
	switch {
	case msg.err != nil:
		if msg.conversation == m.chat.id && fileIsGone(msg.err, msg.file) {
			m.expireFiles(func(file TranscriptFile) bool { return file.ID == msg.file })
		}
		return m.showError(fmt.Sprintf("File #%d not opened: %v", msg.file, msg.err))
	case msg.launched:
		return m.inform(fmt.Sprintf("Opened file #%d in the default viewer.", msg.file))
	case m.remote:
		return m.inform(fmt.Sprintf("Remote session: file #%d is at %s on the agentcy machine.", msg.file, msg.path))
	}
	return m.inform(fmt.Sprintf("No file viewer found (install xdg-open): file #%d is at %s", msg.file, msg.path))
}

// fileIsGone reports whether the core refused a file because it expired or does not exist.
func fileIsGone(err error, fileID int64) bool {
	var coreErr *CoreError
	if !errors.As(err, &coreErr) {
		return false
	}
	return coreErr.Message == fmt.Sprintf("File #%d expired", fileID) ||
		coreErr.Message == fmt.Sprintf("Unknown file #%d", fileID)
}

// expireChatFiles removes file actions at their age limit or after the core reports a close.
func (m *model) expireChatFiles(now time.Time) {
	m.expireFiles(func(file TranscriptFile) bool {
		return file.ID <= m.chat.filesRemovedThrough ||
			(file.ExpiresAt > 0 && file.ExpiresAt <= now.Unix())
	})
}

// expireFiles updates the transcript and dismisses any menu with an expired file action.
func (m *model) expireFiles(shouldExpire func(TranscriptFile) bool) {
	var messages []TranscriptMessage
	for index, message := range m.chat.messages {
		updated := m.expiredMessageFiles(message.Files, shouldExpire)
		if updated == nil {
			continue
		}
		if messages == nil {
			messages = slices.Clone(m.chat.messages)
		}
		messages[index].Files = updated
	}
	if messages != nil {
		m.chat.messages = messages
		m.chat.version++
		if m.chat.linesCache != nil {
			*m.chat.linesCache = transcriptLinesCache{}
		}
	}
}

// expiredMessageFiles copies a message's attachments only when one newly expires.
func (m *model) expiredMessageFiles(attached []TranscriptFile, shouldExpire func(TranscriptFile) bool) []TranscriptFile {
	var updated []TranscriptFile
	for index, file := range attached {
		if file.Expired || !shouldExpire(file) {
			continue
		}
		if updated == nil {
			updated = slices.Clone(attached)
		}
		updated[index].Expired = true
		buttonID := fileButtonID(file.ID)
		if slices.ContainsFunc(m.contextMenu.items, func(item contextItem) bool { return item.id == buttonID }) {
			m.contextMenu = contextMenuState{}
		}
	}
	return updated
}

// fileButtonID names the Open button of a file line.
func fileButtonID(fileID int64) string {
	return fmt.Sprintf("file:%d", fileID)
}

// fileLine draws one shared file of a message as "[file #3 screenshot.png, 240 KB]" and an
// Open button, within width-1 columns like a message body. It returns the line and, when
// the file can be opened, the button's column range from the start of the line. An expired
// file has no button. The transcript click test uses the same range, so the hit area always
// matches the drawing. A name too long for the line is cut with an ellipsis.
func fileLine(file TranscriptFile, width int) (string, span, bool) {
	prefix := messageIndent + fmt.Sprintf("[file #%d ", file.ID)
	suffix := ", " + files.SizeText(file.Size)
	if file.Expired {
		suffix += ", expired"
	}
	suffix += "]"
	// The transcript has no hover state, so a zero model draws the button at rest.
	openButton, spans := model{}.buttons(button{id: fileButtonID(file.ID), label: openFileLabel})
	const gap = "  "
	room := width - 1 - ansi.StringWidth(prefix) - ansi.StringWidth(suffix)
	if !file.Expired {
		room -= len(gap) + spans[0].x1
	}
	name := cleanLine(file.Name)
	if room < 1 {
		return dimStyle.Render(ansi.Truncate(prefix+name+suffix, max(width-1, 1), "…")), span{}, false
	}
	description := prefix + ansi.Truncate(name, room, "…") + suffix
	if file.Expired {
		return dimStyle.Render(description), span{}, false
	}
	start := ansi.StringWidth(description) + len(gap)
	hit := span{id: spans[0].id, x0: start + spans[0].x0, x1: start + spans[0].x1}
	return textStyle.Render(description) + gap + openButton, hit, true
}

// transcriptFileAt returns the file whose Open button is drawn at screen column x of a
// center-column body row of the Chat tab.
func (m model) transcriptFileAt(x int, row int, bodyHeight int) (int64, bool) {
	if m.screen != screenChat || m.chat.tab != tabChat {
		return 0, false
	}
	lineIndex, width, found := m.transcriptLineIndexAt(row, bodyHeight)
	if !found {
		return 0, false
	}
	message, offset, found := m.transcriptLineOwner(lineIndex, width)
	if !found {
		return 0, false
	}
	fileIndex := offset - (m.messageLineCount(message, width) - len(message.Files))
	if fileIndex < 0 || fileIndex >= len(message.Files) {
		return 0, false
	}
	file := message.Files[fileIndex]
	_, hit, openable := fileLine(file, width)
	column := x - m.centerStart()
	if !openable || column < hit.x0 || column >= hit.x1 {
		return 0, false
	}
	return file.ID, true
}

// centerStart returns the screen column where the center column begins.
func (m model) centerStart() int {
	list, _, _ := m.columnWidths()
	if list > 0 {
		return list + 1
	}
	return 0
}

// liveFiles returns the files of the loaded messages that have not expired, newest first.
func (m model) liveFiles() []TranscriptFile {
	var live []TranscriptFile
	for _, message := range m.chat.messages {
		for _, file := range message.Files {
			if !file.Expired {
				live = append(live, file)
			}
		}
	}
	slices.SortFunc(live, func(a, b TranscriptFile) int { return cmp.Compare(b.ID, a.ID) })
	return live
}

// openFileItem is the context menu item that opens one shared file.
func openFileItem(file TranscriptFile) contextItem {
	fileID := file.ID
	return contextItem{
		id:     fileButtonID(fileID),
		label:  fmt.Sprintf("Open file #%d %s", fileID, cleanLine(file.Name)),
		action: func(m model) (tea.Model, tea.Cmd) { return m.openSharedFile(fileID) },
	}
}

// openFilesMenu opens a context menu over the transcript that lists the live files of the
// loaded messages, newest first, as many as fit the screen.
func (m model) openFilesMenu() (tea.Model, tea.Cmd) {
	live := m.liveFiles()
	if len(live) == 0 {
		return m.inform("No shared files to open in the loaded messages."), nil
	}
	// The menu box needs a border row above and below and a title row.
	fit := max(m.height-2-3, 1)
	items := make([]contextItem, 0, min(len(live), fit))
	for _, file := range live[:min(len(live), fit)] {
		items = append(items, openFileItem(file))
	}
	return m.openContextMenu("Shared files", m.centerStart()+2, 2, items), nil
}
