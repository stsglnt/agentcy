package shim

import (
	"fmt"
	"slices"

	"github.com/witseko/agentcy/internal/wire"
)

// Additive argument bindings for isolated-task tools. The fresh worker binds the same
// arguments without the token, which it holds itself.
var (
	claimTaskArguments      = sameNames("token", "task_id", "submission_id")
	freshClaimTaskArguments = withoutToken(claimTaskArguments)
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
