// Package export renders one conversation as an Open Knowledge Format (OKF) v0.3 bundle:
// a set of Markdown files with YAML frontmatter that a person can read and an agent can
// load. It is a pure renderer. The caller reads the store and passes the data in, so the
// same data always gives the same files, except the export time in the root index.md.
//
// Agent-written text is untrusted. Frontmatter strings are written as JSON strings, which
// are valid YAML 1.2 double-quoted scalars, and message bodies appear only in fenced code
// blocks after the frontmatter, so a body cannot change metadata, add headings, raw HTML
// anchors or footnote definitions. The one exception is the body of a curated concept: a
// lead wrote it as the document itself, so it appears as Markdown after its frontmatter,
// and its x-agentcy-trust value says whether the human reviewed that text.
package export

import (
	"sort"
	"strconv"
)

// The conversation states.
const (
	StateOpen     = "open"
	StateClosed   = "closed"
	StateArchived = "archived"
)

// The participant roles, as the conversation protocol names them.
const (
	RoleWorker = "worker"
	RoleLead   = "lead"
	RoleCoLead = "co-lead"
	RoleHuman  = "human"
)

// The task states, as operator_tasks names them.
const (
	TaskOpen       = "open"
	TaskBlocked    = "blocked"
	TaskDone       = "done"
	TaskDeprecated = "deprecated"
)

// The message kinds that the renderer treats specially. A plain note has no kind.
const (
	kindTask      = "task"
	kindDone      = "done"
	kindBlocker   = "blocker"
	kindDeprecate = "deprecate"
	kindFinding   = "finding"
	kindEvent     = "event"
)

// Conversation is everything the renderer reads about one conversation.
type Conversation struct {
	ID    string
	Title string
	Brief string
	// State is StateOpen, StateClosed or StateArchived.
	State string
	// Created is the creation time in Unix seconds, zero when the store has none.
	Created        int64
	ClosedAt       int64
	CloseSummaryID int64
	OmitTranscript bool
	Participants   []Participant
	// Messages are the published messages in ascending ID order. Held sealed proposals
	// are not messages and must never be passed in.
	Messages []Message
	// Tasks are the tasks as the task rules see them, in any order.
	Tasks []Task
	// Concepts are the curated concepts, in any order.
	Concepts []Concept
	// Exporter is the actor of the files that the exporter writes itself, for example
	// "agentcy/0.9.0". See ExporterActor.
	Exporter string
}

// Participant is one participant row of the conversation.
type Participant struct {
	ID    int64
	Label string
	// Role is RoleWorker, RoleLead, RoleCoLead or RoleHuman.
	Role string
	// Model is the participant's current model, empty when unknown.
	Model   string
	Retired bool
}

// Message is one published message.
type Message struct {
	ID     int64
	Author int64
	// Recipient is the addressee's participant ID, zero for a broadcast.
	Recipient int64
	// Kind is empty for a plain note.
	Kind    string
	Body    string
	Created int64
	// ReplyTo is the ID of the message this one answers, zero without one.
	ReplyTo int64
	// Supersedes is the ID of the message this one replaces, zero without one.
	Supersedes int64
	// Files are the shared files the message carries, in file ID order. The export keeps
	// only their metadata, never their bytes.
	Files []MessageFile
}

// MessageFile is the metadata of one shared file that a message carries.
type MessageFile struct {
	ID        int64
	Name      string
	MediaType string
	Size      int64
}

// Task is one task with its state from the task rules.
type Task struct {
	// ID is the ID of the task message.
	ID    int64
	Title string
	// State is TaskOpen, TaskBlocked, TaskDone or TaskDeprecated.
	State string
	// Owner is the owner's label, empty without an owner.
	Owner string
	// HandoffTo is the label of a pending handoff target, empty without one.
	HandoffTo string
	// Due is the due time in Unix seconds, zero without one.
	Due int64
	// Events are the IDs of the task's timeline messages in ascending order, the task
	// message first.
	Events []int64
}

// Concept is one curated concept that a lead or co-lead wrote.
type Concept struct {
	// Path is the bundle path without ".md", such as "decisions/retry".
	Path  string
	Type  string
	Title string
	// Description is empty without one.
	Description string
	// Body is the curated Markdown.
	Body   string
	Tags   []string
	Status string
	// SupersededBy is the path of the replacing concept, empty without one.
	SupersededBy string
	// Author is the last writer, with its model at write time.
	Author Participant
	// Generated is the time of the last change of the type, title, description or body.
	Generated int64
	Updated   int64
	Sources   []ConceptSource
	// Verified holds the times of the human's verifications, oldest first.
	Verified []int64
	// StaleSources holds the IDs of the checked file sources whose cited lines no longer
	// match the repository, empty when the concept is not stale.
	StaleSources []string
}

// ConceptSource is one piece of evidence behind a concept: a message when Message is not
// zero, else a file resource with an optional excerpt and commit.
type ConceptSource struct {
	ID       string
	Message  int64
	Resource string
	Excerpt  string
	Commit   string
}

// The trust tiers (OKF section 5.3) that a curated concept can have.
const (
	TrustHumanReviewed = "human-reviewed"
	TrustUnverified    = "unverified"
)

// Trust returns TrustHumanReviewed when the current text revision has a verification.
func Trust(verified bool) string {
	if verified {
		return TrustHumanReviewed
	}
	return TrustUnverified
}

// File is one file of the bundle. Path is relative to the bundle root and uses "/".
type File struct {
	Path    string
	Content string
}

// defaultExporterVersion names the exporter when the release version is unknown.
const defaultExporterVersion = "core"

// ExporterActor returns the OKF actor of the exporter for a release version, or
// "agentcy/core" when the version is empty.
func ExporterActor(version string) string {
	if version == "" {
		version = defaultExporterVersion
	}
	return "agentcy/" + version
}

