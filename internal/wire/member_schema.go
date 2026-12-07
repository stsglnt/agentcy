package wire

import (
	"fmt"
	"regexp"
)

// The schemas of the member requests, from the former Python core's conversations/models.py. Each lists
// its fields in the order of the Python model's dump.

// stationDirectoryPattern is an absolute path without control characters.
var stationDirectoryPattern = regexp.MustCompile(`^/[^\x00-\x1f\x7f]*$`)

// stationDirectoryPatternText is stationDirectoryPattern as errors print it.
const stationDirectoryPatternText = `^/[^\x00-\x1f\x7f]*$`

// memberFields returns the leading fields of every request that carries a token.
func memberFields(workspace, token *string, action string) []fieldSpec {
	return []fieldSpec{
		&textField{"workspace", workspace, checkWorkspace},
		&textField{"token", token, checkKey},
		actionField{action},
	}
}

// workspaceFields returns the leading fields of a request without a token.
func workspaceFields(workspace *string, action string) []fieldSpec {
	return []fieldSpec{&textField{"workspace", workspace, checkWorkspace}, actionField{action}}
}

// createRule checks the rules of a create request that span several fields.
func createRule(invitees []Slot, openInvite, sealed bool, deadlineMinutes *int64) string {
	if !openInvite && len(invitees) == 0 {
		return "Invite at least one participant or enable open_invite"
	}
	if deadlineMinutes != nil && !sealed {
		return "A proposal deadline requires a sealed round"
	}
	return ""
}

func (request *Create) schema() requestSchema {
	fields := append(workspaceFields(&request.Workspace, request.Action()),
		&textField{"brief", &request.Brief, checkBody},
		&textField{"initiator", &request.Initiator, checkLabel},
		&optionalTextField{key: "initiator_model", target: &request.InitiatorModel, rule: checkModel},
		&optionalIntField{"initiator_token_budget", &request.InitiatorTokenBudget, BudgetRange},
		&slotsField{"invitees", &request.Invitees},
		&boolField{key: "open_invite", target: &request.OpenInvite},
		&boolField{key: "sealed", target: &request.Sealed},
		&optionalIntField{"deadline_minutes", &request.DeadlineMinutes, DeadlineRange},
		&boolField{key: "isolated", target: &request.Isolated, omitFalse: true},
		&omittedNullTextField{optionalTextField{key: "directory", target: &request.Directory, rule: checkCheckout}},
	)
	rule := func() string {
		return createRule(request.Invitees, request.OpenInvite, request.Sealed, request.DeadlineMinutes)
	}
	return requestSchema{title: "Create", fields: fields, rule: rule}
}

func (request *Join) schema() requestSchema {
	return requestSchema{title: "Join", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&textField{"code", &request.Code, checkKey},
		&optionalTextField{key: "name", target: &request.Name, rule: checkLabel},
		&optionalTextField{key: "model", target: &request.Model, rule: checkModel},
		&optionalIntField{"token_budget", &request.TokenBudget, BudgetRange},
	)}
}

// schema puts the submission fields first because Post inherits them from a second base
// class in Python.
func (request *Post) schema() requestSchema {
	fields := append([]fieldSpec{
		&textField{"submission_id", &request.SubmissionID, checkKey},
		&textField{"body", &request.Body, checkBody},
		&literalField{key: "kind", target: &request.Kind, allowed: PostKinds, fallback: "note"},
		&optionalTextField{key: "to", target: &request.To, rule: checkLabel},
		&optionalIntField{"reply_to", &request.ReplyTo, MessageRange},
		&optionalIntField{"due_minutes", &request.DueMinutes, DueRange},
		&omittedNullIntField{optionalIntField{"supersedes", &request.Supersedes, MessageRange}},
		&boolField{key: "checkpoint", target: &request.Checkpoint, omitFalse: true},
		&intListField{key: "files", target: &request.Files, maximum: MaxFilesPerMessage, limits: MessageRange},
	}, memberFields(&request.Workspace, &request.Token, request.Action())...)
	return requestSchema{title: "Post", fields: fields, rule: func() string { return distinctFilesRule(request.Files) }}
}

