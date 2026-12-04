package export

import (
	"fmt"
	"strconv"
	"strings"
)

// citations collects the messages that one concept cites, in the order of first citation,
// for its sources list and its footnotes.
type citations struct {
	bundle   *bundle
	messages []Message
	seen     map[int64]bool
}

// newCitations returns an empty citation list for a concept of bundle.
func newCitations(bundle *bundle) *citations {
	return &citations{bundle: bundle, seen: map[int64]bool{}}
}

// cite records a message and returns its footnote reference, such as "[^m42]".
func (list *citations) cite(message Message) string {
	if !list.seen[message.ID] {
		list.seen[message.ID] = true
		list.messages = append(list.messages, message)
	}
	return "[^" + sourceID(message.ID) + "]"
}

// sources returns one sources entry per cited message.
func (list *citations) sources() []source {
	entries := make([]source, 0, len(list.messages))
	for _, message := range list.messages {
		entries = append(entries, list.bundle.source(message))
	}
	return entries
}

// footnotes returns the footnote definitions, one per cited message, or "".
func (list *citations) footnotes() string {
	var builder strings.Builder
	for _, message := range list.messages {
		author := list.bundle.participant(message.Author)
		fmt.Fprintf(&builder, "[^%s]: %s by %s, %s\n", sourceID(message.ID), kindName(message.Kind),
			inline(author.Label), timestamp(message.Created))
	}
	if builder.Len() == 0 {
		return ""
	}
	return "\n" + builder.String()
}

// kindName names a message kind for people. A message without a kind is a note.
func kindName(kind string) string {
	if kind == "" {
		return "note"
	}
	return kind
}

// stateName capitalizes a state for a sentence, such as "Done".
func stateName(state string) string {
	if state == "" {
		return ""
	}
	return strings.ToUpper(state[:1]) + state[1:]
}

// conversationConcept renders conversation.md: brief, state, roster, outcome and links.
func (bundle *bundle) conversationConcept() string {
	conversation := bundle.conversation
	cited := newCitations(bundle)
	var body strings.Builder
	body.WriteString("# Brief\n\n" + fenced(conversation.Brief))
	body.WriteString("\n# State\n\n" + stateName(conversation.State) + ".")
	if conversation.Created != 0 {
		body.WriteString(" Created " + timestamp(conversation.Created) + ".")
	}
	body.WriteString("\n\n# Roster\n\n" + bundle.rosterTable())
	body.WriteString("\n# Outcome\n\n")
	if bundle.hasSummary {
		author := bundle.participant(bundle.summary.Author)
		body.WriteString("Close summary by " + inline(author.Label) + " at " + timestamp(bundle.summary.Created) + "." +
			cited.cite(bundle.summary) + "\n\n" + fenced(bundle.summary.Body))
	} else {
		body.WriteString("No close summary.\n")
	}
	if len(bundle.tasks) > 0 {
		body.WriteString("\n# Tasks\n\n" + bundle.taskEntries("tasks/"))
	}
	if len(bundle.findings) > 0 {
		body.WriteString("\n# Findings\n\n" + bundle.findingEntries("findings/"))
	}
	body.WriteString(cited.footnotes())

	var block frontmatter
	block.text("type", "Conversation")
	block.text("title", conversation.Title)
	block.text("description", firstLine(conversation.Brief))
	block.generated(conversation.Exporter, timestamp(bundle.conversationUpdated()))
	block.sources(cited.sources())
	block.text("x-agentcy-conversation", conversation.ID)
	block.text("x-agentcy-state", conversation.State)
	return block.String() + body.String()
}

// conversationUpdated returns the latest time of the data that conversation.md shows: the
// creation, the close summary, the task messages and the live findings. Other messages do
// not change the file, so they do not change its generated time.
func (bundle *bundle) conversationUpdated() int64 {
	latest := bundle.conversation.Created
	if bundle.hasSummary {
		latest = max(latest, bundle.summary.Created)
	}
	for _, task := range bundle.tasks {
		for _, event := range task.Events {
			latest = max(latest, bundle.messages[event].Created)
		}
	}
	for _, finding := range bundle.findings {
		latest = max(latest, finding.Created)
	}
	return latest
}

// rosterTable renders the participants as a GFM table.
func (bundle *bundle) rosterTable() string {
	var builder strings.Builder
	builder.WriteString("| Member | Role | Model | Actor |\n| --- | --- | --- | --- |\n")
	for _, participant := range bundle.conversation.Participants {
		role := participant.Role
		if participant.Retired {
			role += " (retired)"
		}
		fmt.Fprintf(&builder, "| %s | %s | %s | `%s` |\n", inline(participant.Label), role,
			inline(participant.Model), Actor(participant))
	}
	return builder.String()
}

