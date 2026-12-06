package main

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// maxTitleLength is the core's limit for a custom chat title.
const maxTitleLength = 80

// maxMemberNameLength is the core's limit for a member name, in code points.
const maxMemberNameLength = 64

// renameState is the rename dialog over the screen, if open. It renames the chat, or the
// member named by member when that is set.
type renameState struct {
	open         bool
	conversation string
	member       string
	input        textinput.Model
}

// renamedMsg reports the result of a rename request with the title the core now shows.
type renamedMsg struct {
	conversation string
	title        string
	err          error
}

// memberRenamedMsg reports the result of a member rename request.
type memberRenamedMsg struct {
	conversation string
	result       RenamedParticipant
	err          error
}

// startRename opens the rename dialog for a conversation with its current title filled in.
func (m model) startRename(conversation string, title string) (tea.Model, tea.Cmd) {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "First line of the brief"
	input.CharLimit = maxTitleLength
	input.SetValue(cleanLine(title))
	return m.openRename(renameState{conversation: conversation, input: input})
}

// startRenameMember opens the rename dialog for a member of the open chat with its
// current name filled in.
func (m model) startRenameMember(name string) (tea.Model, tea.Cmd) {
	input := textinput.New()
	input.Prompt = ""
	input.Placeholder = "New name"
	input.CharLimit = maxMemberNameLength
	input.SetValue(cleanLine(name))
	return m.openRename(renameState{conversation: m.chat.id, member: name, input: input})
}

// openRename shows the rename dialog and moves the keys to its input.
func (m model) openRename(state renameState) (tea.Model, tea.Cmd) {
	state.open = true
	state.input.CursorEnd()
	m.rename = state
	m.resizeInputs()
	if m.chat.id != "" {
		m.chat.input.Blur()
	}
	return m, m.rename.input.Focus()
}

// renameSelected opens the rename dialog for the chat selected in the list.
func (m model) renameSelected() (tea.Model, tea.Cmd) {
	item, found := m.selectedChat()
	if !found {
		return m, nil
	}
	return m.startRename(item.Conversation, item.Title)
}

// closeRename dismisses the rename dialog and returns keys to the screen under it.
func (m model) closeRename() (tea.Model, tea.Cmd) {
	m.rename = renameState{}
	if m.screen == screenChat {
		return m.setChatFocus(m.chat.focus)
	}
	return m, nil
}

// renameKey handles a key while the rename dialog shows.
func (m model) renameKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return m.closeRename()
	case "enter":
		if m.rename.member != "" {
			return m.submitMemberRename()
		}
		return m.submitChatRename()
	}
	var command tea.Cmd
	m.rename.input, command = m.rename.input.Update(msg)
	return m, command
}

// submitChatRename sends the chat title. An empty title asks the core to use the first
// line of the brief again.
func (m model) submitChatRename() (tea.Model, tea.Cmd) {
	request := RenameRequest{Directory: m.directory, Conversation: m.rename.conversation}
	if title := strings.TrimSpace(m.rename.input.Value()); title != "" {
		request.Title = &title
	}
	client := m.client
	next, focus := m.closeRename()
	return next.(model).inform("Renaming."), tea.Batch(focus, func() tea.Msg {
		result, err := client.Rename(request)
		return renamedMsg{conversation: request.Conversation, title: result.Title, err: err}
	})
}

// submitMemberRename sends the member's new name. Enter does nothing while the name is
// empty, because a member always has a name.
func (m model) submitMemberRename() (tea.Model, tea.Cmd) {
	newName := strings.TrimSpace(m.rename.input.Value())
	if newName == "" {
		return m, nil
	}
	request := RenameParticipantRequest{
		Directory: m.directory, Conversation: m.rename.conversation, Name: m.rename.member, NewName: newName,
	}
	client := m.client
	next, focus := m.closeRename()
	return next.(model).inform("Renaming " + cleanLine(request.Name) + "."), tea.Batch(focus, func() tea.Msg {
		result, err := client.RenameParticipant(request)
		return memberRenamedMsg{conversation: request.Conversation, result: result, err: err}
	})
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

// onMemberRenamed moves a join prompt kept in memory to the new name and refreshes the
// chat. The prompt text keeps the old name; its code still joins the renamed slot.
func (m model) onMemberRenamed(msg memberRenamedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		return m.fail(msg.err), nil
	}
	previous, renamed := msg.result.Previous, msg.result.Participant
	if invitations := m.invitations[msg.conversation]; invitations != nil {
		if invitation, found := invitations[foldName(previous)]; found {
			delete(invitations, foldName(previous))
			invitation.Participant = renamed
			invitations[foldName(renamed)] = invitation
		}
	}
	m = m.showSuccess("Renamed " + cleanLine(previous) + " to " + cleanLine(renamed) + ".")
	if msg.conversation != m.chat.id {
		return m, nil
	}
	m, poll := m.refreshChat()
	return m, poll
}

// drawRename places the rename dialog in the middle of the body.
func (m model) drawRename(body []string) []string {
	width := popupWidth(m.width, popupMaxWidth)
	title := " Rename this chat "
	label := "Title "
	description := "The brief stays as it is. Leave the title empty to use the first line of the brief."
	if m.rename.member != "" {
		title = " Rename " + cleanLine(m.rename.member) + " "
		label = "Name  "
		description = "Messages, tasks, and the join code stay with the member. Teammates address it by the new name."
	}
	var lines []string
	for _, line := range wrapLines(description, width-4, "") {
		lines = append(lines, textStyle.Render(line))
	}
	lines = append(lines, "", dimStyle.Render(label)+m.rename.input.View())
	lines = append(lines, "", keyHints("⏎", "rename", "esc", "cancel"))
	box := framedBox(title, accentStyle, lines, width)
	row := max((len(body)-len(box))/2, 0)
	return overlay(body, box, row, max((m.width-width)/2, 0), m.width)
}
