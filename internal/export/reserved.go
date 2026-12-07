package export

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/witseko/agentcy/internal/files"
)

// This file renders the files that are not concepts: the index files (OKF section 8), the
// log (section 9) and the transcript, which has no frontmatter so that OKF consumers skip
// it.

// rootIndex renders the bundle-root index.md with the bundle metadata.
func (bundle *bundle) rootIndex(exportedAt int64) string {
	conversation := bundle.conversation
	var block frontmatter
	block.text("okf_version", "0.3")
	block.text("title", conversation.Title)
	block.text("description", firstLine(conversation.Brief))
	block.text("x-agentcy-conversation", conversation.ID)
	block.text("x-agentcy-exported-at", timestamp(exportedAt))
	if count := len(conversation.Messages); count > 0 {
		block.number("x-agentcy-last-message", conversation.Messages[count-1].ID)
	} else {
		block.null("x-agentcy-last-message")
	}

	var body strings.Builder
	body.WriteString("# Conversation\n\n")
	body.WriteString(indexEntry(inline(conversation.Title), "conversation.md", firstLine(conversation.Brief)))
	if len(bundle.concepts) > 0 {
		body.WriteString("\n# Concepts\n\n" + bundle.conceptEntries())
	}
	if len(bundle.tasks) > 0 {
		body.WriteString("\n# Tasks\n\n" + indexEntry("Tasks", "tasks/", bundle.taskCounts()))
	}
	if len(bundle.findings) > 0 {
		body.WriteString("\n# Findings\n\n" + indexEntry("Findings", "findings/", countPhrase(len(bundle.findings), "live finding")+"."))
	}
	body.WriteString("\n# References\n\n")
	body.WriteString(indexEntry("Log", "log.md", "Dated history of the conversation, newest first."))
	if !conversation.OmitTranscript {
		body.WriteString(indexEntry("Transcript", transcriptPath, "Every published message, oldest first."))
	}
	return block.String() + body.String()
}

// indexEntry renders one index list item. title is Markdown already; description is
// plain text.
func indexEntry(title, target, description string) string {
	return "* [" + title + "](" + target + ") - " + inline(description) + "\n"
}

// countPhrase returns "1 task" or "3 tasks".
func countPhrase(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(count) + " " + noun + "s"
}

// taskCounts describes the tasks by state, such as "3 tasks: 1 open, 2 done.".
func (bundle *bundle) taskCounts() string {
	counts := map[string]int{}
	for _, task := range bundle.tasks {
		counts[task.State]++
	}
	var parts []string
	for _, state := range []string{TaskOpen, TaskBlocked, TaskDone, TaskDeprecated} {
		if counts[state] > 0 {
			parts = append(parts, strconv.Itoa(counts[state])+" "+state)
		}
	}
	return countPhrase(len(bundle.tasks), "task") + ": " + strings.Join(parts, ", ") + "."
}

// taskIndex renders tasks/index.md.
func (bundle *bundle) taskIndex() string {
	return "# Tasks\n\n" + bundle.taskEntries("")
}

// taskEntries lists the tasks with links relative to prefix.
func (bundle *bundle) taskEntries(prefix string) string {
	var builder strings.Builder
	for _, task := range bundle.tasks {
		target := prefix + strings.TrimPrefix(taskPath(task.ID), "tasks/")
		builder.WriteString(indexEntry(inline(taskTitle(task)), target, taskDescription(task)))
	}
	return builder.String()
}

// findingIndex renders findings/index.md.
func (bundle *bundle) findingIndex() string {
	return "# Findings\n\n" + bundle.findingEntries("")
}

// findingEntries lists the live findings with links relative to prefix.
func (bundle *bundle) findingEntries(prefix string) string {
	var builder strings.Builder
	for _, finding := range bundle.findings {
		target := prefix + strings.TrimPrefix(findingPath(finding.ID), "findings/")
		author := bundle.participant(finding.Author)
		builder.WriteString(indexEntry(inline(findingTitle(finding)), target, findingDescription(finding, author)))
	}
	return builder.String()
}

// logEntry is one line of log.md. Entries sort by created, then by order, newest first.
type logEntry struct {
	created int64
	order   int64
	text    string
}

// log renders log.md: entries grouped by UTC date, newest date first.
func (bundle *bundle) log() string {
	entries := bundle.logEntries()
	sort.SliceStable(entries, func(left, right int) bool {
		if entries[left].created != entries[right].created {
			return entries[left].created > entries[right].created
		}
		return entries[left].order > entries[right].order
	})
	var builder strings.Builder
	builder.WriteString("# Conversation Log\n")
	currentDate := ""
	for _, entry := range entries {
		if day := date(entry.created); day != currentDate {
			currentDate = day
			builder.WriteString("\n## " + day + "\n\n")
		}
		builder.WriteString("* " + entry.text + "\n")
	}
	return builder.String()
}

