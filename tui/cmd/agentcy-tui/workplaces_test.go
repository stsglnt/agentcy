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

// startedEmpty returns the UI as main starts it, in a folder without chats.
func startedEmpty(t *testing.T, fake *fakeOperator, directory string) model {
	t.Helper()
	m := sized(newModel(fake, directory), 120, 30)
	m.workplaces.openWhenEmpty = true
	return drive(t, m, m.Init())
}

func TestAFolderWithoutChatsStartsOnTheWorkplaceList(t *testing.T) {
	fake, _, _ := workplacesFake(t)

	m := startedEmpty(t, fake, "/home/user/.agentcy")

	if !m.showingWorkplaces() {
		t.Fatal("workplace list is hidden, want it shown for a folder without chats")
	}
	view := m.View().Content
	for _, want := range []string{"WORKPLACES (2)", "alpha", "beta", "3 chats", "1 chat "} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q", want)
		}
	}
}

func TestAFolderWithChatsStartsOnItsChats(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.list = ConversationList{Conversations: []ConversationSummary{{Conversation: "c", Title: "Here", Open: true}}}

	m := startedEmpty(t, fake, "/work")

	if m.showingWorkplaces() {
		t.Fatal("workplace list shows, want the chats of the folder")
	}
}

func TestEnterShowsTheChatsOfTheSelectedWorkplace(t *testing.T) {
	fake, _, second := workplacesFake(t)
	m := startedEmpty(t, fake, "/home/user/.agentcy")

	m, _ = press(t, m, "down")
	m, command := press(t, m, "enter")
	m = drive(t, m, command)

	if m.showingWorkplaces() || m.directory != second || m.allFolders {
		t.Fatalf("workplaces shown %v, directory %q, all folders %v; want the chats of %s", m.showingWorkplaces(), m.directory, m.allFolders, second)
	}
	if last := fake.lists[len(fake.lists)-1]; last.Directory != second || last.All {
		t.Fatalf("last list request %+v, want the chats of %s", last, second)
	}
}

func TestNewChatInAWorkplaceOpensTheFormInItsFolder(t *testing.T) {
	fake, first, _ := workplacesFake(t)
	m := startedEmpty(t, fake, "/home/user/.agentcy")

	m, command := press(t, m, "n")
	m = drive(t, m, command)

	if m.screen != screenNew || m.directory != first {
		t.Fatalf("screen %v directory %q, want the new chat form in %s", m.screen, m.directory, first)
	}
}

func TestAWorkplaceWhoseFolderIsGoneStaysOnTheList(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.stores.Stores[0].Directory = filepath.Join(t.TempDir(), "missing")
	m := startedEmpty(t, fake, "/start")

	m, _ = press(t, m, "enter")

	if !m.showingWorkplaces() || m.directory != "/start" || m.popup.kind != popupError {
		t.Fatalf("workplaces shown %v, directory %q, popup %v; want an error on the list", m.showingWorkplaces(), m.directory, m.popup.kind)
	}
}

func TestWTogglesBetweenTheChatListAndTheWorkplaces(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	fake.list = ConversationList{Conversations: []ConversationSummary{{Conversation: "c", Title: "Here", Open: true}}}
	m := startedEmpty(t, fake, "/work")

	m, command := press(t, m, "w")
	m = drive(t, m, command)
	if !m.showingWorkplaces() {
		t.Fatal("w did not show the workplaces")
	}
	m, command = press(t, m, "w")
	m = drive(t, m, command)
	if m.showingWorkplaces() || m.directory != "/work" {
		t.Fatalf("workplaces shown %v directory %q, want the chats of /work", m.showingWorkplaces(), m.directory)
	}
}

func TestClickingAWorkplaceShowsItsChats(t *testing.T) {
	fake, _, second := workplacesFake(t)
	m := startedEmpty(t, fake, "/home/user/.agentcy")

	// Body rows start under the top bar; workplaces start two rows into the list, four rows each.
	m, command := click(t, m, 4, 1+2+4)
	m = drive(t, m, command)

	if m.showingWorkplaces() || m.directory != second {
		t.Fatalf("workplaces shown %v directory %q, want the chats of %s", m.showingWorkplaces(), m.directory, second)
	}
}
