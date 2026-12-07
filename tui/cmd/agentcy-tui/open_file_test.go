package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/paths"
)

// blobName is the stored name of the test file with ID fileID.
func blobName(fileID int64) string {
	return fmt.Sprintf("%032x.png", fileID)
}

// fileHome is a data directory with stored files and a fake core that locates them.
type fileHome struct {
	dataDir string
	// resolved is the files folder with every symbolic link resolved.
	resolved string
	opened   []string
}

// newFileHome creates a data directory with one stored file per ID and points the fake
// core's operator_file at them.
func newFileHome(t *testing.T, fake *fakeOperator, ids ...int64) *fileHome {
	t.Helper()
	dataDir := t.TempDir()
	if _, err := files.Open(dataDir); err != nil {
		t.Fatal(err)
	}
	resolved, err := paths.RealPath(filepath.Join(dataDir, files.Directory), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(resolved, blobName(id)), []byte("picture"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	fake.fileFunc = func(request FileRequest) (SharedFileLocation, error) {
		return SharedFileLocation{Path: filepath.Join(dataDir, files.Directory, blobName(request.File)), Name: "x.png", MediaType: "image/png"}, nil
	}
	return &fileHome{dataDir: dataDir, resolved: resolved}
}

// attach gives the model the data directory and a viewer that records what it opens.
func (home *fileHome) attach(m model) model {
	m.dataDir = home.dataDir
	m.viewer = func(path string) error {
		home.opened = append(home.opened, path)
		return nil
	}
	return m
}

// path is the verified path of the stored file with ID fileID.
func (home *fileHome) path(fileID int64) string {
	return filepath.Join(home.resolved, blobName(fileID))
}

// fileMessages are a worker's message with a live and an expired file and a later message
// with one live file.
var fileMessages = []TranscriptMessage{
	{ID: 1, Label: "Lead", Body: "See the screenshot.", Created: 1795000000, Files: []TranscriptFile{
		{ID: 3, Name: "screenshot.png", MediaType: "image/png", Size: 240 * 1024},
		{ID: 4, Name: "old.log", MediaType: "text/plain", Size: 900, Expired: true},
	}},
	{ID: 2, Label: "Lead", Body: "And the log.", Created: 1795000060, Files: []TranscriptFile{
		{ID: 5, Name: "run.txt", MediaType: "text/plain", Size: 3 * 1024 * 1024},
	}},
}

// withMessages loads messages into the open chat.
func withMessages(t *testing.T, m model, messages []TranscriptMessage) model {
	t.Helper()
	view := m.chat.view
	view.Messages = messages
	view.Cursor = messages[len(messages)-1].ID
	next, _ := m.Update(showMsg{conversation: testConversation, view: view})
	return next.(model)
}

// screenCell returns the screen column and row where text first appears in the view.
func screenCell(t *testing.T, m model, text string) (int, int) {
	t.Helper()
	for row, line := range strings.Split(ansi.Strip(m.View().Content), "\n") {
		if index := strings.Index(line, text); index >= 0 {
			return ansi.StringWidth(line[:index]), row
		}
	}
	t.Fatalf("view lacks %q:\n%s", text, ansi.Strip(m.View().Content))
	return 0, 0
}

// screenLine returns the stripped view line that holds text.
func screenLine(t *testing.T, m model, text string) string {
	t.Helper()
	_, row := screenCell(t, m, text)
	return strings.Split(ansi.Strip(m.View().Content), "\n")[row]
}

func TestFileLinesShowNameSizeAndOpenButton(t *testing.T) {
	m := withMessages(t, sized(chatModel(t, &fakeOperator{}), 120, 30), fileMessages)

	if line := screenLine(t, m, "[file #3 "); !strings.Contains(line, "[file #3 screenshot.png, 240 KB]   Open ") {
		t.Errorf("live file line = %q", line)
	}
	if line := screenLine(t, m, "[file #5 "); !strings.Contains(line, "[file #5 run.txt, 3.0 MB]   Open ") {
		t.Errorf("live file line = %q", line)
	}
	expired := screenLine(t, m, "[file #4 ")
	if !strings.Contains(expired, "[file #4 old.log, 900 B, expired]") || strings.Contains(expired, "Open") {
		t.Errorf("expired file line = %q", expired)
	}
}

func TestFileNamesDropTerminalControls(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 200, 30)
	m = withMessages(t, m, []TranscriptMessage{{ID: 1, Label: "Lead", Body: "x", Created: 1795000000, Files: []TranscriptFile{
		{ID: 3, Name: "shot\x1b[2J\x1b]0;owned\x07\u202e.png\nnext", MediaType: "image/png", Size: 10},
	}}})
	content := m.View().Content

	for _, forbidden := range []string{"\x1b[2J", "\x1b]", "\x07", "\u202e"} {
		if strings.Contains(content, forbidden) {
			t.Errorf("view contains %q", forbidden)
		}
	}
	if line := screenLine(t, m, "[file #3 "); !strings.Contains(line, "[file #3 shot\uFFFD[2J\uFFFD]0;owned\uFFFD.png next, 10 B]") {
		t.Errorf("file line = %q", line)
	}
}

func TestClickOnOpenStartsTheViewerWithTheVerifiedPath(t *testing.T) {
	fake := &fakeOperator{}
	home := newFileHome(t, fake, 3)
	m := withMessages(t, home.attach(sized(chatModel(t, fake), 120, 30)), fileMessages)
	x, y := screenCell(t, m, "[file #3 ")
	buttonX := x + strings.Index(screenLine(t, m, "[file #3 ")[x:], " Open ") + 2

	m, command := click(t, m, buttonX-10, y)
	if command != nil || len(fake.fileRequests) != 0 {
		t.Fatalf("a click on the file description asked the core for a file: %+v", fake.fileRequests)
	}
	m, command = click(t, m, buttonX, y)
	m = drive(t, m, command)

	if len(fake.fileRequests) != 1 || fake.fileRequests[0] != (FileRequest{Directory: "/work", Conversation: testConversation, File: 3}) {
		t.Fatalf("file requests = %+v", fake.fileRequests)
	}
	if len(home.opened) != 1 || home.opened[0] != home.path(3) {
		t.Fatalf("opened %v, want %s", home.opened, home.path(3))
	}
	if !strings.Contains(m.status, "Opened file #3") {
		t.Errorf("status = %q", m.status)
	}
}

func TestOpenFilesKeyListsLiveFilesNewestFirst(t *testing.T) {
	fake := &fakeOperator{}
	home := newFileHome(t, fake, 3, 5)
	m := withMessages(t, home.attach(sized(chatModel(t, fake), 120, 30)), fileMessages)

	next, _ := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	m = next.(model)
	if !m.contextMenu.open {
		t.Fatal("ctrl+y did not open the files menu")
	}
	var labels []string
	for _, item := range m.contextMenu.items {
		labels = append(labels, item.label)
	}
	if got := strings.Join(labels, "|"); got != "Open file #5 run.txt|Open file #3 screenshot.png" {
		t.Fatalf("menu = %s", got)
	}
	m, command := press(t, m, "enter")
	drive(t, m, command)

	if len(home.opened) != 1 || home.opened[0] != home.path(5) {
		t.Fatalf("opened %v, want %s", home.opened, home.path(5))
	}
}

func TestOpenFilesKeyWithoutLiveFilesOpensNoMenu(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 120, 30)
	m = withMessages(t, m, []TranscriptMessage{{ID: 1, Label: "Lead", Body: "x", Created: 1795000000, Files: []TranscriptFile{
		{ID: 4, Name: "old.log", Size: 900, Expired: true},
	}}})

	next, _ := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})

	if next.(model).contextMenu.open || !strings.Contains(next.(model).status, "No shared files") {
		t.Fatalf("menu open %v, status %q", next.(model).contextMenu.open, next.(model).status)
	}
}

