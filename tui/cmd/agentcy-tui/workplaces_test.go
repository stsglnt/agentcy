package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// workplacesFake returns an operator with two workplaces in real folders and no chats.
func workplacesFake(t *testing.T) (*fakeOperator, string, string) {
	t.Helper()
	first, second := filepath.Join(t.TempDir(), "alpha"), filepath.Join(t.TempDir(), "beta")
	for _, folder := range []string{first, second} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	activity := int64(1_700_000_000)
	fake := &fakeOperator{stores: WorkplaceList{Stores: []Workplace{
		{Key: "a", Directory: first, Conversations: 3, LastActivity: &activity},
		{Key: "b", Directory: second, Conversations: 1, LastActivity: &activity},
	}}}
	return fake, first, second
}

// started returns the UI as main starts it in directory.
func started(t *testing.T, fake *fakeOperator, directory string, width int) model {
	t.Helper()
	m := sized(newModel(fake, directory), width, 30)
	m.workplaces.openWhenEmpty = true
	return drive(t, m, m.Init())
}

// pressDriven sends a key and runs the commands it returns.
func pressDriven(t *testing.T, m model, key string) model {
	t.Helper()
	m, command := press(t, m, key)
	return drive(t, m, command)
}

func TestAFolderWithoutChatsStartsOnTheWorkplaces(t *testing.T) {
	fake, _, _ := workplacesFake(t)

	m := started(t, fake, "/home/user/.agentcy", 120)

	if m.screen != screenWorkplaces {
		t.Fatalf("screen %v, want the workplaces for a folder without chats", m.screen)
	}
	view := m.View().Content
	for _, want := range []string{"WORKPLACES (2)", "alpha", "beta", "3 chats", "1 chat "} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q", want)
		}
	}
}

func TestAFolderWithChatsStartsOnItsChatsWithoutAskingForStores(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.list = ConversationList{Conversations: []ConversationSummary{{Conversation: "c", Title: "Here", Open: true}}}
	fake.storesErr = &CoreError{Message: invalidArgumentsError}

	m := started(t, fake, "/work", 120)

	if m.screen != screenHome || m.popup.kind != popupNone {
		t.Fatalf("screen %v popup %v, want the chats of the folder and no error", m.screen, m.popup.kind)
	}
}

func TestWorkplacesShowOnANarrowTerminal(t *testing.T) {
	fake, _, _ := workplacesFake(t)

	m := started(t, fake, "/start", 60)

	if view := m.View().Content; !strings.Contains(view, "alpha") || !strings.Contains(view, "beta") {
		t.Fatalf("narrow view lacks the workplaces:\n%s", view)
	}
}

func TestEnterShowsTheChatsOfTheSelectedWorkplace(t *testing.T) {
	fake, _, second := workplacesFake(t)
	m := started(t, fake, "/start", 120)

	m, _ = press(t, m, "down")
	m = pressDriven(t, m, "enter")

	if m.screen != screenHome || m.directory != second || m.allFolders {
		t.Fatalf("screen %v directory %q all folders %v, want the chats of %s", m.screen, m.directory, m.allFolders, second)
	}
	if last := fake.lists[len(fake.lists)-1]; last.Directory != second || last.All {
		t.Fatalf("last list request %+v, want the chats of %s", last, second)
	}
}

func TestSwitchingWorkplaceDropsTheOpenChatAndSearch(t *testing.T) {
	fake, first, _ := workplacesFake(t)
	fake.list = ConversationList{Conversations: []ConversationSummary{{Conversation: "c", Title: "Here", Open: true}}}
	m := started(t, fake, "/work", 120)
	m = pressDriven(t, m, "enter")
	m.search.query, m.search.searched = "old", true
	m, _ = press(t, m, "tab")
	m, _ = press(t, m, "tab")

	m = pressDriven(t, m, "w")
	m = pressDriven(t, m, "n")
	m, _ = press(t, m, "esc")

	if m.screen != screenHome || m.chat.id != "" || m.directory != first || m.search.searched {
		t.Fatalf("screen %v chat %q directory %q searched %v, want the chat list of %s with nothing from /work",
			m.screen, m.chat.id, m.directory, m.search.searched, first)
	}
}

