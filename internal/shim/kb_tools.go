package shim

import (
	"fmt"

	"github.com/witseko/agentcy/internal/wire"
)

// Additive argument bindings for knowledge-base and isolated-task tools.
var (
	recordFindingArguments = sameNames(
		"submission_id", "scope", "claim", "evidence", "kind",
		"token", "repo", "group", "propose_markdown", "supersedes", "contradicts", "resolves_gap",
	)
	freshRecordFindingArguments = sameNames(
		"submission_id", "scope", "claim", "evidence", "kind",
		"repo", "group", "propose_markdown", "supersedes", "contradicts", "resolves_gap",
	)
	searchKBArguments       = sameNames("query", "token", "repo", "group", "scope", "kind", "after_seq")
	freshSearchKBArguments  = sameNames("query", "repo", "group", "scope", "kind", "after_seq")
	requestKBArguments      = sameNames("submission_id", "target_repo", "question", "scope", "token")
	freshRequestKBArguments = sameNames("submission_id", "target_repo", "question", "scope")
	claimTaskArguments      = sameNames("token", "task_id")
	freshClaimTaskArguments = sameNames("task_id")
)

// toolSpecOverlay extends a golden tool list with additive tool entries and optional
// property patches applied identically across protocol eras.
type toolSpecOverlay struct {
	extra   []wire.Value
	patches map[string]func(wire.Value) wire.Value
}

// applyToolOverlay returns a copy of entries with patches applied and extra entries appended.
func applyToolOverlay(entries []wire.Value, overlay toolSpecOverlay) []wire.Value {
	result := make([]wire.Value, 0, len(entries)+len(overlay.extra))
	for _, entry := range entries {
		copied := entry.Copy()
		if patch, ok := overlay.patches[textField(copied, "name")]; ok {
			copied = patch(copied)
		}
		result = append(result, copied)
	}
	for _, extra := range overlay.extra {
		result = append(result, extra.Copy())
	}
	return result
}

// mainKBToolOverlay returns the additive tool schemas and patches for the main shim.
func mainKBToolOverlay() toolSpecOverlay {
	return toolSpecOverlay{
		extra: []wire.Value{
			recordFindingToolEntry(true),
			searchKBToolEntry(true),
			requestKBToolEntry(true),
			claimTaskToolEntry(true),
		},
		patches: map[string]func(wire.Value) wire.Value{
			"create_conversation": patchCreateConversationSchema,
			"post_message":        patchPostMessageSchema,
		},
	}
}

// freshKBToolOverlay returns the additive tool schemas and patches for the fresh worker.
func freshKBToolOverlay() toolSpecOverlay {
	return toolSpecOverlay{
		extra: []wire.Value{
			recordFindingToolEntry(false),
			searchKBToolEntry(false),
			requestKBToolEntry(false),
			claimTaskToolEntry(false),
		},
		patches: map[string]func(wire.Value) wire.Value{
			"post_message": patchPostMessageSchema,
		},
	}
}

// optionalDirectory returns a copy of directory when set, or nil when empty.
func optionalDirectory(directory string) *string {
	if directory == "" {
		return nil
	}
	copyDir := directory
	return &copyDir
}

// recordFinding validates arguments, attaches workspace and checkout directory, and sends
// a record_finding request to the core.
func (shim *shimServer) recordFinding(call toolCall) (wire.Value, error) {
	request := &wire.RecordFinding{Workspace: shim.workspace}
	if err := wire.ReadArguments(request, call.tool, call.arguments, recordFindingArguments); err != nil {
		return wire.Value{}, err
	}
	if shim.directory == "" {
		return wire.Value{}, errNoCheckout
	}
	request.Directory = shim.directory
	return exchangeRest(call.ctx, shim.core, request, recordFindingArguments)
}

// searchKB searches verified claims and enrolled Markdown notes across federated repos.
func (shim *shimServer) searchKB(call toolCall) (wire.Value, error) {
	request := &wire.SearchKB{
		Workspace: shim.workspace,
		Directory: optionalDirectory(shim.directory),
	}
	return shim.send(call, request, searchKBArguments)
}