func TestMessageMenuOffersOnlyLiveFiles(t *testing.T) {
	m := withMessages(t, sized(chatModel(t, &fakeOperator{}), 120, 30), fileMessages)

	var labels []string
	for _, item := range m.transcriptMessageMenuItems(fileMessages[0]) {
		if strings.HasPrefix(item.label, "Open file") {
			labels = append(labels, item.label)
		}
	}

	if got := strings.Join(labels, "|"); got != "Open file #3 screenshot.png" {
		t.Fatalf("file items = %s", got)
	}
}

func TestUnsafeFileLocationsAreRefused(t *testing.T) {
	dataDir := t.TempDir()
	if _, err := files.Open(dataDir); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dataDir, files.Directory)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, blobName(3)), []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "screenshot.png"), []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, blobName(3)), filepath.Join(folder, blobName(6))); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, blobName(7)), 0o700); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"outside the files folder": filepath.Join(outside, blobName(3)),
		"wrong name pattern":       filepath.Join(folder, "screenshot.png"),
		"symbolic link":            filepath.Join(folder, blobName(6)),
		"directory":                filepath.Join(folder, blobName(7)),
		"missing file":             filepath.Join(folder, blobName(8)),
		"relative path":            filepath.Join(files.Directory, blobName(3)),
		"unclean path":             folder + "/incoming/../" + blobName(3),
		"uploads folder":           filepath.Join(folder, "incoming", blobName(3)),
	}
	for name, returned := range cases {
		if path, err := verifiedFilePath(dataDir, returned); err == nil {
			t.Errorf("%s: accepted as %s", name, path)
		}
	}
	if _, err := verifiedFilePath("", filepath.Join(folder, blobName(3))); err == nil {
		t.Error("accepted a path without a known data directory")
	}
}