func TestWFromAnOpenChatReturnsToIt(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.list = ConversationList{Conversations: []ConversationSummary{{Conversation: "c", Title: "Here", Open: true}}}
	m := started(t, fake, "/work", 120)
	m = pressDriven(t, m, "enter")
	m, _ = press(t, m, "tab")
	m, _ = press(t, m, "tab")

	m = pressDriven(t, m, "w")
	if m.screen != screenWorkplaces {
		t.Fatalf("screen %v, want the workplaces", m.screen)
	}
	m = pressDriven(t, m, "esc")

	if m.screen != screenChat || m.chat.id != "c" || m.directory != "/work" {
		t.Fatalf("screen %v chat %q directory %q, want chat c in /work", m.screen, m.chat.id, m.directory)
	}
}

func TestAWorkplaceWhoseFolderIsGoneStaysOnTheList(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.stores.Stores[0].Directory = filepath.Join(t.TempDir(), "missing")
	m := started(t, fake, "/start", 120)

	m = pressDriven(t, m, "enter")

	if m.screen != screenWorkplaces || m.directory != "/start" || m.popup.kind != popupError {
		t.Fatalf("screen %v directory %q popup %v, want an error on the workplaces", m.screen, m.directory, m.popup.kind)
	}
}

func TestClickingAWorkplaceShowsItsChats(t *testing.T) {
	fake, _, second := workplacesFake(t)
	m := started(t, fake, "/start", 120)

	// The center starts right of the list and its divider. Under the top bar, the workplaces
	// start after three header rows, four rows each.
	center := m.sidebarCols + 1
	m, command := click(t, m, center+4, 1+workplaceHeaderRows+workplaceRows)
	m = drive(t, m, command)

	if m.screen != screenHome || m.directory != second {
		t.Fatalf("screen %v directory %q, want the chats of %s", m.screen, m.directory, second)
	}
}

func TestAnOldCoreLeavesTheWorkplacesWithANotice(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.storesErr = &CoreError{Message: invalidArgumentsError}

	m := started(t, fake, "/start", 120)

	if m.screen != screenHome || m.popup.kind != popupNone || m.status != oldCoreWorkplaces {
		t.Fatalf("screen %v popup %v status %q, want the chat list with the old core notice", m.screen, m.popup.kind, m.status)
	}
}

func TestAListAnswerForThePreviousFolderIsDropped(t *testing.T) {
	m := newModel(&fakeOperator{}, "/new")

	m = m.onList(listMsg{directory: "/old", list: ConversationList{Conversations: []ConversationSummary{{Conversation: "x"}}}})

	if m.list.loaded || len(m.list.items) != 0 {
		t.Fatalf("an answer for /old replaced the list of /new: %+v", m.list)
	}
}

func TestALateEmptyFirstListDoesNotOpenTheWorkplacesAfterTheHumanMovedOn(t *testing.T) {
	m := sized(newModel(&fakeOperator{}, "/start"), 120, 30)
	m.workplaces.openWhenEmpty = true
	m.screen = screenNew

	next, _ := m.Update(listMsg{directory: "/start"})

	if got := next.(model); got.screen != screenNew || got.workplaces.openWhenEmpty {
		t.Fatalf("screen %v openWhenEmpty %v, want the form kept and the start check spent", got.screen, got.workplaces.openWhenEmpty)
	}
}

func TestRefreshKeepsTheSelectionOnTheSameStore(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	m := started(t, fake, "/start", 120)
	m, _ = press(t, m, "down")

	stores := fake.stores.Stores
	fake.stores.Stores = []Workplace{stores[1], stores[0]}
	m = pressDriven(t, m, "r")

	if item, _ := m.selectedWorkplace(); item.Key != "b" {
		t.Fatalf("selected store %q after reorder, want b", item.Key)
	}
}