// requestKB searches a target repo's knowledge base and opens a cross-repo knowledge gap.
func (shim *shimServer) requestKB(call toolCall) (wire.Value, error) {
	request := &wire.RequestKB{
		Workspace: shim.workspace,
		Directory: optionalDirectory(shim.directory),
	}
	return shim.send(call, request, requestKBArguments)
}

// claimTask atomically claims an unassigned pool task and resets quiet waits.
func (shim *shimServer) claimTask(call toolCall) (wire.Value, error) {
	request := &wire.ClaimTask{Workspace: shim.workspace}
	result, err := shim.send(call, request, claimTaskArguments)
	if err != nil {
		return wire.Value{}, err
	}
	shim.state.resetWaits(tokenDigest(request.Token))
	return result, nil
}

// recordFinding records a verified finding for a joined fresh worker with its hidden token.
func (worker *freshWorker) recordFinding(call toolCall) (wire.Value, error) {
	token, err := worker.credential()
	if err != nil {
		return wire.Value{}, err
	}
	request := &wire.RecordFinding{Workspace: worker.shim.workspace, Token: &token}
	if err := wire.ReadArguments(request, call.tool, call.arguments, freshRecordFindingArguments); err != nil {
		return wire.Value{}, err
	}
	if worker.shim.directory == "" {
		return wire.Value{}, errNoCheckout
	}
	request.Directory = worker.shim.directory
	result, err := exchangeRest(call.ctx, worker.shim.core, request, freshRecordFindingArguments)
	if err != nil {
		return wire.Value{}, err
	}
	worker.shim.presence.touch(call.request, token)
	return result, nil
}

// searchKB searches the federated knowledge base for a joined fresh worker.
func (worker *freshWorker) searchKB(call toolCall) (wire.Value, error) {
	token, err := worker.credential()
	if err != nil {
		return wire.Value{}, err
	}
	request := &wire.SearchKB{
		Workspace: worker.shim.workspace,
		Directory: optionalDirectory(worker.shim.directory),
		Token:     &token,
	}
	result, err := worker.shim.send(call, request, freshSearchKBArguments)
	if err != nil {
		return wire.Value{}, err
	}
	worker.shim.presence.touch(call.request, token)
	return result, nil
}

// requestKB opens or queries a cross-repo knowledge gap for a joined fresh worker.
func (worker *freshWorker) requestKB(call toolCall) (wire.Value, error) {
	token, err := worker.credential()
	if err != nil {
		return wire.Value{}, err
	}
	request := &wire.RequestKB{
		Workspace: worker.shim.workspace,
		Directory: optionalDirectory(worker.shim.directory),
		Token:     &token,
	}
	result, err := worker.shim.send(call, request, freshRequestKBArguments)
	if err != nil {
		return wire.Value{}, err
	}
	worker.shim.presence.touch(call.request, token)
	return result, nil
}

// claimTask atomically claims an unassigned pool task for a joined fresh worker.
func (worker *freshWorker) claimTask(call toolCall) (wire.Value, error) {
	token, err := worker.credential()
	if err != nil {
		return wire.Value{}, err
	}
	request := &wire.ClaimTask{Workspace: worker.shim.workspace, Token: token}
	result, err := worker.shim.send(call, request, freshClaimTaskArguments)
	if err != nil {
		return wire.Value{}, err
	}
	worker.shim.state.clearWaits()
	worker.shim.presence.touch(call.request, token)
	return result, nil
}

// patchCreateConversationSchema adds the optional isolated flag to create_conversation.
func patchCreateConversationSchema(entry wire.Value) wire.Value {
	desc := schemaBool(
		"Isolated",
		false,
		"Enable isolated task mode: workers only see their own tasks and leader updates, peer-to-peer chat is disabled in favor of the knowledge base, and leads can post unassigned pool tasks claimed via claim_task.",
	)
	return addSchemaProperty(entry, "isolated", desc)
}

// patchPostMessageSchema adds the optional supersedes message ID to post_message.
func patchPostMessageSchema(entry wire.Value) wire.Value {
	desc := schemaNullableInt(
		"Supersedes",
		1,
		wire.MaxCursor,
		"Optional ID of an earlier message you authored that this message replaces; superseded messages are omitted from catch-up and isolated reads.",
	)
	return addSchemaProperty(entry, "supersedes", desc)
}

