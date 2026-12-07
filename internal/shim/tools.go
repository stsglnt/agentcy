package shim

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witseko/agentcy/internal/sessiontitle"
	"github.com/witseko/agentcy/internal/wire"
)

// toolFunction runs one tool: it validates the arguments, calls the core, and returns
// the result object that becomes the tool's JSON text.
type toolFunction func(call toolCall) (wire.Value, error)

// toolCall is one tools/call request as a tool function sees it.
type toolCall struct {
	ctx     context.Context
	request *mcp.CallToolRequest
	// tool is the called tool's name, which titles argument errors.
	tool string
	// arguments is the arguments object as sent, parsed once per call. It also binds a
	// requestState to the call.
	arguments wire.Value
	// requestState is the state sealed in the call's verified requestState, or "" when the
	// call carries none.
	requestState string
	// images collects the images that the result carries after its JSON text.
	images *[]imageBlock
}

// sameNames binds each argument to the request field of the same name.
func sameNames(names ...string) []wire.Argument {
	bindings := make([]wire.Argument, len(names))
	for index, name := range names {
		bindings[index] = wire.Argument{Name: name, Field: name}
	}
	return bindings
}

// The arguments of each tool, in the order of the tool function's signature in
// the former Python core's mcp/server.py and fresh_server.py, bound to the request fields they fill.
// A tool without arguments of its own, such as the fresh worker's status, binds none.
var (
	createArguments = []wire.Argument{
		{Name: "brief", Field: "brief"},
		{Name: "your_name", Field: "initiator"},
		{Name: "invitees", Field: "invitees", NullIsAbsent: true},
		{Name: "open_invite", Field: "open_invite"},
		{Name: "sealed", Field: "sealed"},
		{Name: "deadline_minutes", Field: "deadline_minutes"},
		{Name: "your_model", Field: "initiator_model"},
		{Name: "your_token_budget", Field: "initiator_token_budget"},
		{Name: "isolated", Field: "isolated"},
	}
	inviteArguments     = sameNames("token", "name", "role", "model", "token_budget", "reinvite")
	openInviteArguments = sameNames("token", "enabled")
	nameArguments       = sameNames("token", "name")
	setRoleArguments    = sameNames("token", "name", "role")
	setGoalArguments    = sameNames("token", "member", "text", "state")
	renameArguments     = sameNames("token", "name", "new_name")
	tokenArguments      = sameNames("token")
	joinArguments       = sameNames("code", "name", "model", "token_budget")
	usageArguments      = sameNames("token", "input_tokens", "output_tokens", "model", "cache_read_tokens", "cache_creation_tokens", "session", "context_tokens", "context_window")
	postArguments       = sameNames("token", "submission_id", "body", "kind", "to", "reply_to", "due_minutes", "supersedes", "checkpoint", "files")
	freshPostArguments  = sameNames("submission_id", "body", "kind", "to", "reply_to", "supersedes", "files")
	readArguments       = sameNames("token", "after", "wait_seconds", "task_id")
	freshReadArguments  = sameNames("after", "wait_seconds")
	launchArguments     = []wire.Argument{
		{Name: "token", Field: "token"},
		{Name: "name", Field: "name"},
		{Name: "plugin", Field: "plugin", TypeOnly: true},
		{Name: "relaunch", Field: "relaunch"},
	}
	closeArguments          = sameNames("token", "summary")
	reopenArguments         = sameNames("token", "note")
	pauseArguments          = sameNames("token", "note")
	listClosedArguments     = sameNames("archived")
	searchConceptsArguments = sameNames("query")
	readClosedArguments     = sameNames("conversation", "after")
	exportArguments         = []wire.Argument{
		{Name: "conversation", Field: "conversation"},
		{Name: "token", Field: "token", NullIsAbsent: true},
		{Name: "include_transcript", Field: "include_transcript"},
	}
	writeConceptArguments = []wire.Argument{
		{Name: "token", Field: "token"},
		{Name: "path", Field: "path"},
		{Name: "type", Field: "type"},
		{Name: "title", Field: "title"},
		{Name: "description", Field: "description"},
		{Name: "body", Field: "body"},
		{Name: "tags", Field: "tags"},
		{Name: "status", Field: "status", NullIsAbsent: true},
		{Name: "superseded_by", Field: "superseded_by"},
		{Name: "sources", Field: "sources"},
	}
)

