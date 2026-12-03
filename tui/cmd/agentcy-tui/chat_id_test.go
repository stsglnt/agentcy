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

func TestReadCommandQuotesTheWorkspace(t *testing.T) {
	m := newModel(&fakeOperator{}, "/work/it's mine")
	want := "agentcy show " + testConversation + ` --workspace '/work/it'\''s mine'`
	if got := m.readCommand(testConversation); got != want {
		t.Fatalf("readCommand = %q, want %q", got, want)
	}
	m = newModel(&fakeOperator{}, "/work/repo")
	if got := m.readCommand(testConversation); !strings.HasSuffix(got, " --workspace /work/repo") {
		t.Fatalf("readCommand = %q", got)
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