func (request *Read) schema() requestSchema {
	fields := append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&intField{key: "after", target: &request.After, limits: CursorRange, lax: true},
		&intField{key: "wait_seconds", target: &request.WaitSeconds, limits: WaitRange},
		&omittedNullIntField{optionalIntField{"task_id", &request.TaskID, MessageRange}},
	)
	rule := func() string {
		if request.TaskID != nil && (request.After != 0 || request.WaitSeconds != 0) {
			return "task_id cannot be combined with a cursor or wait"
		}
		return ""
	}
	return requestSchema{title: "Read", fields: fields, rule: rule}
}

func (request *Listen) schema() requestSchema {
	return requestSchema{title: "Listen", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&intField{key: "after", target: &request.After, limits: CursorRange, lax: true},
		&intField{key: "wait_seconds", target: &request.WaitSeconds, limits: ListenWaitRange},
	)}
}

func (request *Close) schema() requestSchema {
	return requestSchema{title: "Close", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&optionalTextField{key: "summary", target: &request.Summary, rule: checkBody},
	)}
}

func (request *Reopen) schema() requestSchema {
	return requestSchema{title: "Reopen", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&optionalTextField{key: "note", target: &request.Note, rule: checkBody},
	)}
}

func (request *Pause) schema() requestSchema {
	return requestSchema{title: "Pause", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&optionalTextField{key: "note", target: &request.Note, rule: checkBody},
	)}
}

func (request *Resume) schema() requestSchema {
	return requestSchema{title: "Resume", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&optionalTextField{key: "note", target: &request.Note, rule: checkBody},
	)}
}

func (request *Status) schema() requestSchema {
	return requestSchema{title: "Status", fields: memberFields(&request.Workspace, &request.Token, request.Action())}
}

func (request *Invite) schema() requestSchema {
	return requestSchema{title: "Invite", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"name", &request.Name, checkLabel},
		&optionalLiteralField{"role", &request.Role, InviteRoles},
		&optionalTextField{key: "model", target: &request.Model, rule: checkModel},
		&optionalIntField{"token_budget", &request.TokenBudget, BudgetRange},
		&boolField{key: "reinvite", target: &request.Reinvite},
	)}
}

func (request *Release) schema() requestSchema {
	return requestSchema{title: "Release", fields: memberFields(&request.Workspace, &request.Token, request.Action())}
}

func (request *Launch) schema() requestSchema {
	return requestSchema{title: "Launch", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"name", &request.Name, checkLabel},
		&textField{"plugin", &request.Plugin, checkPlugin},
		&omittedNullTextField{optionalTextField{key: "directory", target: &request.Directory, rule: checkLaunchDirectory}},
		&boolField{key: "mcp_task", target: &request.McpTask},
		&boolField{key: "relaunch", target: &request.Relaunch, omitFalse: true},
	)}
}

func (request *Ping) schema() requestSchema {
	return requestSchema{title: "Ping", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"name", &request.Name, checkLabel},
	)}
}

func (request *Session) schema() requestSchema {
	return requestSchema{title: "Session", fields: memberFields(&request.Workspace, &request.Token, request.Action())}
}

func (request *Retire) schema() requestSchema {
	return requestSchema{title: "Retire", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"name", &request.Name, checkLabel},
	)}
}

func (request *SetRole) schema() requestSchema {
	return requestSchema{title: "SetRole", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"name", &request.Name, checkLabel},
		&literalField{key: "role", target: &request.Role, allowed: AssignableRoles, required: true},
	)}
}

// schema lists member and state after the text because both are optional.
func (request *SetGoal) schema() requestSchema {
	fields := append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&optionalTextField{key: "member", target: &request.Member, rule: checkLabel},
		&textField{"text", &request.Text, checkGoalText},
		&optionalLiteralField{"state", &request.State, GoalStates},
	)
	return requestSchema{title: "SetGoal", fields: fields, rule: func() string { return goalRule(request.Text, request.State) }}
}

func (request *RenameParticipant) schema() requestSchema {
	return requestSchema{title: "RenameParticipant", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"name", &request.Name, checkLabel},
		&textField{"new_name", &request.NewName, checkLabel},
	)}
}

func (request *Plugins) schema() requestSchema {
	return requestSchema{title: "Plugins", fields: memberFields(&request.Workspace, &request.Token, request.Action())}
}

