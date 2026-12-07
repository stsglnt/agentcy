package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/station"
	"github.com/witseko/agentcy/internal/wire"
)

const (
	operatorKeyFile = wire.OperatorKeyFileName
	socketFile      = wire.SocketFileName
	// The core answers this when a request does not match its schema. The UI sends only
	// requests that match its own core version, so a mismatch means a stale core.
	invalidArgumentsError = wire.InvalidArguments
	coreVersionHelp       = "The running core is likely an older version. Stop it with 'make stop-core' in the agentcy clone and restart the UI"
	callTimeout           = 10 * time.Second
)

// errCoreUnreachable marks a failed dial, for example after the core exited while idle.
var errCoreUnreachable = wire.ErrCoreUnreachable

// CoreError carries the error text that the core returned for one request.
type CoreError struct {
	Message string
}

// Error returns the core's error text, with a restart hint when the core rejects the request schema.
func (e *CoreError) Error() string {
	if e.Message == invalidArgumentsError {
		return e.Message + ". " + coreVersionHelp
	}
	return e.Message
}

// Operator is the set of operator protocol actions that the UI uses.
type Operator interface {
	Info() (CoreInfo, error)
	Plugins() (PluginList, error)
	List(request ListRequest) (ConversationList, error)
	Show(request ShowRequest) (ConversationView, error)
	Tasks(request TasksRequest) (TaskList, error)
	Concepts(request ConceptsRequest) (ConceptList, error)
	ConceptDetail(request ConceptsRequest) (Concept, error)
	VerifyConcept(request VerifyConceptRequest) (Concept, error)
	Create(request CreateRequest) (CreatedConversation, error)
	Invite(request InviteRequest) (JoinInvitation, error)
	OpenInvite(request OpenInviteRequest) (OpenInviteStatus, error)
	Launch(request LaunchRequest) (LaunchQueued, error)
	Ping(request PingRequest) (PingResult, error)
	Retire(request RetireRequest) (RetiredParticipant, error)
	SetRole(request SetRoleRequest) (ParticipantRoleChanged, error)
	RenameParticipant(request RenameParticipantRequest) (RenamedParticipant, error)
	SetMemberBudget(request SetMemberBudgetRequest) (MemberBudgetUpdated, error)
	Post(request PostRequest) (PostedMessage, error)
	Close(request CloseRequest) (ClosedConversation, error)
	Reopen(request ReopenRequest) (ReopenedConversation, error)
	Pause(request PauseRequest) (PausedConversation, error)
	Resume(request PauseRequest) (ResumedConversation, error)
	Archive(request ArchiveRequest) (ArchivedConversation, error)
	Rename(request RenameRequest) (RenamedConversation, error)
	SetGoal(request SetGoalRequest) (GoalSet, error)
	Search(request SearchRequest) (SearchResults, error)
	Stores() (WorkplaceList, error)
	Station() (StationView, error)
	File(request FileRequest) (SharedFileLocation, error)
}

// StationRequest asks the core for the station snapshot and the busiest processes. It takes
// no fields besides the envelope.
type StationRequest struct{}

// Station wire types alias the canonical definitions in internal/station.
type (
	StationCPU     = station.CPU
	StationMemory  = station.Memory
	StationRun     = station.RunEntry
	StationQueued  = station.QueueEntry
	Station        = station.Snapshot
	StationProcess = station.Process
	StationView    = station.View
)

// StoresRequest asks the core for its stores. It takes no fields besides the envelope.
type StoresRequest struct{}

// Workplace is one store of the core: the conversations of one project folder. Directory
// is the project folder of its newest conversation that has one, or "" when none has.
type Workplace struct {
	Key           string `json:"key"`
	Directory     string `json:"directory"`
	Conversations int    `json:"conversations"`
	LastActivity  *int64 `json:"last_activity"`
}

// WorkplaceList holds the stores of the core, the most recently active first.
type WorkplaceList struct {
	Stores []Workplace `json:"stores"`
}

// InfoRequest asks the running core daemon for its version. It takes no fields besides
// the envelope.
type InfoRequest struct{}

