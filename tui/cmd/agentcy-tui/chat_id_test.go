package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestChatHeaderShowsTheIDAndClickingItCopiesIt(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 140, 30)
	var copied []string
	m.clipboard = func(text string) error {
		copied = append(copied, text)
		return nil
	}
	if content := ansi.Strip(m.View().Content); !strings.Contains(content, "ID "+testConversation) {
		t.Fatalf("header does not show the chat ID:\n%s", content)
	}
	var idZone *zone
	for _, candidate := range m.zones() {
		if candidate.id == "copy-id" {
			idZone = &candidate
		}
	}
	if idZone == nil {
		t.Fatal("no clickable chat ID")
	}
	m, command := click(t, m, idZone.x0+1, idZone.y)
	drive(t, m, command)
	if len(copied) != 1 || copied[0] != testConversation {
		t.Fatalf("copied = %v", copied)
	}
}

func TestChatIDIsHiddenWhenTheHeaderIsTooNarrow(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 140, 30)
	if text, _ := m.chatIDButton(30); text != "" {
		t.Fatalf("chat ID shown in 30 columns")
	}
}

func TestTabRowFitsTheFolderBeforeTheIDAndDropsItWhenNarrow(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 140, 30)
	m.home = "/home/me"
	m.chat.view.Directory = "/home/me/dev/other-repo"
	tabRow := func(width int) string {
		header := m.chatHeader(width)
		return ansi.Strip(header[len(header)-2])
	}
	idText := "ID " + testConversation
	wide := tabRow(100)
	folderAt := strings.Index(wide, "in ~/dev/other-repo")
	idAt := strings.Index(wide, idText)
	if folderAt < 0 || idAt < folderAt || ansi.StringWidth(wide) != 99 {
		t.Fatalf("wide tab row lacks the folder before the ID:\n%q", wide)
	}
	idButton, _ := m.chatIDButton(60)
	tabs, _ := m.chatTabButtons()
	narrowWidth := 1 + ansi.StringWidth(tabs) + 2 + ansi.StringWidth(idButton) + 1
	narrow := tabRow(narrowWidth)
	if !strings.Contains(narrow, idText) || strings.Contains(narrow, "other-repo") {
		t.Fatalf("narrow tab row must keep the ID and drop the folder:\n%q", narrow)
	}
}

func TestReadCommandNamesOnlyTheConversation(t *testing.T) {
	want := "agentcy show " + testConversation
	if got := readCommand(testConversation); got != want {
		t.Fatalf("readCommand = %q, want %q", got, want)
	}
}

func TestShellQuoteQuotesUnsafeText(t *testing.T) {
	if got, want := shellQuote("it's mine"), `'it'\''s mine'`; got != want {
		t.Fatalf("shellQuote = %q, want %q", got, want)
	}
}

func TestChatMenusOfferTheIDAndTheReadCommand(t *testing.T) {
	m := chatModel(t, &fakeOperator{})
	ids := map[string]bool{}
	for _, item := range m.chatConversationMenuItems() {
		ids[item.id] = true
	}
	for _, item := range m.listItemMenuItems(ConversationSummary{Conversation: testConversation, Title: "T"}) {
		ids[item.id] = true
	}
	for _, id := range []string{"chat:copy-id", "chat:copy-read-command", "list:copy-id", "list:copy-read-command"} {
		if !ids[id] {
			t.Errorf("menu item %s is missing", id)
		}
	}
}