func (request *OpenInvite) schema() requestSchema {
	return requestSchema{title: "OpenInvite", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&boolField{key: "enabled", target: &request.Enabled, fallback: true},
	)}
}

func (request *ReportUsage) schema() requestSchema {
	return requestSchema{title: "ReportUsage", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&intField{key: "input_tokens", target: &request.InputTokens, limits: CountRange, required: true},
		&intField{key: "output_tokens", target: &request.OutputTokens, limits: CountRange, required: true},
		&optionalTextField{key: "model", target: &request.Model, rule: checkModel},
		&intField{key: "cache_read_tokens", target: &request.CacheReadTokens, limits: CountRange, omitZero: true},
		&intField{key: "cache_creation_tokens", target: &request.CacheCreationTokens, limits: CountRange, omitZero: true},
		&omittedNullTextField{optionalTextField{key: "session", target: &request.Session, rule: checkSession}},
		&omittedNullIntField{optionalIntField{"five_hour_used_percent", &request.FiveHourUsedPercent, PercentRange}},
		&omittedNullIntField{optionalIntField{"five_hour_resets_at", &request.FiveHourResetsAt, UnixTimeRange}},
		&omittedNullIntField{optionalIntField{"weekly_used_percent", &request.WeeklyUsedPercent, PercentRange}},
		&omittedNullIntField{optionalIntField{"weekly_resets_at", &request.WeeklyResetsAt, UnixTimeRange}},
		&intField{key: "context_tokens", target: &request.ContextTokens, limits: CountRange, omitZero: true},
		&intField{key: "context_window", target: &request.ContextWindow, limits: CountRange, omitZero: true},
	)}
}

func (request *ListClosed) schema() requestSchema {
	return requestSchema{title: "ListClosed", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&optionalBoolField{"archived", &request.Archived},
		&boolField{key: "all", target: &request.All, omitFalse: true},
	)}
}

func (request *ReadClosed) schema() requestSchema {
	return requestSchema{title: "ReadClosed", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&textField{"conversation", &request.Conversation, checkConversation},
		&intField{key: "after", target: &request.After, limits: CursorRange, lax: true},
		&boolField{key: "all", target: &request.All, omitFalse: true},
	)}
}

func (request *ExportConversation) schema() requestSchema {
	return requestSchema{title: "ExportConversation", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&omittedNullTextField{optionalTextField{key: "token", target: &request.Token, rule: checkKey}},
		&textField{"conversation", &request.Conversation, checkConversation},
		&boolField{key: "include_transcript", target: &request.IncludeTranscript},
		&boolField{key: "all", target: &request.All, omitFalse: true},
	)}
}

func (request *McpTaskStatus) schema() requestSchema {
	return requestSchema{title: "McpTaskStatus", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&textField{"task_id", &request.TaskID, checkMcpTask},
	)}
}

func (request *McpTaskCancel) schema() requestSchema {
	return requestSchema{title: "McpTaskCancel", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&textField{"task_id", &request.TaskID, checkMcpTask},
	)}
}

func (request *ClaimTask) schema() requestSchema {
	fields := append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"submission_id", &request.SubmissionID, checkKey},
		&omittedNullIntField{optionalIntField{"task_id", &request.TaskID, MessageRange}},
	)
	return requestSchema{title: "ClaimTask", fields: fields}
}

// schema has no workspace and no token: the station is one per computer, not per store.
func (request *StationRun) schema() requestSchema {
	return requestSchema{title: "StationRun", fields: []fieldSpec{
		actionField{request.Action()},
		&optionalIntField{"cores", &request.Cores, StationCoresRange},
		&textField{"label", &request.Label, checkLabel},
		&textField{"directory", &request.Directory, checkStationDirectory},
		&boolField{key: "reattach", target: &request.Reattach},
	}}
}

// checkStationDirectory checks the folder of a station run: an absolute path of at most
// MaxDirectoryLength bytes without control characters, because snapshots show it in a
// terminal.
func checkStationDirectory(errors *fieldErrors, location string, text *string) {
	if len(*text) > MaxDirectoryLength {
		errors.add(location, problem(fmt.Sprintf("String should have at most %d bytes", MaxDirectoryLength), "string_too_long"))
	}
	errors.add(location, CheckPattern(*text, stationDirectoryPattern, stationDirectoryPatternText))
}