// CoreInfo holds the version reported by the running core daemon.
type CoreInfo struct {
	Version string `json:"version"`
}

// PluginsRequest lists configured plugins. It takes no fields besides the envelope.
type PluginsRequest struct{}

// ListRequest lists the active or archived conversations of a checkout's folder, or of
// every folder when All is set.
type ListRequest struct {
	Directory string `json:"directory"`
	Archived  bool   `json:"archived,omitempty"`
	All       bool   `json:"all,omitempty"`
}

// ShowRequest reads status, the brief and one transcript page: forward after a cursor,
// the newest page when Tail is set, or an older page before a message ID.
type ShowRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	After        int64  `json:"after"`
	Before       *int64 `json:"before,omitempty"`
	Tail         bool   `json:"tail,omitempty"`
}

// TasksRequest lists every task in a conversation with its current state and timeline.
type TasksRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
}

// ConceptsRequest lists the curated concepts of a conversation, sorted by path.
type ConceptsRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Path         string `json:"path,omitempty"`
}

// VerifyConceptRequest records the human review of one concept, which also makes it stable.
type VerifyConceptRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Path         string `json:"path"`
	Revision     int64  `json:"revision"`
}

// CreateRequest creates a conversation in which every slot is an invitation.
type CreateRequest struct {
	Directory  string   `json:"directory"`
	Brief      string   `json:"brief"`
	Lead       string   `json:"lead"`
	Invitees   []string `json:"invitees"`
	OpenInvite bool     `json:"open_invite,omitempty"`
	Isolated   bool     `json:"isolated,omitempty"`
}

// InviteRequest adds a slot or reissues the unused code of an existing slot. With Reinvite,
// a joined or retired member gets a new code and its previous chat loses access.
type InviteRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	Reinvite     bool   `json:"reinvite,omitempty"`
}

// OpenInviteRequest enables, rotates, or disables a reusable room-level join code.
type OpenInviteRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Enabled      bool   `json:"enabled"`
}

// LaunchRequest fills a slot with a fresh run from a configured plugin.
type LaunchRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	Plugin       string `json:"plugin"`
	Relaunch     bool   `json:"relaunch,omitempty"`
}

// PingRequest checks a participant's live connection and wakes a waiting read.
type PingRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
}

// PingResult reports the outcome of an out-of-band participant ping.
type PingResult struct {
	Participant string `json:"participant"`
	Status      string `json:"status"`
	Listening   bool   `json:"listening"`
	Connected   bool   `json:"connected"`
	Woke        bool   `json:"woke"`
	PingRTTMs   *int64 `json:"ping_rtt_ms,omitempty"`
	LaunchState string `json:"launch_state,omitempty"`
	IdleSeconds *int64 `json:"idle_seconds,omitempty"`
}

// RetireRequest retires a participant from an open conversation.
type RetireRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
}

// SetRoleRequest changes an active participant's role in an open conversation.
type SetRoleRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	Role         string `json:"role"`
}

// RenameParticipantRequest gives an active participant a new name in an open conversation.
type RenameParticipantRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	NewName      string `json:"new_name"`
}

// PostRequest posts a note or question as the human.
type PostRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	SubmissionID string `json:"submission_id"`
	Body         string `json:"body"`
	Kind         string `json:"kind,omitempty"`
	To           string `json:"to,omitempty"`
}

// CloseRequest closes a conversation with an optional summary.
type CloseRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Summary      string `json:"summary,omitempty"`
	// DeprecateTasks ends every unfinished task as deprecated in the same step.
	DeprecateTasks bool `json:"deprecate_tasks,omitempty"`
}

// ReopenRequest reopens a closed conversation with an optional note.
type ReopenRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Note         string `json:"note,omitempty"`
}

// PauseRequest pauses or resumes an open conversation with an optional note.
type PauseRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Note         string `json:"note,omitempty"`
}

// ArchiveRequest moves a closed conversation to the archive, or back to the active list.
type ArchiveRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Archived     bool   `json:"archived"`
	// DeprecateTasks ends every unfinished task as deprecated in the same step.
	DeprecateTasks bool `json:"deprecate_tasks,omitempty"`
}

