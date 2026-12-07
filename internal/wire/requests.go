package wire

// Request is one member request to the core. Each action has its own struct; the fields
// mirror the pydantic models in the former Python core's conversations/models.py. Validate, Encode
// and ReadArguments work on any request.
type Request interface {
	// Action returns the request's "action" value.
	Action() string
	// schema describes the request's fields, bound to this struct.
	schema() requestSchema
}

// The post kinds and roles that the models accept.
var (
	PostKinds       = []string{"note", "question", "finding", "blocker", "resume", "done", "task", "handoff", "accept", "decline", "proposal"}
	InviteRoles     = []string{"worker", "co-lead"}
	AssignableRoles = []string{"worker", "lead", "co-lead"}
	// GoalStates are the states of a goal, the only progress the core tracks.
	GoalStates = []string{"active", "met", "dropped"}
)

// Ping status values returned by ping and operator_ping.
const (
	PingStatusWoken        = "woken"
	PingStatusConnected    = "connected"
	PingStatusUnresponsive = "unresponsive"
	PingStatusNotJoined    = "not_joined"
	PingStatusDisconnected = "disconnected"
)

// Invitation reserves a worker or co-lead slot when creating a conversation.
type Invitation struct {
	Name        string
	Role        string
	Model       *string
	TokenBudget *int64
}

// Slot is one invitee of a create request: a plain name, or an Invitation when set.
type Slot struct {
	Name       string
	Invitation *Invitation
}

// Create creates an open conversation and its invitation slots.
type Create struct {
	Workspace            string
	Brief                string
	Initiator            string
	InitiatorModel       *string
	InitiatorTokenBudget *int64
	Invitees             []Slot
	OpenInvite           bool
	Sealed               bool
	DeadlineMinutes      *int64
	Isolated             bool
	// Directory is the absolute path of the project folder, stored on the conversation.
	Directory *string
}

// Join redeems a single-use or shared open invitation.
type Join struct {
	Workspace   string
	Code        string
	Name        *string
	Model       *string
	TokenBudget *int64
}

// Post appends a participant message with retry protection.
type Post struct {
	SubmissionID string
	Body         string
	Kind         string
	To           *string
	ReplyTo      *int64
	DueMinutes   *int64
	Supersedes   *int64
	// Checkpoint marks a note without 'to' as the author's slot checkpoint.
	Checkpoint bool
	// Files lists the IDs of shared files that the message carries, at most
	// MaxFilesPerMessage and each once.
	Files     []int64
	Workspace string
	Token     string
}

// Read reads a bounded page after a sequence number.
type Read struct {
	Workspace   string
	Token       string
	After       int64
	WaitSeconds int64
	TaskID      *int64
}

// Listen is a waiting read that also returns the caller's status (port plan fix L2).
// Only the Go core knows it: a shim falls back to read and status when the core rejects
// it as Invalid bridge arguments.
type Listen struct {
	Workspace   string
	Token       string
	After       int64
	WaitSeconds int64
}

// Read returns the waiting read that the listen performs.
func (request *Listen) Read() *Read {
	return &Read{Workspace: request.Workspace, Token: request.Token, After: request.After, WaitSeconds: request.WaitSeconds}
}

// Close closes a conversation and optionally records its outcome.
type Close struct {
	Workspace string
	Token     string
	Summary   *string
}

// Reopen reopens a closed conversation and optionally records a note.
type Reopen struct {
	Workspace string
	Token     string
	Note      *string
}

// Pause pauses an open conversation and optionally records a note.
type Pause struct {
	Workspace string
	Token     string
	Note      *string
}

// Resume resumes a paused conversation and optionally records a note.
type Resume struct {
	Workspace string
	Token     string
	Note      *string
}

// Status reads the current activity of conversation members.
type Status struct {
	Workspace string
	Token     string
}

// Invite creates an invitation slot, reissues an unused join code, or reinvites a member.
type Invite struct {
	Workspace   string
	Token       string
	Name        string
	Role        *string
	Model       *string
	TokenBudget *int64
	Reinvite    bool
}

// Release releases a sealed proposal round.
type Release struct {
	Workspace string
	Token     string
}

// Launch reserves a worker slot and dispatches a configured local plugin.
type Launch struct {
	Workspace string
	Token     string
	Name      string
	Plugin    string
	// Directory is accepted for older shims and ignored: a fresh run starts in the
	// conversation's stored project folder.
	Directory *string
	McpTask   bool
	Relaunch  bool
}

// Ping checks a participant's live connection and wakes a waiting read without posting.
type Ping struct {
	Workspace string
	Token     string
	Name      string
}

// Session registers an active shim's MCP session so the core can track live presence and
// run on-demand liveness probes.
type Session struct {
	Workspace string
	Token     string
}

// Retire retires a participant from an open conversation.
type Retire struct {
	Workspace string
	Token     string
	Name      string
}

// SetRole changes a participant's role in an open conversation.
type SetRole struct {
	Workspace string
	Token     string
	Name      string
	Role      string
}

// SetGoal sets, changes, or clears the team goal (Member nil) or the goal of one member.
// An empty Text clears the goal. A nil State means active.
type SetGoal struct {
	Workspace string
	Token     string
	Member    *string
	Text      string
	State     *string
}

