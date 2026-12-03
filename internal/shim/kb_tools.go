package shim

import (
	"fmt"
	"slices"

	"github.com/witseko/agentcy/internal/wire"
)

// Additive argument bindings for knowledge-base and isolated-task tools. The fresh worker
// binds the same arguments without the token, which it holds itself.
var (
	recordFindingArguments = sameNames(
		"submission_id", "scope", "claim", "evidence", "kind",
		"token", "repo", "group", "propose_markdown", "supersedes", "contradicts", "resolves_gap",
	)
	searchKBArguments  = sameNames("query", "token", "repo", "group", "scope", "kind", "after_seq")
	requestKBArguments = sameNames("submission_id", "target_repo", "question", "scope", "token")
	claimTaskArguments = sameNames("token", "task_id", "submission_id")

	freshRecordFindingArguments = withoutToken(recordFindingArguments)
	freshSearchKBArguments      = withoutToken(searchKBArguments)
	freshRequestKBArguments     = withoutToken(requestKBArguments)
	freshClaimTaskArguments     = withoutToken(claimTaskArguments)
)

// withoutToken returns a copy of bindings without the token argument.
func withoutToken(bindings []wire.Argument) []wire.Argument {
	return slices.DeleteFunc(slices.Clone(bindings), func(binding wire.Argument) bool {
		return binding.Name == "token"
	})
}

// addGoldenTools applies description updates and adds properties and tools to a recorded
// tools/list result. Both eras get the same updates.
func addGoldenTools(entries []wire.Value, additive []byte) ([]wire.Value, error) {
	document, err := wire.Parse(additive)
	if err != nil {
		return nil, err
	}
	descriptions, _ := document.Get("descriptions")
	for _, name := range descriptions.Keys() {
		index := slices.IndexFunc(entries, func(entry wire.Value) bool { return textField(entry, "name") == name })
		if index < 0 {
			return nil, fmt.Errorf("updated description names the unknown tool %q", name)
		}
		description, _ := descriptions.Get(name)
		entries[index].Set("description", description)
	}
	added, _ := document.Get("addedProperties")
	for _, name := range added.Keys() {
		index := slices.IndexFunc(entries, func(entry wire.Value) bool { return textField(entry, "name") == name })
		if index < 0 {
			return nil, fmt.Errorf("additive properties name the unknown tool %q", name)
		}
		properties, _ := added.Get(name)
		appendSchemaProperties(entries[index], properties)
	}
	tools, _ := document.Get("tools")
	return append(entries, tools.Items...), nil
}

// appendSchemaProperties appends the members of properties to entry.inputSchema.properties
// after the recorded ones.
func appendSchemaProperties(entry, properties wire.Value) {
	schema, _ := entry.Get("inputSchema")
	existing, _ := schema.Get("properties")
	for _, key := range properties.Keys() {
		value, _ := properties.Get(key)
		existing.Set(key, value)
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

// sendFinding fills a record_finding request from the arguments, attaches the checkout
// directory, and sends it. It refuses a shim without a checkout.
func (shim *shimServer) sendFinding(call toolCall, request *wire.RecordFinding, bindings []wire.Argument) (wire.Value, error) {
	if err := wire.ReadArguments(request, call.tool, call.arguments, bindings); err != nil {
		return wire.Value{}, err
	}
	if shim.directory == "" {
		return wire.Value{}, errNoCheckout
	}
	request.Directory = shim.directory
	return exchangeRest(call.ctx, shim.core, request, bindings)
}

// recordFinding validates arguments, attaches workspace and checkout directory, and sends
// a record_finding request to the core.
func (shim *shimServer) recordFinding(call toolCall) (wire.Value, error) {
	return shim.sendFinding(call, &wire.RecordFinding{Workspace: shim.workspace}, recordFindingArguments)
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

// asMember runs send with the worker's hidden token and, after a successful call, keeps
// the worker's session presence alive. Before the join it fails with errNotJoined.
func (worker *freshWorker) asMember(call toolCall, send func(token string) (wire.Value, error)) (wire.Value, error) {
	token, err := worker.credential()
	if err != nil {
		return wire.Value{}, err
	}
	result, err := send(token)
	if err != nil {
		return wire.Value{}, err
	}
	worker.shim.presence.touch(call.request, token)
	return result, nil
}

// recordFinding records a verified finding for a joined fresh worker with its hidden token.
func (worker *freshWorker) recordFinding(call toolCall) (wire.Value, error) {
	return worker.asMember(call, func(token string) (wire.Value, error) {
		request := &wire.RecordFinding{Workspace: worker.shim.workspace, Token: &token}
		return worker.shim.sendFinding(call, request, freshRecordFindingArguments)
	})
}

// searchKB searches the federated knowledge base for a joined fresh worker.
func (worker *freshWorker) searchKB(call toolCall) (wire.Value, error) {
	return worker.asMember(call, func(token string) (wire.Value, error) {
		request := &wire.SearchKB{
			Workspace: worker.shim.workspace,
			Directory: optionalDirectory(worker.shim.directory),
			Token:     &token,
		}
		return worker.shim.send(call, request, freshSearchKBArguments)
	})
}

// requestKB opens or queries a cross-repo knowledge gap for a joined fresh worker.
func (worker *freshWorker) requestKB(call toolCall) (wire.Value, error) {
	return worker.asMember(call, func(token string) (wire.Value, error) {
		request := &wire.RequestKB{
			Workspace: worker.shim.workspace,
			Directory: optionalDirectory(worker.shim.directory),
			Token:     &token,
		}
		return worker.shim.send(call, request, freshRequestKBArguments)
	})
}

// claimTask atomically claims an unassigned pool task for a joined fresh worker and
// forgets every quiet wait.
func (worker *freshWorker) claimTask(call toolCall) (wire.Value, error) {
	return worker.asMember(call, func(token string) (wire.Value, error) {
		request := &wire.ClaimTask{Workspace: worker.shim.workspace, Token: token}
		result, err := worker.shim.send(call, request, freshClaimTaskArguments)
		if err != nil {
			return wire.Value{}, err
		}
		worker.shim.state.clearWaits()
		return result, nil
	})
}