// RenameRequest sets a custom title. A nil Title uses the first line of the brief again.
type RenameRequest struct {
	Directory    string  `json:"directory"`
	Conversation string  `json:"conversation"`
	Title        *string `json:"title"`
}

// SetGoalRequest sets, changes, or clears the team goal (nil Member) or one member's goal.
// An empty Text clears the goal and must not carry a State. A nil State means active.
type SetGoalRequest struct {
	Directory    string  `json:"directory"`
	Conversation string  `json:"conversation"`
	Member       *string `json:"member,omitempty"`
	Text         string  `json:"text"`
	State        *string `json:"state,omitempty"`
}

// SearchRequest finds words in every brief and published message of the checkout's folder,
// or of every folder when All is set.
type SearchRequest struct {
	Directory string `json:"directory"`
	Query     string `json:"query"`
	All       bool   `json:"all,omitempty"`
}

// FileRequest asks for the location of one live shared file of a conversation, so the
// human can open it.
type FileRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	File         int64  `json:"file"`
}

// SharedFileLocation is the absolute path of a stored shared file with its display name
// and media type. The UI verifies the path before it opens the file.
type SharedFileLocation struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
}

// SetMemberBudgetRequest binds a model name and/or starting token budget to one participant.
type SetMemberBudgetRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	Model        string `json:"model,omitempty"`
	TokenBudget  *int64 `json:"token_budget,omitempty"`
}

// MemberBudgetUpdated confirms a participant's updated model and/or starting token budget.
type MemberBudgetUpdated struct {
	Participant string `json:"participant"`
	Model       string `json:"model,omitempty"`
	TokenBudget *int64 `json:"token_budget,omitempty"`
}

// PluginSummary names one configured plugin and its model.
type PluginSummary struct {
	Name  string `json:"name"`
	Model string `json:"model"`
}

// PluginList lists the configured plugins.
type PluginList struct {
	Plugins []PluginSummary `json:"plugins"`
}

// ConversationSummary summarizes one conversation for the list screen. Directory is the
// conversation's project folder, or "" when it has none or the core is older.
type ConversationSummary struct {
	Conversation string `json:"conversation"`
	Title        string `json:"title"`
	Directory    string `json:"directory,omitempty"`
	Open         bool   `json:"open"`
	Paused       bool   `json:"paused,omitempty"`
	Created      *int64 `json:"created"`
	Members      int    `json:"members"`
	Joined       int    `json:"joined"`
}

// ConversationList holds up to 100 conversations, newest first.
type ConversationList struct {
	Conversations []ConversationSummary `json:"conversations"`
}

// OpenTask identifies one unfinished task of a member, with its due time as Unix seconds.
type OpenTask struct {
	ID      int64 `json:"id"`
	Blocked *bool `json:"blocked,omitempty"`
	Due     int64 `json:"due,omitempty"`
	Overdue bool  `json:"overdue,omitempty"`
}

// TaskEvent is one message in a task's timeline.
type TaskEvent struct {
	ID      int64  `json:"id"`
	Author  string `json:"author"`
	Body    string `json:"body"`
	Created int64  `json:"created"`
	Kind    string `json:"kind,omitempty"`
	To      string `json:"to,omitempty"`
	ReplyTo *int64 `json:"reply_to,omitempty"`
}

// TaskDetail holds one task's summary, owner, state, due time (Unix seconds), and chronological events.
type TaskDetail struct {
	ID               int64       `json:"id"`
	Title            string      `json:"title"`
	Body             string      `json:"body"`
	Author           string      `json:"author"`
	Owner            string      `json:"owner"`
	State            string      `json:"state"`
	Created          int64       `json:"created"`
	Updated          int64       `json:"updated"`
	PendingHandoffTo string      `json:"pending_handoff_to,omitempty"`
	Due              int64       `json:"due,omitempty"`
	Overdue          bool        `json:"overdue,omitempty"`
	Events           []TaskEvent `json:"events"`
}