// RenameParticipant gives an active participant a new name in an open conversation.
type RenameParticipant struct {
	Workspace string
	Token     string
	Name      string
	NewName   string
}

// Plugins lists the locally configured fresh-run plugins.
type Plugins struct {
	Workspace string
	Token     string
}

// OpenInvite enables, rotates, or disables a conversation's shared open invite code.
type OpenInvite struct {
	Workspace string
	Token     string
	Enabled   bool
}

// ReportUsage reports exact cumulative token usage for the authenticated participant.
// InputTokens is uncached input. Session is an opaque name for the agent's current
// session, nil when the agent sends none. The limit fields describe the host account's
// 5-hour and weekly rate-limit windows: the percent used and the reset time in Unix
// seconds, each nil when the host did not record it. ContextTokens is the context window
// fill at the latest response and ContextWindow the window size, each 0 when not reported.
type ReportUsage struct {
	Workspace           string
	Token               string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	Model               *string
	Session             *string
	FiveHourUsedPercent *int64
	FiveHourResetsAt    *int64
	WeeklyUsedPercent   *int64
	WeeklyResetsAt      *int64
	ContextTokens       int64
	ContextWindow       int64
}

// ListClosed lists the closed conversations of the caller's store, or of every store when
// All is set, without a participant token.
type ListClosed struct {
	Workspace string
	Archived  *bool
	All       bool
}

// ReadClosed reads one page of a closed conversation without a participant token. With
// All set, the core finds the conversation in any store, not only the caller's.
type ReadClosed struct {
	Workspace    string
	Conversation string
	After        int64
	All          bool
}

// ExportConversation renders a conversation as an Open Knowledge Format bundle. With a
// Token, the caller is a member of the conversation and sees what its own reads show, in
// any state of the conversation. Without a Token, the conversation must be closed, as for
// ReadClosed, and All lets the core find it in any store. IncludeTranscript adds
// references/transcript.md to the files.
type ExportConversation struct {
	Workspace         string
	Token             *string
	Conversation      string
	IncludeTranscript bool
	All               bool
}

// McpTaskStatus reads the fresh-run state behind an MCP task.
type McpTaskStatus struct {
	Workspace string
	TaskID    string
}

// McpTaskCancel asks the fresh-run worker to cancel the run behind an MCP task.
type McpTaskCancel struct {
	Workspace string
	TaskID    string
}

// ClaimTask atomically claims an unassigned pool task in an isolated conversation.
type ClaimTask struct {
	Workspace    string
	Token        string
	SubmissionID string
	TaskID       *int64
}

// StationRun asks the core for a share of the station's cores for one heavy command. It
// carries no token: the owner-only socket is the admission rule. The connection stays
// open for the whole run, and the core frees the grant when it closes.
type StationRun struct {
	// Cores is the requested core count, or nil for the default request.
	Cores *int64
	// Label names the run in station snapshots.
	Label string
	// Directory is the absolute folder of the run, shown in snapshots and never opened.
	Directory string
	// Reattach marks a run that kept running while the core restarted.
	Reattach bool
}

// Action returns "create".
func (*Create) Action() string { return "create" }

// Action returns "join".
func (*Join) Action() string { return "join" }

// Action returns "post".
func (*Post) Action() string { return "post" }

// Action returns "read".
func (*Read) Action() string { return "read" }

// Action returns "listen".
func (*Listen) Action() string { return "listen" }

// Action returns "close".
func (*Close) Action() string { return "close" }

// Action returns "reopen".
func (*Reopen) Action() string { return "reopen" }

// Action returns "pause".
func (*Pause) Action() string { return "pause" }

// Action returns "resume".
func (*Resume) Action() string { return "resume" }

// Action returns "status".
func (*Status) Action() string { return "status" }

// Action returns "invite".
func (*Invite) Action() string { return "invite" }

// Action returns "release".
func (*Release) Action() string { return "release" }

// Action returns "launch".
func (*Launch) Action() string { return "launch" }

// Action returns "ping".
func (*Ping) Action() string { return "ping" }

// Action returns "session".
func (*Session) Action() string { return "session" }

// Action returns "retire".
func (*Retire) Action() string { return "retire" }

// Action returns "set_role".
func (*SetRole) Action() string { return "set_role" }

// Action returns "set_goal".
func (*SetGoal) Action() string { return "set_goal" }

// Action returns "rename_participant".
func (*RenameParticipant) Action() string { return "rename_participant" }

// Action returns "plugins".
func (*Plugins) Action() string { return "plugins" }

// Action returns "open_invite".
func (*OpenInvite) Action() string { return "open_invite" }

// Action returns "report_usage".
func (*ReportUsage) Action() string { return "report_usage" }

// Action returns "list_closed".
func (*ListClosed) Action() string { return "list_closed" }

// Action returns "read_closed".
func (*ReadClosed) Action() string { return "read_closed" }

// Action returns "export_conversation".
func (*ExportConversation) Action() string { return "export_conversation" }

// Action returns "mcp_task_status".
func (*McpTaskStatus) Action() string { return "mcp_task_status" }

// Action returns "mcp_task_cancel".
func (*McpTaskCancel) Action() string { return "mcp_task_cancel" }

// Action returns "claim_task".
func (*ClaimTask) Action() string { return "claim_task" }

// Action returns "station_run".
func (*StationRun) Action() string { return "station_run" }