// addSchemaProperty appends property to entry.inputSchema.properties without reordering
// existing keys.
func addSchemaProperty(entry wire.Value, propertyName string, propertySchema wire.Value) wire.Value {
	schema, ok := entry.Get("inputSchema")
	if !ok {
		return entry
	}
	props, ok := schema.Get("properties")
	if !ok {
		props = wire.NewObject()
	}
	props.Set(propertyName, propertySchema)
	schema.Set("properties", props)
	entry.Set("inputSchema", schema)
	return entry
}

// recordFindingToolEntry returns the ordered MCP tool descriptor for record_finding.
func recordFindingToolEntry(withToken bool) wire.Value {
	props := wire.NewObject()
	props.Set("submission_id", schemaString("Submission Id", 1, wire.MaxKeyLength, "Unique client-chosen ID for retry idempotency."))
	props.Set("scope", schemaString("Scope", 1, wire.MaxScopeLength, "Module, area, or subsystem this finding covers (e.g. 'auth/jwt' or 'http/v2')."))
	props.Set("claim", schemaString("Claim", 1, wire.MaxClaimLength, "Concise, falsifiable statement of the verified finding, cross-repo contract, or decision."))
	props.Set("evidence", evidenceListSchema())
	props.Set("kind", schemaEnum("Kind", wire.FindingKinds, "fact", "Finding category: 'fact' (code behavior), 'contract' (cross-repo interface), or 'decision'."))
	if withToken {
		props.Set("token", schemaNullableString("Token", 1, wire.MaxKeyLength, "Optional participant token to attribute this finding to your conversation slot."))
	}
	props.Set("repo", schemaNullableString("Repo", 1, wire.MaxLabelLength, "Optional repository name override (defaults to this checkout's repository name)."))
	props.Set("group", schemaNullableString("Group", 1, wire.MaxRepoGroupLength, "Optional repository federation group override."))
	props.Set("propose_markdown", schemaBool("Propose Markdown", false, "Set true to queue this verified claim for human approval into the repository's Markdown docs."))
	props.Set("supersedes", schemaNullableString("Supersedes", 1, wire.MaxKBIDLength, "Optional claim ID that this finding replaces."))
	props.Set("contradicts", schemaNullableString("Contradicts", 1, wire.MaxKBIDLength, "Optional claim ID that this finding contradicts, marking it contested."))
	props.Set("resolves_gap", schemaNullableString("Resolves Gap", 1, wire.MaxKBIDLength, "Optional knowledge gap ID (g_...) that this finding answers."))

	description := "Record a code-verified finding, cross-repo contract, or decision in the shared knowledge base.\n\n" +
		"Every evidence item is verified against disk before indexing: cite exact 1-based line ranges (start_line..end_line) and verbatim excerpts from files inside this repository checkout. " +
		"Verified claims become immediately searchable across repositories in the same group. " +
		"Set propose_markdown=true only for durable facts that should be approved into repository Markdown docs."
	return makeToolEntry("record_finding", description, props, []string{"submission_id", "scope", "claim", "evidence"})
}

// searchKBToolEntry returns the ordered MCP tool descriptor for search_kb.
func searchKBToolEntry(withToken bool) wire.Value {
	props := wire.NewObject()
	props.Set("query", schemaString("Query", 1, wire.MaxKBQueryLength, "Search keywords matched against verified claims, scopes, and enrolled Markdown sections."))
	if withToken {
		props.Set("token", schemaNullableString("Token", 1, wire.MaxKeyLength, "Optional participant token."))
	}
	props.Set("repo", schemaNullableString("Repo", 1, wire.MaxLabelLength, "Optional repository name filter."))
	props.Set("group", schemaNullableString("Group", 1, wire.MaxRepoGroupLength, "Optional repository group filter (defaults to this checkout's configured group)."))
	props.Set("scope", schemaNullableString("Scope", 1, wire.MaxScopeLength, "Optional scope filter."))
	props.Set("kind", schemaNullableEnum("Kind", wire.FindingKinds, "Optional kind filter: 'fact', 'contract', or 'decision'."))
	props.Set("after_seq", schemaNullableInt("After Seq", 0, wire.MaxCursor, "Optional sequence cursor to return only claims recorded after this sequence number."))

	description := "Search live verified findings, cross-repo contracts, and enrolled Markdown notes across this repository and its federation group.\n\n" +
		"Call search_kb before re-exploring code or asking another repo's agent; stale claims are automatically detected when cited files change."
	return makeToolEntry("search_kb", description, props, []string{"query"})
}