// memberTools returns the tool functions of the main shim by tool name. Each is a port
// of the tool of the same name in the former Python core's mcp/server.py.
func (shim *shimServer) memberTools() map[string]toolFunction {
	return map[string]toolFunction{
		"create_conversation":  shim.createConversation,
		"invite_participant":   shim.sender(func() wire.Request { return &wire.Invite{Workspace: shim.workspace} }, inviteArguments),
		"open_invite":          shim.sender(func() wire.Request { return &wire.OpenInvite{Workspace: shim.workspace} }, openInviteArguments),
		"retire_participant":   shim.sender(func() wire.Request { return &wire.Retire{Workspace: shim.workspace} }, nameArguments),
		"ping_participant":     shim.sender(func() wire.Request { return &wire.Ping{Workspace: shim.workspace} }, nameArguments),
		"set_participant_role": shim.sender(func() wire.Request { return &wire.SetRole{Workspace: shim.workspace} }, setRoleArguments),
		"set_goal":             shim.sender(func() wire.Request { return &wire.SetGoal{Workspace: shim.workspace} }, setGoalArguments),
		"rename_participant":   shim.sender(func() wire.Request { return &wire.RenameParticipant{Workspace: shim.workspace} }, renameArguments),
		"list_plugins":         shim.sender(func() wire.Request { return &wire.Plugins{Workspace: shim.workspace} }, tokenArguments),
		"join_conversation":    shim.joinConversation,
		"report_usage":         shim.reportUsage,
		"post_message":         shim.postMessage,
		"read_messages":        shim.readMessages,
		"share_file":           shim.shareFile,
		"read_file":            shim.readFile,
		"launch_participant":   shim.launchParticipant,
		"conversation_status":  shim.conversationStatus,
		"release_proposals":    shim.sender(func() wire.Request { return &wire.Release{Workspace: shim.workspace} }, tokenArguments),
		"close_conversation":   shim.closeConversation,
		"reopen_conversation":  shim.sender(func() wire.Request { return &wire.Reopen{Workspace: shim.workspace} }, reopenArguments),
		"pause_conversation":   shim.sender(func() wire.Request { return &wire.Pause{Workspace: shim.workspace} }, pauseArguments),
		"resume_conversation":  shim.sender(func() wire.Request { return &wire.Resume{Workspace: shim.workspace} }, pauseArguments),
		"list_closed_conversations": shim.sender(func() wire.Request {
			return &wire.ListClosed{Workspace: shim.workspace, All: shim.closedFromAllStores}
		}, listClosedArguments),
		"read_closed_conversation": shim.sender(func() wire.Request {
			return &wire.ReadClosed{Workspace: shim.workspace, All: shim.closedFromAllStores}
		}, readClosedArguments),
		"export_conversation": shim.sender(func() wire.Request {
			return &wire.ExportConversation{Workspace: shim.workspace, All: shim.closedFromAllStores}
		}, exportArguments),
		"claim_task":    shim.claimTask,
		"write_concept": shim.sender(func() wire.Request { return &wire.WriteConcept{Workspace: shim.workspace} }, writeConceptArguments),
		"list_concepts": shim.sender(func() wire.Request { return &wire.ListConcepts{Workspace: shim.workspace} }, tokenArguments),
		"search_concepts": shim.sender(func() wire.Request {
			return &wire.SearchConcepts{Workspace: shim.workspace, All: shim.closedFromAllStores}
		}, searchConceptsArguments),
	}
}

// newCreate returns a create request that records the shim's project folder, when the
// shim has one. The folder is not a tool argument.
func (shim *shimServer) newCreate() wire.Request {
	request := &wire.Create{Workspace: shim.workspace}
	if shim.directory != "" {
		directory := shim.directory
		request.Directory = &directory
	}
	return request
}

// createConversation creates a conversation and adds run_command after the core's fields
// when the shim has one, as joinConversation does: the creating lead has no join result.
func (shim *shimServer) createConversation(call toolCall) (wire.Value, error) {
	result, err := shim.send(call, shim.newCreate(), createArguments)
	if err != nil {
		return wire.Value{}, err
	}
	if shim.runCommand != "" {
		result.Set("run_command", wire.TextValue(shim.runCommand))
	}
	return result, nil
}

// sender returns a tool that fills a new request from the tool arguments and sends it.
func (shim *shimServer) sender(newRequest func() wire.Request, bindings []wire.Argument) toolFunction {
	return func(call toolCall) (wire.Value, error) {
		return shim.send(call, newRequest(), bindings)
	}
}

// send fills request from the tool arguments, validates the fields that the arguments
// did not fill, and sends the request.
func (shim *shimServer) send(call toolCall, request wire.Request, bindings []wire.Argument) (wire.Value, error) {
	if err := wire.ReadArguments(request, call.tool, call.arguments, bindings); err != nil {
		return wire.Value{}, err
	}
	return exchangeRest(call.ctx, shim.core, request, bindings)
}

// exchangeRest validates the fields of request that bindings did not check, then sends
// it. A validation failure has the text pydantic gives when the Python shim builds the
// model.
func exchangeRest(ctx context.Context, core Exchanger, request wire.Request, bindings []wire.Argument) (wire.Value, error) {
	if err := wire.ValidateRest(request, bindings); err != nil {
		return wire.Value{}, err
	}
	return core.Exchange(ctx, request)
}

