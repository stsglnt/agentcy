// Package sessiontitle builds the title that an agent gives its own session in its app,
// such as Claude Desktop or Codex. The title starts with the last characters of the
// conversation ID in square brackets, so the human can tell the chats of sessions apart, then the member's name and
// role, so a short sidebar entry still shows who the session is, and then names the
// subject: the shared job at join time, the task title after the lead assigns a task.
package sessiontitle

import (
	"strings"
	"unicode/utf8"
)

// idTagLength is how many trailing characters of the conversation ID a title keeps. The
// full ID is 24 hex digits, too long for a sidebar; 4 tell a person's chats apart.
const idTagLength = 4

// subjectLength is the longest subject a title keeps, in code points. App sidebars show
// few characters, and the name and role come first.
const subjectLength = 60

// Format returns "[<ID tag>] <name> (<role>) - <subject>". It drops the role when
// it repeats the name ("Lead - <subject>") and leaves out any empty part. The ID tag is
// the last idTagLength characters of the conversation ID. The subject is the first
// non-empty line of text, shortened to subjectLength code points.
func Format(conversation, name, role, text string) string {
	title := memberTitle(name, role, text)
	if conversation == "" || title == "" {
		return title
	}
	return "[" + idTag(conversation) + "] " + title
}

// idTag returns the last idTagLength characters of a conversation ID.
func idTag(conversation string) string {
	if len(conversation) <= idTagLength {
		return conversation
	}
	return conversation[len(conversation)-idTagLength:]
}

// memberTitle returns "<name> (<role>) - <subject>" without the conversation ID.
func memberTitle(name, role, text string) string {
	label := name
	if role != "" && !strings.EqualFold(name, role) {
		if label != "" {
			label += " (" + role + ")"
		} else {
			label = role
		}
	}
	subject := Subject(text)
	if label == "" || subject == "" {
		return label + subject
	}
	return label + " - " + subject
}

// Subject returns the first non-empty line of text with its white space collapsed, cut
// to subjectLength code points with "..." at the end when it is longer.
func Subject(text string) string {
	for line := range strings.Lines(text) {
		subject := strings.Join(strings.Fields(line), " ")
		if subject == "" {
			continue
		}
		if utf8.RuneCountInString(subject) > subjectLength {
			runes := []rune(subject)
			return strings.TrimRight(string(runes[:subjectLength-3]), " ") + "..."
		}
		return subject
	}
	return ""
}

// RenameRequest asks an agent to give its session the title. Apps differ: some let the
// agent rename the session, others title it from the first message, so the request is
// conditional.
func RenameRequest(title string) string {
	return `If your app lets you rename this session, set its title to "` + title + `".`
}
