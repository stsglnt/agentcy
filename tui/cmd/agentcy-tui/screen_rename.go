package main

import (
	tea "charm.land/bubbletea/v2"
)

// maxTitleLength is the core's limit for a custom chat title.
const maxTitleLength = 80

// renamedMsg reports the result of a rename request with the title the core now shows.
type renamedMsg struct {
	conversation string
	title        string
	err          error
}

// startRename opens the rename dialog for a conversation with its current title filled in.
func (m model) startRename(conversation string, title string) (tea.Model, tea.Cmd) {
	return m.openPrompt(textPrompt{
		kind:        promptRename,
		target:      conversation,
		title:       "Rename this chat",
		description: "The brief stays as it is. Leave the title empty to use the first line of the brief.",
		label:       "Title",
		boxHint:     "rename",
		barHint:     "rename",
		input:       newPromptInput("First line of the brief", maxTitleLength, title),
	})
}

// renameSelected opens the rename dialog for the chat selected in the list.
func (m model) renameSelected() (tea.Model, tea.Cmd) {
	item, found := m.selectedChat()
	if !found {
		return m, nil
	}
	return m.startRename(item.Conversation, item.Title)
}

// sendRename asks the core to rename a conversation. An empty title asks the core to use
// the first line of the brief again.
func (m model) sendRename(conversation string, title string) (model, tea.Cmd) {
	request := RenameRequest{Directory: m.directory, Conversation: conversation}
	if title != "" {
		request.Title = &title
	}
	client := m.client
	return m.inform("Renaming."), func() tea.Msg {
		result, err := client.Rename(request)
		return renamedMsg{conversation: request.Conversation, title: result.Title, err: err}
	}
}

// onRenamed shows the new title in the list and the open chat, then reloads the list.
func (m model) onRenamed(msg renamedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		return m.fail(msg.err), nil
	}
	for index := range m.list.items {
		if m.list.items[index].Conversation == msg.conversation {
			m.list.items[index].Title = msg.title
		}
	}
	if msg.conversation == m.chat.id {
		m.chat.view.Title = msg.title
	}
	return m.showSuccess("Chat renamed."), m.loadList()
}