// touchPresence ensures a session stream is active for any member token returned by or
// passed to a successful tool call.
func (shim *shimServer) touchPresence(call toolCall, result wire.Value) {
	if shim.presence == nil {
		return
	}
	if token := memberToken(call, result); token != "" {
		shim.presence.touch(call.request, token)
	}
}

// joinConversation joins, adds run_command after the core's fields when the shim has
// one, and sets 'next': the request to title the session by the naming rule and, when the
// slot joins from its checkpoint, how the new chat continues.
func (shim *shimServer) joinConversation(call toolCall) (wire.Value, error) {
	result, err := shim.send(call, &wire.Join{Workspace: shim.workspace}, joinArguments)
	if err != nil {
		return wire.Value{}, err
	}
	if shim.runCommand != "" {
		result.Set("run_command", wire.TextValue(shim.runCommand))
	}
	var notes []string
	if rename := joinRenameRequest(result); rename != "" {
		notes = append(notes, rename)
	}
	if result.Has("checkpoint") {
		next := checkpointJoinNote
		if more, _ := result.Get("more"); more.Truthy() {
			next += checkpointMoreNote
		}
		if moreTasks, found := result.Get("more_open_tasks"); found && moreTasks.Boolean {
			next += " The open task preview is incomplete. Get your open task IDs with conversation_status and read each missing task with read_messages(task_id=ID) before you act."
		}
		notes = append(notes, next)
	}
	if len(notes) > 0 {
		result.Set("next", wire.TextValue(strings.Join(notes, " ")))
	}
	return result, nil
}

// joinRenameRequest asks the joined member to title its session by the naming rule. A
// chat that takes a seat often already has a title from earlier work, and the request in
// the join prompt is easy to miss, so the join result repeats it. It returns "" when the
// result names no member.
func joinRenameRequest(result wire.Value) string {
	conversation, _ := result.Get("conversation")
	participant, _ := result.Get("participant")
	role, _ := result.Get("role")
	brief, _ := result.Get("brief")
	if participant.StringOf() == "" {
		return ""
	}
	title := sessiontitle.Format(conversation.StringOf(), participant.StringOf(), role.StringOf(), brief.StringOf())
	return "Check your session title now. " + sessiontitle.RenameRequest(title)
}

// postMessage posts and then forgets the poster's quiet waits.
func (shim *shimServer) postMessage(call toolCall) (wire.Value, error) {
	request := &wire.Post{Workspace: shim.workspace}
	result, err := shim.send(call, request, postArguments)
	if err != nil {
		return wire.Value{}, err
	}
	shim.state.resetWaits(tokenDigest(request.Token))
	return result, nil
}

// readMessages reads after the cursor and optionally waits for activity.
func (shim *shimServer) readMessages(call toolCall) (wire.Value, error) {
	return shim.readFor(call, &wire.Read{Workspace: shim.workspace}, readArguments)
}

// readFor fills a read from the tool arguments, validates it, and reads for its token.
func (shim *shimServer) readFor(call toolCall, request *wire.Read, bindings []wire.Argument) (wire.Value, error) {
	if err := wire.ReadArguments(request, call.tool, call.arguments, bindings); err != nil {
		return wire.Value{}, err
	}
	if err := wire.ValidateRest(request, bindings); err != nil {
		return wire.Value{}, err
	}
	shim.presence.touch(call.request, request.Token)
	if request.TaskID != nil {
		return shim.core.Exchange(call.ctx, request)
	}
	return readMember(call.ctx, shim.core, shim.state, request.Workspace, request.Token, request.After, request.WaitSeconds)
}

// conversationStatus returns the status without the caller's own name.
func (shim *shimServer) conversationStatus(call toolCall) (wire.Value, error) {
	return shim.statusFor(call, &wire.Status{Workspace: shim.workspace}, tokenArguments)
}

// statusFor fetches conversation status and removes the caller's own name.
func (shim *shimServer) statusFor(call toolCall, request *wire.Status, bindings []wire.Argument) (wire.Value, error) {
	status, err := shim.send(call, request, bindings)
	if err != nil {
		return wire.Value{}, err
	}
	status.Delete("participant")
	return status, nil
}

func (shim *shimServer) launchParticipant(call toolCall) (wire.Value, error) {
	request := &wire.Launch{Workspace: shim.workspace}
	if err := wire.ReadArguments(request, call.tool, call.arguments, launchArguments); err != nil {
		return wire.Value{}, err
	}
	request.McpTask = wantsMcpTask(call.request)
	return exchangeRest(call.ctx, shim.core, request, launchArguments)
}

// closeConversation asks the user to confirm when the client can ask, then closes.
func (shim *shimServer) closeConversation(call toolCall) (wire.Value, error) {
	request := &wire.Close{Workspace: shim.workspace}
	if err := wire.ReadArguments(request, call.tool, call.arguments, closeArguments); err != nil {
		return wire.Value{}, err
	}
	if err := shim.confirmClose(call); err != nil {
		return wire.Value{}, err
	}
	return exchangeRest(call.ctx, shim.core, request, closeArguments)
}
