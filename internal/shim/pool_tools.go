package shim

import (
	"errors"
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

// addGoldenTools applies description and _meta updates and adds properties and tools to a
// recorded tools/list result. Both eras get the same updates.
func addGoldenTools(entries []wire.Value, additive []byte) ([]wire.Value, error) {
	document, err := wire.Parse(additive)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(updateDescriptions(entries, document), updateMetadata(entries, document), addProperties(entries, document)); err != nil {
		return nil, err
	}
	tools, _ := document.Get("tools")
	return append(entries, tools.Items...), nil
}

// toolIndex returns the position of the tool named name in entries, or -1.
func toolIndex(entries []wire.Value, name string) int {
	return slices.IndexFunc(entries, func(entry wire.Value) bool { return textField(entry, "name") == name })
}

// updateDescriptions replaces the description of each tool that the additions describe.
func updateDescriptions(entries []wire.Value, document wire.Value) error {
	descriptions, _ := document.Get("descriptions")
	for _, name := range descriptions.Keys() {
		index := toolIndex(entries, name)
		if index < 0 {
			return fmt.Errorf("updated description names the unknown tool %q", name)
		}
		description, _ := descriptions.Get(name)
		entries[index].Set("description", description)
	}
	return nil
}

// updateMetadata sets the _meta of each tool that the additions give metadata to.
func updateMetadata(entries []wire.Value, document wire.Value) error {
	metas, _ := document.Get("meta")
	for _, name := range metas.Keys() {
		index := toolIndex(entries, name)
		meta, _ := metas.Get(name)
		if index < 0 {
			return fmt.Errorf("tool metadata names the unknown tool %q", name)
		}
		if meta.Kind != wire.Object {
			return fmt.Errorf("the metadata of tool %q is not an object", name)
		}
		entries[index] = withMetaFirst(entries[index], meta)
	}
	return nil
}

// withMetaFirst returns entry with _meta as its first member and its other members in
// their order. The SDK writes the _meta of a tool first, so the recorded list keeps
// matching what the server serves.
func withMetaFirst(entry, meta wire.Value) wire.Value {
	updated := wire.NewObject()
	updated.Set("_meta", meta.Copy())
	for _, key := range entry.Keys() {
		if key != "_meta" {
			member, _ := entry.Get(key)
			updated.Set(key, member)
		}
	}
	return updated
}

// addProperties appends the added properties of each tool to its input schema.
func addProperties(entries []wire.Value, document wire.Value) error {
	added, _ := document.Get("addedProperties")
	for _, name := range added.Keys() {
		index := toolIndex(entries, name)
		if index < 0 {
			return fmt.Errorf("additive properties name the unknown tool %q", name)
		}
		properties, _ := added.Get(name)
		appendSchemaProperties(entries[index], properties)
	}
	return nil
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