// requestKBToolEntry returns the ordered MCP tool descriptor for request_kb.
func requestKBToolEntry(withToken bool) wire.Value {
	props := wire.NewObject()
	props.Set("submission_id", schemaString("Submission Id", 1, wire.MaxKeyLength, "Unique client-chosen ID for retry idempotency."))
	props.Set("target_repo", schemaString("Target Repo", 1, wire.MaxScopeLength, "Name of the repository that owns the answer (e.g. 'repo-api')."))
	props.Set("question", schemaString("Question", 1, wire.MaxQuestionLength, "Specific question to answer from the target repository's code or contracts."))
	props.Set("scope", schemaNullableString("Scope", 1, wire.MaxScopeLength, "Optional module or subsystem scope in the target repository."))
	if withToken {
		props.Set("token", schemaNullableString("Token", 1, wire.MaxKeyLength, "Optional participant token to associate this gap with your conversation."))
	}

	description := "Query another repository's knowledge base and open a trackable cross-repo knowledge gap (g_...) if no verified claim answers the question.\n\n" +
		"Agents working in the target repository see open gaps and resolve them via record_finding(..., resolves_gap=gap_id)."
	return makeToolEntry("request_kb", description, props, []string{"submission_id", "target_repo", "question"})
}

// claimTaskToolEntry returns the ordered MCP tool descriptor for claim_task.
func claimTaskToolEntry(withToken bool) wire.Value {
	props := wire.NewObject()
	var required []string
	if withToken {
		props.Set("token", schemaString("Token", 1, wire.MaxKeyLength, "Your participant token from join_conversation or create_conversation."))
		required = []string{"token"}
	}
	props.Set("task_id", schemaNullableInt("Task Id", 1, wire.MaxCursor, "Optional specific unassigned task message ID to claim; omit to atomically claim the earliest open pool task."))

	description := "Atomically claim an unassigned pool task in an isolated conversation.\n\n" +
		"Pass task_id to claim a specific open pool task, or omit task_id to take the earliest available task. " +
		"Once claimed, reply to the task ID with kind='done' or kind='blocker' as usual."
	return makeToolEntry("claim_task", description, props, required)
}

// evidenceListSchema returns the JSON Schema for record_finding.evidence.
func evidenceListSchema() wire.Value {
	itemProps := wire.NewObject()
	itemProps.Set("path", schemaString("Path", 1, wire.MaxEvidencePathLen, "Repository-relative file path (must stay inside the repository root)."))
	itemProps.Set("start_line", schemaInt("Start Line", 1, wire.MaxCursor, "1-based inclusive starting line number."))
	itemProps.Set("end_line", schemaInt("End Line", 1, wire.MaxCursor, "1-based inclusive ending line number (>= start_line)."))
	itemProps.Set("excerpt", schemaString("Excerpt", 1, wire.MaxEvidenceExcerpt, "Exact verbatim text of lines start_line..end_line from disk."))
	itemProps.Set("commit", schemaNullableString("Commit", 1, wire.MaxEvidenceCommit, "Optional Git commit SHA where the excerpt was read."))

	item := wire.NewObject()
	item.Set("additionalProperties", wire.BoolValue(false))
	item.Set("description", wire.TextValue("One file citation verified against disk."))
	item.Set("properties", itemProps)
	item.Set("required", wire.TextList([]string{"path", "start_line", "end_line", "excerpt"}))
	item.Set("title", wire.TextValue("FindingEvidence"))
	item.Set("type", wire.TextValue("object"))

	list := wire.NewObject()
	list.Set("description", wire.TextValue(fmt.Sprintf("1 to %d verbatim file:line citations verified against disk.", wire.MaxEvidenceItems)))
	list.Set("items", item)
	list.Set("maxItems", wire.IntValue(wire.MaxEvidenceItems))
	list.Set("minItems", wire.IntValue(1))
	list.Set("title", wire.TextValue("Evidence"))
	list.Set("type", wire.TextValue("array"))
	return list
}