func TestRefusedLocationDoesNotStartTheViewer(t *testing.T) {
	fake := &fakeOperator{}
	home := newFileHome(t, fake, 3)
	outside := t.TempDir()
	fake.fileFunc = func(FileRequest) (SharedFileLocation, error) {
		return SharedFileLocation{Path: filepath.Join(outside, blobName(3))}, nil
	}
	m := withMessages(t, home.attach(sized(chatModel(t, fake), 120, 30)), fileMessages)

	next, command := m.openSharedFile(3)
	m = drive(t, next.(model), command)

	if len(home.opened) != 0 {
		t.Fatalf("opened %v", home.opened)
	}
	if text := m.popup.text; !strings.Contains(text, "outside the shared files folder") || strings.Contains(text, outside) {
		t.Errorf("popup = %q", text)
	}
}

func TestRemoteSessionShowsThePathWithoutStartingTheViewer(t *testing.T) {
	fake := &fakeOperator{}
	home := newFileHome(t, fake, 3)
	m := withMessages(t, home.attach(sized(chatModel(t, fake), 120, 30)), fileMessages)
	m.remote = true

	next, command := m.openSharedFile(3)
	m = drive(t, next.(model), command)

	if len(home.opened) != 0 {
		t.Fatalf("opened %v in a remote session", home.opened)
	}
	if !strings.Contains(m.status, home.path(3)) || !strings.Contains(m.status, "Remote session") {
		t.Errorf("status = %q", m.status)
	}
}

func TestExpiredReplyMarksTheFileExpired(t *testing.T) {
	fake := &fakeOperator{}
	home := newFileHome(t, fake, 3)
	fake.fileFunc = func(request FileRequest) (SharedFileLocation, error) {
		return SharedFileLocation{}, &CoreError{Message: fmt.Sprintf("File #%d expired", request.File)}
	}
	m := withMessages(t, home.attach(sized(chatModel(t, fake), 120, 30)), fileMessages)

	next, command := m.openSharedFile(3)
	m = drive(t, next.(model), command)

	if len(home.opened) != 0 || !strings.Contains(m.popup.text, "File #3 expired") {
		t.Fatalf("opened %v, popup %q", home.opened, m.popup.text)
	}
	m.popup = popupState{}
	if line := screenLine(t, m, "[file #3 "); !strings.Contains(line, "240 KB, expired]") || strings.Contains(line, "Open") {
		t.Errorf("file line after expiry = %q", line)
	}
	if fileMessages[0].Files[0].Expired {
		t.Error("marking the file expired changed the shared message list")
	}
}

func TestViewerExitFailureIsReported(t *testing.T) {
	program, err := exec.LookPath("false")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeOperator{}
	home := newFileHome(t, fake, 3)
	m := withMessages(t, home.attach(sized(chatModel(t, fake), 120, 30)), fileMessages)
	m.viewer = startViewer(program)

	next, command := m.openSharedFile(3)
	m = drive(t, next.(model), command)
	if !strings.Contains(m.popup.text, "File #3 not opened: exit status") {
		t.Errorf("popup = %q, want a launcher exit error", m.popup.text)
	}
}