// TaskList holds every task in a conversation, newest first.
type TaskList struct {
	Tasks []TaskDetail `json:"tasks"`
}

// ConceptSource is one piece of evidence behind a concept: a message, or a file with an
// excerpt and a commit.
type ConceptSource struct {
	ID       string  `json:"id"`
	Message  *int64  `json:"message"`
	Resource *string `json:"resource"`
	Excerpt  *string `json:"excerpt"`
	Commit   *string `json:"commit"`
	// Checked is true when the core checked the quoted lines against the repository.
	Checked bool `json:"checked"`
}

// ConceptVerification records one human review of a concept.
type ConceptVerification struct {
	By       string `json:"by"`
	At       int64  `json:"at"`
	Revision int64  `json:"revision"`
}

// ConceptSummary is the list row for a curated note. Its text is untrusted agent text.
type ConceptSummary struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Trust  string `json:"trust"`
	// Stale is true when a checked file source no longer matches its cited lines.
	Stale        bool     `json:"stale"`
	StaleSources []string `json:"stale_sources"`
	Updated      int64    `json:"updated"`
}

// Concept is a curated note with its text, sources, and reviews.
type Concept struct {
	ConceptSummary
	Description   *string               `json:"description"`
	Body          string                `json:"body"`
	Tags          []string              `json:"tags"`
	SupersededBy  *string               `json:"superseded_by"`
	Author        string                `json:"author"`
	AuthorModel   *string               `json:"author_model"`
	Generated     int64                 `json:"generated"`
	Revision      int64                 `json:"revision"`
	Sources       []ConceptSource       `json:"sources"`
	Verifications []ConceptVerification `json:"verifications"`
}

// ConceptList holds the concept summaries of a conversation, sorted by path.
type ConceptList struct {
	Conversation string           `json:"conversation"`
	Concepts     []ConceptSummary `json:"concepts"`
}