// taskConcept renders one task: the task message, its state and its timeline.
func (bundle *bundle) taskConcept(task Task) string {
	cited := newCitations(bundle)
	origin := bundle.messages[task.ID]
	author := bundle.participant(origin.Author)
	var body strings.Builder
	body.WriteString("# Task\n\nAssigned by " + inline(author.Label))
	if origin.Recipient != 0 {
		body.WriteString(" to " + inline(bundle.participant(origin.Recipient).Label))
	}
	body.WriteString(" at " + timestamp(origin.Created) + "." + cited.cite(origin) + "\n\n" + fenced(origin.Body))
	body.WriteString("\n# State\n\n" + taskStateSentence(task) + "\n")
	body.WriteString("\n# Timeline\n\n")
	for _, event := range task.Events {
		body.WriteString(bundle.timelineEntry(bundle.messages[event], cited))
	}
	body.WriteString(cited.footnotes())

	var block frontmatter
	block.text("type", "Task")
	block.text("title", taskTitle(task))
	block.text("description", taskDescription(task))
	if task.State == TaskDeprecated {
		block.text("status", "deprecated")
	}
	block.generated(bundle.conversation.Exporter, timestamp(bundle.taskUpdated(task)))
	block.sources(cited.sources())
	block.text("x-agentcy-state", task.State)
	if task.Owner != "" {
		block.text("x-agentcy-owner", task.Owner)
	}
	if task.Due != 0 {
		block.text("x-agentcy-due", timestamp(task.Due))
	}
	return block.String() + body.String()
}

// taskTitle returns the title of a task, or "Task <id>" when its body has no text.
func taskTitle(task Task) string {
	if task.Title == "" {
		return "Task " + strconv.FormatInt(task.ID, 10)
	}
	return task.Title
}

// taskDescription returns the one-line description of a task for its index entry.
func taskDescription(task Task) string {
	if task.Owner == "" {
		return stateName(task.State) + ", without an owner."
	}
	return stateName(task.State) + ", owned by " + task.Owner + "."
}

// taskStateSentence describes the state, owner, due time and pending handoff of a task.
func taskStateSentence(task Task) string {
	sentence := stateName(task.State) + "."
	if task.Owner != "" {
		sentence += " Owner: " + inline(task.Owner) + "."
	}
	if task.Due != 0 {
		sentence += " Due " + timestamp(task.Due) + "."
	}
	if task.HandoffTo != "" {
		sentence += " Pending handoff to " + inline(task.HandoffTo) + "."
	}
	return sentence
}

// taskUpdated returns the time of the latest message in a task's timeline.
func (bundle *bundle) taskUpdated(task Task) int64 {
	var latest int64
	for _, event := range task.Events {
		latest = max(latest, bundle.messages[event].Created)
	}
	return latest
}

// timelineEntry renders one timeline message as a list item that cites it.
func (bundle *bundle) timelineEntry(message Message, cited *citations) string {
	entry := "* " + timestamp(message.Created) + ", " + kindName(message.Kind) + " by " +
		inline(bundle.participant(message.Author).Label)
	if message.Recipient != 0 {
		entry += " to " + inline(bundle.participant(message.Recipient).Label)
	}
	return entry + ": " + inline(firstLine(message.Body)) + cited.cite(message) + "\n"
}

// findingConcept renders one live finding with its author as the generator.
func (bundle *bundle) findingConcept(finding Message) string {
	cited := newCitations(bundle)
	author := bundle.participant(finding.Author)
	var body strings.Builder
	body.WriteString("# Finding\n\nPosted by " + inline(author.Label))
	if finding.Recipient != 0 {
		body.WriteString(" to " + inline(bundle.participant(finding.Recipient).Label))
	}
	if finding.ReplyTo != 0 {
		body.WriteString(", in reply to " + bundle.transcriptLink("../", finding.ReplyTo))
	}
	if finding.Supersedes != 0 {
		body.WriteString(", replacing " + bundle.transcriptLink("../", finding.Supersedes))
	}
	body.WriteString(", at " + timestamp(finding.Created) + "." + cited.cite(finding) + "\n\n" + fenced(finding.Body))
	body.WriteString(cited.footnotes())

	var block frontmatter
	block.text("type", "Finding")
	block.text("title", findingTitle(finding))
	block.text("description", findingDescription(finding, author))
	block.generated(Actor(author), timestamp(finding.Created))
	block.sources(cited.sources())
	if finding.Supersedes != 0 {
		block.text("x-agentcy-supersedes", sourceID(finding.Supersedes))
	}
	return block.String() + body.String()
}

// findingTitle returns the first line of a finding, or "Finding <id>" without text.
func findingTitle(finding Message) string {
	if title := firstLine(finding.Body); title != "" {
		return title
	}
	return "Finding " + strconv.FormatInt(finding.ID, 10)
}

// findingDescription returns the one-line description of a finding for its index entry.
func findingDescription(finding Message, author Participant) string {
	return "Finding by " + author.Label + " on " + date(finding.Created) + "."
}

// transcriptLink links to a message in the transcript from a file whose path to the
// bundle root is prefix, such as "../".
func (bundle *bundle) transcriptLink(prefix string, id int64) string {
	if bundle.conversation.OmitTranscript {
		return sourceID(id)
	}
	return "[" + sourceID(id) + "](" + prefix + transcriptPath + "#" + sourceID(id) + ")"
}