func TestTickExpiresLoadedFilesAndDismissesTheirMenu(t *testing.T) {
	expiresAt := time.Now().Add(time.Hour).Truncate(time.Second)
	messages := []TranscriptMessage{{
		ID: 1, Label: "Lead", Body: "See the attached log.",
		Files: []TranscriptFile{{ID: 3, Name: "run.txt", Size: 30, ExpiresAt: expiresAt.Unix()}},
	}}
	m := withMessages(t, sized(chatModel(t, &fakeOperator{}), 120, 30), messages)
	menu, _ := m.openFilesMenu()
	m = menu.(model)
	if !m.contextMenu.open {
		t.Fatal("live file was missing from the menu")
	}
	next, _ := m.Update(tickMsg(expiresAt))
	m = next.(model)
	if m.contextMenu.open || len(m.liveFiles()) != 0 {
		t.Fatal("expired file still has a menu action")
	}
	if line := screenLine(t, m, "[file #3 "); !strings.Contains(line, "expired") || strings.Contains(line, "Open") {
		t.Errorf("expired file line = %q", line)
	}
}

func TestStatusExpiresCachedFilesAfterCloseAndReopen(t *testing.T) {
	m := withMessages(t, sized(chatModel(t, &fakeOperator{}), 120, 30), fileMessages)
	view := m.chat.view
	view.Messages = nil
	view.Status.Open = true
	view.FilesRemovedThrough = 4
	next, _ := m.Update(showMsg{mode: showStatus, conversation: testConversation, view: view})
	m = next.(model)
	if live := m.liveFiles(); len(live) != 1 || live[0].ID != 5 {
		t.Fatalf("live files after reopen = %v, want only file #5", live)
	}
	if line := screenLine(t, m, "[file #3 "); !strings.Contains(line, "expired") || strings.Contains(line, "Open") {
		t.Errorf("expired file line = %q", line)
	}
}

func TestMessageAtTranscriptLineCountsFileLines(t *testing.T) {
	m := withMessages(t, sized(chatModel(t, &fakeOperator{}), 120, 30), fileMessages)
	_, width, _ := m.columnWidths()
	lines := m.transcriptLines(width)
	ownerOf := func(text string) int64 {
		for index, line := range lines {
			if strings.Contains(ansi.Strip(line), text) {
				message, found := m.messageAtTranscriptLine(index, width)
				if !found {
					return 0
				}
				return message.ID
			}
		}
		t.Fatalf("transcript lacks %q", text)
		return 0
	}

	for _, cached := range []bool{true, false} {
		if !cached {
			m.chat.linesCache = nil
		}
		for text, want := range map[string]int64{"[file #3 ": 1, "[file #4 ": 1, "And the log.": 2, "[file #5 ": 2} {
			if got := ownerOf(text); got != want {
				t.Errorf("cached %v: line %q belongs to message %d, want %d", cached, text, got, want)
			}
		}
	}
}

func TestViewLinesFitTheTerminalWithLongFileNames(t *testing.T) {
	m := chatModel(t, &fakeOperator{})
	long := strings.Repeat("very-long-file-name-", 12) + "界面.png"
	m = withMessages(t, m, []TranscriptMessage{{ID: 1, Label: "Lead", Body: "x", Created: 1795000000, Files: []TranscriptFile{
		{ID: 3, Name: long, Size: 2 * 1024 * 1024}, {ID: 4, Name: long, Size: 10, Expired: true},
	}}})
	for _, size := range [][2]int{{40, 20}, {60, 20}, {90, 30}, {140, 40}} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(next.(model).View().Content, "\n")
		if len(lines) != size[1] {
			t.Errorf("%dx%d: %d lines", size[0], size[1], len(lines))
		}
		for index, line := range lines {
			if width := ansi.StringWidth(line); width > size[0] {
				t.Errorf("%dx%d: line %d is %d columns", size[0], size[1], index, width)
			}
		}
	}
}