// logEntries returns the creation, the task events, the live findings and the close of the
// conversation, unsorted.
func (bundle *bundle) logEntries() []logEntry {
	var entries []logEntry
	if created := bundle.conversation.Created; created != 0 {
		entries = append(entries, logEntry{created: created, text: "**Creation**: Conversation created."})
	}
	live := map[int64]bool{}
	for _, finding := range bundle.findings {
		live[finding.ID] = true
	}
	for _, message := range bundle.conversation.Messages {
		text := bundle.messageLogText(message, live[message.ID])
		if text != "" {
			entries = append(entries, logEntry{created: message.Created, order: message.ID, text: text + " (" + bundle.transcriptLink("", message.ID) + ")."})
		}
	}
	if closed, found := bundle.closeEntry(); found {
		entries = append(entries, closed)
	}
	return entries
}

// taskEventVerbs maps the task message kinds that log.md records to their entry label
// and verb.
var taskEventVerbs = map[string][2]string{
	kindTask:      {"Assignment", "assigned by"},
	kindDone:      {"Completion", "done, reported by"},
	kindBlocker:   {"Blocker", "blocked, reported by"},
	kindDeprecate: {"Deprecation", "deprecated by"},
}

// messageLogText returns the log text of a task event, a live finding or a concept event
// without its final period, or "".
func (bundle *bundle) messageLogText(message Message, liveFinding bool) string {
	if text := bundle.conceptLogText(message); text != "" {
		return text
	}
	author := inline(bundle.participant(message.Author).Label)
	if liveFinding {
		link := "[" + inline(findingTitle(message)) + "](" + findingPath(message.ID) + ")"
		return "**Finding**: " + link + " by " + author
	}
	verbs, isTaskEvent := taskEventVerbs[message.Kind]
	taskID, inTask := bundle.taskOf[message.ID]
	if !isTaskEvent || !inTask {
		return ""
	}
	task := bundle.taskByID(taskID)
	link := "[" + inline(taskTitle(task)) + "](" + taskPath(taskID) + ")"
	verb := verbs[1]
	if message.Kind == kindTask && message.Recipient != 0 {
		verb = "assigned to " + inline(bundle.participant(message.Recipient).Label) + " by"
	}
	return fmt.Sprintf("**%s**: %s %s %s", verbs[0], link, verb, author)
}

// taskByID returns the task with an ID. The ID comes from taskOf, so the task exists.
func (bundle *bundle) taskByID(id int64) Task {
	index := sort.Search(len(bundle.tasks), func(index int) bool { return bundle.tasks[index].ID >= id })
	return bundle.tasks[index]
}

// closeEntry records a close when the store knows its actual time.
func (bundle *bundle) closeEntry() (logEntry, bool) {
	conversation := bundle.conversation
	if conversation.State == StateOpen || conversation.ClosedAt == 0 {
		return logEntry{}, false
	}
	entry := logEntry{created: conversation.ClosedAt, text: "**Closing**: Conversation closed."}
	if count := len(conversation.Messages); count > 0 {
		entry.order = conversation.Messages[count-1].ID + 1
	}
	if bundle.hasSummary {
		entry.text = "**Closing**: Conversation closed with a summary (" + bundle.transcriptLink("", bundle.summary.ID) + ")."
	}
	return entry, true
}

// transcript renders references/transcript.md: every published message with an anchor
// that "#m<ID>" resolves to.
func (bundle *bundle) transcript() string {
	var builder strings.Builder
	builder.WriteString("# Transcript\n\nEvery published message of the conversation, oldest first. " +
		"Message bodies are shown verbatim in code blocks.\n")
	for _, message := range bundle.conversation.Messages {
		builder.WriteString(bundle.transcriptMessage(message))
	}
	return builder.String()
}

// transcriptMessage renders one message with its anchor, header and body.
func (bundle *bundle) transcriptMessage(message Message) string {
	id := sourceID(message.ID)
	author := bundle.participant(message.Author)
	var builder strings.Builder
	builder.WriteString("\n<a id=\"" + id + "\"></a>\n\n## " + id + "\n\n")
	builder.WriteString("* Kind: " + kindName(message.Kind) + "\n")
	builder.WriteString("* Author: " + inline(author.Label) + " (`" + Actor(author) + "`)\n")
	if message.Recipient != 0 {
		builder.WriteString("* To: " + inline(bundle.participant(message.Recipient).Label) + "\n")
	}
	if message.ReplyTo != 0 {
		builder.WriteString("* Reply to: [" + sourceID(message.ReplyTo) + "](#" + sourceID(message.ReplyTo) + ")\n")
	}
	if message.Supersedes != 0 {
		builder.WriteString("* Replaces: [" + sourceID(message.Supersedes) + "](#" + sourceID(message.Supersedes) + ")\n")
	}
	for _, file := range message.Files {
		builder.WriteString(fmt.Sprintf("* File: #%d %s (%s, %s)\n", file.ID, inline(file.Name), inline(file.MediaType), files.SizeText(file.Size)))
	}
	builder.WriteString("* Time: " + timestamp(message.Created) + "\n\n" + fenced(message.Body))
	return builder.String()
}