// makeToolEntry constructs one ordered tools/list entry.
func makeToolEntry(name, description string, properties wire.Value, required []string) wire.Value {
	schema := wire.NewObject()
	schema.Set("type", wire.TextValue("object"))
	schema.Set("properties", properties)
	if len(required) > 0 {
		schema.Set("required", wire.TextList(required))
	}
	schema.Set("title", wire.TextValue(name+"Arguments"))

	entry := wire.NewObject()
	entry.Set("description", wire.TextValue(description))
	entry.Set("inputSchema", schema)
	entry.Set("name", wire.TextValue(name))
	return entry
}

func schemaString(title string, minLen, maxLen int, description string) wire.Value {
	prop := wire.NewObject()
	prop.Set("description", wire.TextValue(description))
	prop.Set("maxLength", wire.IntValue(int64(maxLen)))
	prop.Set("minLength", wire.IntValue(int64(minLen)))
	prop.Set("title", wire.TextValue(title))
	prop.Set("type", wire.TextValue("string"))
	return prop
}

func schemaNullableString(title string, minLen, maxLen int, description string) wire.Value {
	strBranch := wire.NewObject()
	strBranch.Set("maxLength", wire.IntValue(int64(maxLen)))
	strBranch.Set("minLength", wire.IntValue(int64(minLen)))
	strBranch.Set("type", wire.TextValue("string"))

	nullBranch := wire.NewObject()
	nullBranch.Set("type", wire.TextValue("null"))

	prop := wire.NewObject()
	prop.Set("anyOf", wire.ListValue([]wire.Value{strBranch, nullBranch}))
	prop.Set("default", wire.NullValue())
	prop.Set("description", wire.TextValue(description))
	prop.Set("title", wire.TextValue(title))
	return prop
}

func schemaInt(title string, minimum, maximum int64, description string) wire.Value {
	prop := wire.NewObject()
	prop.Set("description", wire.TextValue(description))
	prop.Set("maximum", wire.IntValue(maximum))
	prop.Set("minimum", wire.IntValue(minimum))
	prop.Set("title", wire.TextValue(title))
	prop.Set("type", wire.TextValue("integer"))
	return prop
}

func schemaNullableInt(title string, minimum, maximum int64, description string) wire.Value {
	intBranch := wire.NewObject()
	intBranch.Set("maximum", wire.IntValue(maximum))
	intBranch.Set("minimum", wire.IntValue(minimum))
	intBranch.Set("type", wire.TextValue("integer"))

	nullBranch := wire.NewObject()
	nullBranch.Set("type", wire.TextValue("null"))

	prop := wire.NewObject()
	prop.Set("anyOf", wire.ListValue([]wire.Value{intBranch, nullBranch}))
	prop.Set("default", wire.NullValue())
	prop.Set("description", wire.TextValue(description))
	prop.Set("title", wire.TextValue(title))
	return prop
}

func schemaBool(title string, fallback bool, description string) wire.Value {
	prop := wire.NewObject()
	prop.Set("default", wire.BoolValue(fallback))
	prop.Set("description", wire.TextValue(description))
	prop.Set("title", wire.TextValue(title))
	prop.Set("type", wire.TextValue("boolean"))
	return prop
}

func schemaEnum(title string, allowed []string, fallback, description string) wire.Value {
	prop := wire.NewObject()
	prop.Set("default", wire.TextValue(fallback))
	prop.Set("description", wire.TextValue(description))
	prop.Set("enum", wire.TextList(allowed))
	prop.Set("title", wire.TextValue(title))
	prop.Set("type", wire.TextValue("string"))
	return prop
}

func schemaNullableEnum(title string, allowed []string, description string) wire.Value {
	enumBranch := wire.NewObject()
	enumBranch.Set("enum", wire.TextList(allowed))
	enumBranch.Set("type", wire.TextValue("string"))

	nullBranch := wire.NewObject()
	nullBranch.Set("type", wire.TextValue("null"))

	prop := wire.NewObject()
	prop.Set("anyOf", wire.ListValue([]wire.Value{enumBranch, nullBranch}))
	prop.Set("default", wire.NullValue())
	prop.Set("description", wire.TextValue(description))
	prop.Set("title", wire.TextValue(title))
	return prop
}