// MemberUsage reports one member's token spend and remaining budget.
type MemberUsage struct {
	Model               string   `json:"model,omitempty"`
	ConversationTokens  int64    `json:"conversation_tokens"`
	InputTokens         int64    `json:"input_tokens"`
	OutputTokens        int64    `json:"output_tokens"`
	CacheReadTokens     int64    `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64    `json:"cache_creation_tokens,omitempty"`
	ModelTokensUsed     int64    `json:"model_tokens_used"`
	EstimatedTokens     int64    `json:"estimated_tokens"`
	ActualTokens        *int64   `json:"actual_tokens,omitempty"`
	Source              string   `json:"source"`
	InitialTokens       *int64   `json:"initial_tokens,omitempty"`
	RemainingTokens     *int64   `json:"remaining_tokens,omitempty"`
	UsedPercent         *float64 `json:"used_percent,omitempty"`
	RemainingPercent    *float64 `json:"remaining_percent,omitempty"`
	Status              string   `json:"status,omitempty"`
	ContextPercent      *int64   `json:"context_percent,omitempty"`
}

// TokenBalance summarizes whether active models are spending evenly against their budgets.
type TokenBalance struct {
	Balanced            bool     `json:"balanced"`
	ImbalanceGapPercent float64  `json:"imbalance_gap_percent"`
	Overloaded          []string `json:"overloaded,omitempty"`
	Preferred           []string `json:"preferred,omitempty"`
	Recommendation      string   `json:"recommendation,omitempty"`
}

// ConversationUsage sums the tokens all agents spent: actual where known, else estimated.
type ConversationUsage struct {
	TotalTokens      int64 `json:"total_tokens"`
	ActualTokens     int64 `json:"actual_tokens"`
	EstimatedTokens  int64 `json:"estimated_tokens"`
	ActualMembers    int64 `json:"actual_members"`
	EstimatedMembers int64 `json:"estimated_members"`
	CachedTokens     int64 `json:"cached_tokens,omitempty"`
}

// MemberStatus reports one member's role, state, launch state, open tasks and usage.
// Checkpoint is the ID of the member's latest checkpoint message, when it has posted one.
type MemberStatus struct {
	Role        string       `json:"role"`
	State       string       `json:"state"`
	LaunchState string       `json:"launch_state,omitempty"`
	IdleSeconds *int64       `json:"idle_seconds,omitempty"`
	Listening   bool         `json:"listening,omitempty"`
	Connected   bool         `json:"connected,omitempty"`
	Messages    *int64       `json:"messages,omitempty"`
	OpenTasks   []OpenTask   `json:"open_tasks,omitempty"`
	Usage       *MemberUsage `json:"usage,omitempty"`
	Checkpoint  *int64       `json:"checkpoint,omitempty"`
	// Goal and GoalState are the member's goal, left out when it has none.
	Goal      string `json:"goal,omitempty"`
	GoalState string `json:"goal_state,omitempty"`
}

// ConversationStatus reports whether the conversation is open and how each member stands.
type ConversationStatus struct {
	Open       bool                    `json:"open"`
	Paused     bool                    `json:"paused,omitempty"`
	Members    map[string]MemberStatus `json:"members"`
	OpenInvite bool                    `json:"open_invite,omitempty"`
	// Goal and GoalState are the team goal, left out when it has none.
	Goal          string             `json:"goal,omitempty"`
	GoalState     string             `json:"goal_state,omitempty"`
	Round         string             `json:"round,omitempty"`
	RoundDeadline *int64             `json:"round_deadline,omitempty"`
	TokenBalance  *TokenBalance      `json:"token_balance,omitempty"`
	TokenUsage    *ConversationUsage `json:"token_usage,omitempty"`
	// Station is nil for a closed conversation or an older core.
	Station *Station `json:"station,omitempty"`
}

// TranscriptMessage is one published message.
type TranscriptMessage struct {
	ID      int64  `json:"id"`
	Label   string `json:"label"`
	Body    string `json:"body"`
	Created int64  `json:"created"`
	Kind    string `json:"kind,omitempty"`
	To      string `json:"to,omitempty"`
	ReplyTo *int64 `json:"reply_to,omitempty"`
	// Files are the shared files the message carries, left out when it has none.
	Files []TranscriptFile `json:"files,omitempty"`
}

// TranscriptFile is the metadata of one shared file on a message. Name is the display name
// the worker gave; it is untrusted text and never names a path.
type TranscriptFile struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	// Expired is set once the file was deleted at close or after its maximum age.
	Expired bool `json:"expired,omitempty"`
	// ExpiresAt is the Unix time when a live file reaches its maximum age.
	ExpiresAt int64 `json:"expires_at,omitempty"`
}

// ConversationView holds the title, brief, status and one transcript page. Directory is the
// conversation's project folder, or "" when it has none or the core is older.
type ConversationView struct {
	Conversation  string              `json:"conversation"`
	Title         string              `json:"title"`
	Directory     string              `json:"directory,omitempty"`
	Brief         string              `json:"brief"`
	Created       *int64              `json:"created"`
	Archived      bool                `json:"archived"`
	Status        ConversationStatus  `json:"status"`
	Messages      []TranscriptMessage `json:"messages"`
	More          bool                `json:"more"`
	Cursor        int64               `json:"cursor"`
	TotalMessages *int                `json:"total_messages,omitempty"`
	// FilesRemovedThrough is the highest file ID removed by a close in this conversation.
	FilesRemovedThrough int64 `json:"files_removed_through,omitempty"`
}

// JoinInvitation holds a slot's join code and a ready join prompt. The code is a secret.
type JoinInvitation struct {
	Participant string `json:"participant"`
	Role        string `json:"role"`
	Code        string `json:"code"`
	JoinPrompt  string `json:"join_prompt"`
}

// OpenInviteInvitation holds a reusable room-level join code and a ready join prompt.
type OpenInviteInvitation struct {
	Code       string `json:"code"`
	JoinPrompt string `json:"join_prompt"`
}

// OpenInviteStatus reports whether a conversation has an active reusable invite code.
type OpenInviteStatus struct {
	OpenInvite bool   `json:"open_invite"`
	Code       string `json:"code,omitempty"`
	JoinPrompt string `json:"join_prompt,omitempty"`
}

// CreatedConversation holds the new conversation with one invitation per slot.
type CreatedConversation struct {
	Conversation  string                `json:"conversation"`
	Invitations   []JoinInvitation      `json:"invitations"`
	Roster        map[string]string     `json:"roster"`
	OpenInvite    *OpenInviteInvitation `json:"open_invite,omitempty"`
	Round         string                `json:"round,omitempty"`
	RoundDeadline *int64                `json:"round_deadline,omitempty"`
}

// LaunchQueued reports the assignment that will fill the slot.
type LaunchQueued struct {
	AssignmentID string `json:"assignment_id"`
	State        string `json:"state"`
}

// RetiredParticipant confirms that a participant has been retired.
type RetiredParticipant struct {
	Participant string `json:"participant"`
	Retired     bool   `json:"retired"`
}

// ParticipantRoleChanged confirms a participant's new role and the updated roster.
type ParticipantRoleChanged struct {
	Participant string            `json:"participant"`
	Role        string            `json:"role"`
	Roster      map[string]string `json:"roster"`
}

// RenamedParticipant confirms a participant's new and previous names and the updated roster.
type RenamedParticipant struct {
	Participant string            `json:"participant"`
	Previous    string            `json:"previous"`
	Roster      map[string]string `json:"roster"`
}

// PostedMessage holds the ID of the posted message.
type PostedMessage struct {
	MessageID int64 `json:"message_id"`
}

// ClosedConversation confirms that the conversation is closed.
type ClosedConversation struct {
	Closed bool `json:"closed"`
}

// ReopenedConversation confirms that the conversation is open again.
type ReopenedConversation struct {
	Reopened bool `json:"reopened"`
}

// PausedConversation confirms that the conversation is paused.
type PausedConversation struct {
	Paused bool `json:"paused"`
}

// ResumedConversation confirms that the conversation runs again. Relaunched names the
// fresh runs that the pause stopped and the resume started again.
type ResumedConversation struct {
	Resumed    bool     `json:"resumed"`
	Relaunched []string `json:"relaunched,omitempty"`
}

// ArchivedConversation reports whether the conversation is now in the archive.
type ArchivedConversation struct {
	Archived bool `json:"archived"`
}

// RenamedConversation holds the title that list views now show.
type RenamedConversation struct {
	Title string `json:"title"`
}

// Goal states are the three values of a goal's state.
const (
	goalActive  = "active"
	goalMet     = "met"
	goalDropped = "dropped"
)

// GoalView is the current goal of the team or of one member. Member is empty for the team
// goal. Updated is in Unix seconds and Message is the ID of the latest goal message.
type GoalView struct {
	Member  string `json:"member,omitempty"`
	Text    string `json:"text"`
	State   string `json:"state"`
	Author  string `json:"author"`
	Updated int64  `json:"updated"`
	Message int64  `json:"message"`
}

// GoalSet is the result of a goal change: the new goal after a set, or Cleared after a
// clear. MessageID is left out when clearing a goal that was not set.
type GoalSet struct {
	MessageID int64     `json:"message_id,omitempty"`
	Goal      *GoalView `json:"goal,omitempty"`
	Cleared   bool      `json:"cleared,omitempty"`
}

// SearchHit locates one match. A match in the brief has no message ID or author. Directory
// is the conversation's project folder, or "" when it has none or the core is older.
type SearchHit struct {
	Conversation string  `json:"conversation"`
	Title        string  `json:"title"`
	Directory    string  `json:"directory,omitempty"`
	Archived     bool    `json:"archived"`
	MessageID    *int64  `json:"message_id"`
	Author       *string `json:"author"`
	Created      *int64  `json:"created"`
	Snippet      string  `json:"snippet"`
}

// SearchResults holds up to 50 matches, best first.
type SearchResults struct {
	Hits []SearchHit `json:"hits"`
}

// Client talks to the core over its Unix socket with one request per connection.
type Client struct {
	operator *wire.OperatorClient
	timeout  time.Duration
}

// NewClient returns a client for the bridge data directory home.
func NewClient(home string) *Client {
	return &Client{operator: wire.NewOperatorClient(home), timeout: callTimeout}
}

// bridgeHome returns the validated bridge data directory from AGENTCY_HOME or ~/.agentcy.
func bridgeHome() (string, error) {
	home, set := os.LookupEnv(paths.HomeVariable)
	return paths.DataDir(home, set)
}

// Stores lists the core's stores, one workplace per project folder.
func (c *Client) Stores() (WorkplaceList, error) {
	var result WorkplaceList
	err := c.call("operator_stores", StoresRequest{}, &result)
	return result, err
}

// Info returns the running core daemon's version.
func (c *Client) Info() (CoreInfo, error) {
	var result CoreInfo
	err := c.call("operator_info", InfoRequest{}, &result)
	return result, err
}

// Station returns the station snapshot and the busiest processes.
func (c *Client) Station() (StationView, error) {
	var result StationView
	err := c.call("operator_station", StationRequest{}, &result)
	return result, err
}

// Plugins lists the configured plugin names and models.
func (c *Client) Plugins() (PluginList, error) {
	var result PluginList
	err := c.call("operator_plugins", PluginsRequest{}, &result)
	return result, err
}

// List lists the conversations of the request's checkout.
func (c *Client) List(request ListRequest) (ConversationList, error) {
	var result ConversationList
	err := c.call("operator_list", request, &result)
	return result, err
}

// Show returns the brief, status and one transcript page.
func (c *Client) Show(request ShowRequest) (ConversationView, error) {
	var result ConversationView
	err := c.call("operator_show", request, &result)
	return result, err
}

// Tasks returns all tasks in one conversation with their state and timeline.
func (c *Client) Tasks(request TasksRequest) (TaskList, error) {
	var result TaskList
	err := c.call("operator_tasks", request, &result)
	return result, err
}

// Concepts returns the curated concepts of one conversation.
func (c *Client) Concepts(request ConceptsRequest) (ConceptList, error) {
	var result ConceptList
	err := c.call("operator_concepts", request, &result)
	return result, err
}

// ConceptDetail reads the selected document by path.
func (c *Client) ConceptDetail(request ConceptsRequest) (Concept, error) {
	var result struct {
		Concepts []Concept `json:"concepts"`
	}
	if err := c.call("operator_concepts", request, &result); err != nil {
		return Concept{}, err
	}
	if len(result.Concepts) != 1 || result.Concepts[0].Path != request.Path {
		return Concept{}, errors.New("Unknown concept")
	}
	return result.Concepts[0], nil
}

// VerifyConcept records the human review of one concept and returns the updated concept.
func (c *Client) VerifyConcept(request VerifyConceptRequest) (Concept, error) {
	var result Concept
	err := c.call("operator_verify_concept", request, &result)
	return result, err
}

// Create creates a conversation and returns an invitation per slot.
func (c *Client) Create(request CreateRequest) (CreatedConversation, error) {
	var result CreatedConversation
	err := c.call("operator_create", request, &result)
	return result, err
}

// Invite adds or reissues a slot and returns its ready join prompt.
func (c *Client) Invite(request InviteRequest) (JoinInvitation, error) {
	var result JoinInvitation
	err := c.call("operator_invite", request, &result)
	return result, err
}

// OpenInvite enables, rotates, or disables a reusable room-level join code.
func (c *Client) OpenInvite(request OpenInviteRequest) (OpenInviteStatus, error) {
	var result OpenInviteStatus
	err := c.call("operator_open_invite", request, &result)
	return result, err
}

// Launch queues a fresh run for a slot.
func (c *Client) Launch(request LaunchRequest) (LaunchQueued, error) {
	var result LaunchQueued
	err := c.call("operator_launch", request, &result)
	return result, err
}

// Ping checks a participant's live connection and wakes an active waiting read.
func (c *Client) Ping(request PingRequest) (PingResult, error) {
	var result PingResult
	err := c.call("operator_ping", request, &result)
	return result, err
}

// Retire retires a participant from an open conversation.
func (c *Client) Retire(request RetireRequest) (RetiredParticipant, error) {
	var result RetiredParticipant
	err := c.call("operator_retire", request, &result)
	return result, err
}

// SetRole changes an active participant's role in an open conversation.
func (c *Client) SetRole(request SetRoleRequest) (ParticipantRoleChanged, error) {
	var result ParticipantRoleChanged
	err := c.call("operator_set_role", request, &result)
	return result, err
}

// RenameParticipant gives an active participant a new name.
func (c *Client) RenameParticipant(request RenameParticipantRequest) (RenamedParticipant, error) {
	var result RenamedParticipant
	err := c.call("operator_rename_participant", request, &result)
	return result, err
}

// SetMemberBudget updates a participant's model and/or starting token budget.
func (c *Client) SetMemberBudget(request SetMemberBudgetRequest) (MemberBudgetUpdated, error) {
	var result MemberBudgetUpdated
	err := c.call("operator_set_member_budget", request, &result)
	return result, err
}

// Post posts a message as the human.
func (c *Client) Post(request PostRequest) (PostedMessage, error) {
	var result PostedMessage
	err := c.call("operator_post", request, &result)
	return result, err
}

// Close closes a conversation.
func (c *Client) Close(request CloseRequest) (ClosedConversation, error) {
	var result ClosedConversation
	err := c.call("operator_close", request, &result)
	return result, err
}

// Reopen reopens a closed conversation.
func (c *Client) Reopen(request ReopenRequest) (ReopenedConversation, error) {
	var result ReopenedConversation
	err := c.call("operator_reopen", request, &result)
	return result, err
}

// Pause pauses an open conversation.
func (c *Client) Pause(request PauseRequest) (PausedConversation, error) {
	var result PausedConversation
	err := c.call("operator_pause", request, &result)
	return result, err
}

// Resume resumes a paused conversation.
func (c *Client) Resume(request PauseRequest) (ResumedConversation, error) {
	var result ResumedConversation
	err := c.call("operator_resume", request, &result)
	return result, err
}

// Archive archives or unarchives a closed conversation.
func (c *Client) Archive(request ArchiveRequest) (ArchivedConversation, error) {
	var result ArchivedConversation
	err := c.call("operator_archive", request, &result)
	return result, err
}

// Rename sets or clears a conversation's custom title.
func (c *Client) Rename(request RenameRequest) (RenamedConversation, error) {
	var result RenamedConversation
	err := c.call("operator_rename", request, &result)
	return result, err
}

// SetGoal sets, changes, or clears the team goal or one member's goal.
func (c *Client) SetGoal(request SetGoalRequest) (GoalSet, error) {
	var result GoalSet
	err := c.call("operator_set_goal", request, &result)
	return result, err
}

// Search finds words in the briefs and messages of one folder or of every folder.
func (c *Client) Search(request SearchRequest) (SearchResults, error) {
	var result SearchResults
	err := c.call("operator_search", request, &result)
	return result, err
}

// File returns the location of one live shared file of a conversation.
func (c *Client) File(request FileRequest) (SharedFileLocation, error) {
	var result SharedFileLocation
	err := c.call("operator_file", request, &result)
	return result, err
}

// call sends one request through wire.OperatorClient and wraps wire.CoreError into the
// TUI's CoreError (which adds the stale-core restart hint for Invalid bridge arguments).
func (c *Client) call(action string, request any, result any) error {
	c.operator.Timeout = c.timeout
	err := c.operator.Call(context.Background(), action, request, result)
	var wireErr *wire.CoreError
	if errors.As(err, &wireErr) {
		return &CoreError{Message: wireErr.Message}
	}
	return err
}

// encodeRequest merges the envelope into the request object as one JSON line.
func encodeRequest(action string, key string, request any) ([]byte, error) {
	return wire.EncodeOperatorRequest(action, key, request)
}

// decodeResponse maps an error line to CoreError and decodes a result line into result.
func decodeResponse(reply []byte, result any) error {
	err := wire.DecodeOperatorResponse(reply, result)
	var wireErr *wire.CoreError
	if errors.As(err, &wireErr) {
		return &CoreError{Message: wireErr.Message}
	}
	return err
}