// Render returns the files of the bundle sorted by path. exportedAt, in Unix seconds, is
// written only to the root index.md.
func Render(conversation Conversation, exportedAt int64) []File {
	bundle := newBundle(conversation)
	files := []File{
		{Path: "index.md", Content: bundle.rootIndex(exportedAt)},
		{Path: "log.md", Content: bundle.log()},
		{Path: "conversation.md", Content: bundle.conversationConcept()},
	}
	if !conversation.OmitTranscript {
		files = append(files, File{Path: transcriptPath, Content: bundle.transcript()})
	}
	if len(bundle.tasks) > 0 {
		files = append(files, File{Path: "tasks/index.md", Content: bundle.taskIndex()})
		for _, task := range bundle.tasks {
			files = append(files, File{Path: taskPath(task.ID), Content: bundle.taskConcept(task)})
		}
	}
	if len(bundle.findings) > 0 {
		files = append(files, File{Path: "findings/index.md", Content: bundle.findingIndex()})
		for _, finding := range bundle.findings {
			files = append(files, File{Path: findingPath(finding.ID), Content: bundle.findingConcept(finding)})
		}
	}
	for _, concept := range bundle.concepts {
		files = append(files, File{Path: concept.Path + ".md", Content: bundle.curatedConcept(concept)})
	}
	sort.Slice(files, func(left, right int) bool { return files[left].Path < files[right].Path })
	return files
}

// TranscriptPath is the bundle path of the transcript.
const TranscriptPath = "references/transcript.md"

const transcriptPath = TranscriptPath

// taskPath returns the bundle path of a task concept.
func taskPath(id int64) string { return "tasks/t-" + strconv.FormatInt(id, 10) + ".md" }

// findingPath returns the bundle path of a finding concept.
func findingPath(id int64) string { return "findings/m-" + strconv.FormatInt(id, 10) + ".md" }

// sourceID returns the OKF source ID and footnote label of a message, such as "m42".
func sourceID(id int64) string { return "m" + strconv.FormatInt(id, 10) }

// bundle is a conversation indexed for rendering.
type bundle struct {
	conversation Conversation
	participants map[int64]Participant
	messages     map[int64]Message
	// tasks are sorted by ID.
	tasks []Task
	// taskOf maps each timeline message ID to its task ID.
	taskOf map[int64]int64
	// findings are the live findings in ascending ID order.
	findings []Message
	// summary is the close summary note, when hasSummary is set.
	summary    Message
	hasSummary bool
	// concepts are the curated concepts sorted by path, and conceptByPath indexes them.
	concepts      []Concept
	conceptByPath map[string]Concept
}

// newBundle indexes a conversation. An empty title or exporter gets a default, so every
// index entry has link text and every concept has a generator.
func newBundle(conversation Conversation) *bundle {
	if conversation.Title == "" {
		conversation.Title = "Conversation " + conversation.ID
	}
	if conversation.Exporter == "" {
		conversation.Exporter = ExporterActor("")
	}
	result := &bundle{
		conversation: conversation,
		participants: map[int64]Participant{},
		messages:     map[int64]Message{},
		taskOf:       map[int64]int64{},
	}
	for _, participant := range conversation.Participants {
		result.participants[participant.ID] = participant
	}
	for _, message := range conversation.Messages {
		result.messages[message.ID] = message
	}
	result.tasks = append([]Task(nil), conversation.Tasks...)
	sort.Slice(result.tasks, func(left, right int) bool { return result.tasks[left].ID < result.tasks[right].ID })
	for _, task := range result.tasks {
		for _, event := range task.Events {
			result.taskOf[event] = task.ID
		}
	}
	result.concepts = append([]Concept(nil), conversation.Concepts...)
	sort.Slice(result.concepts, func(left, right int) bool { return result.concepts[left].Path < result.concepts[right].Path })
	result.conceptByPath = map[string]Concept{}
	for _, concept := range result.concepts {
		result.conceptByPath[concept.Path] = concept
	}
	result.findings = liveFindings(conversation.Messages)
	if conversation.State != StateOpen {
		result.summary, result.hasSummary = result.messages[conversation.CloseSummaryID]
	}
	return result
}

// liveFindings returns the finding messages that no other message supersedes.
func liveFindings(messages []Message) []Message {
	superseded := map[int64]bool{}
	for _, message := range messages {
		if message.Supersedes != 0 {
			superseded[message.Supersedes] = true
		}
	}
	var findings []Message
	for _, message := range messages {
		if message.Kind == kindFinding && !superseded[message.ID] {
			findings = append(findings, message)
		}
	}
	return findings
}

// participant returns the participant with an ID, or a placeholder for an unknown ID.
func (bundle *bundle) participant(id int64) Participant {
	if participant, found := bundle.participants[id]; found {
		return participant
	}
	return Participant{ID: id, Label: "member-" + strconv.FormatInt(id, 10), Role: RoleWorker}
}

// authorActor returns the OKF actor of a message's author.
func (bundle *bundle) authorActor(message Message) string {
	return Actor(bundle.participant(message.Author))
}

// source returns the sources entry that cites a message.
func (bundle *bundle) source(message Message) source {
	return source{
		id:           sourceID(message.ID),
		resource:     bundle.messageResource(message.ID),
		author:       bundle.authorActor(message),
		lastModified: timestamp(message.Created),
	}
}

// messageResource cites the transcript when present and the original message otherwise.
func (bundle *bundle) messageResource(id int64) string {
	if bundle.conversation.OmitTranscript {
		return "urn:agentcy:conversation:" + bundle.conversation.ID + ":message:" + strconv.FormatInt(id, 10)
	}
	return "/" + transcriptPath + "#" + sourceID(id)
}
