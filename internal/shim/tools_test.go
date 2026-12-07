package shim

import (
	"slices"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
	"github.com/witseko/agentcy/protocol"
)

// toolBinding is the request and argument bindings of one tool. shimArguments are the
// arguments that the shim reads itself, at their positions in the signature.
type toolBinding struct {
	request       wire.Request
	bindings      []wire.Argument
	shimArguments map[int]string
}

// TestToolArgumentsFollowTheGoldenSignatures checks that each tool binds exactly the
// arguments of its golden input schema, in signature order, to fields of its request.
func TestToolArgumentsFollowTheGoldenSignatures(t *testing.T) {
	main := map[string]toolBinding{
		"create_conversation":       {&wire.Create{}, createArguments, nil},
		"invite_participant":        {&wire.Invite{}, inviteArguments, nil},
		"open_invite":               {&wire.OpenInvite{}, openInviteArguments, nil},
		"retire_participant":        {&wire.Retire{}, nameArguments, nil},
		"ping_participant":          {&wire.Ping{}, nameArguments, nil},
		"set_participant_role":      {&wire.SetRole{}, setRoleArguments, nil},
		"set_goal":                  {&wire.SetGoal{}, setGoalArguments, nil},
		"rename_participant":        {&wire.RenameParticipant{}, renameArguments, nil},
		"pause_conversation":        {&wire.Pause{}, pauseArguments, nil},
		"resume_conversation":       {&wire.Resume{}, pauseArguments, nil},
		"list_plugins":              {&wire.Plugins{}, tokenArguments, nil},
		"join_conversation":         {&wire.Join{}, joinArguments, nil},
		"report_usage":              {&wire.ReportUsage{}, usageArguments, nil},
		"post_message":              {&wire.Post{}, postArguments, nil},
		"read_messages":             {&wire.Read{}, readArguments, nil},
		"launch_participant":        {&wire.Launch{}, launchArguments, nil},
		"conversation_status":       {&wire.Status{}, tokenArguments, nil},
		"release_proposals":         {&wire.Release{}, tokenArguments, nil},
		"close_conversation":        {&wire.Close{}, closeArguments, nil},
		"reopen_conversation":       {&wire.Reopen{}, reopenArguments, nil},
		"list_closed_conversations": {&wire.ListClosed{}, listClosedArguments, nil},
		"read_closed_conversation":  {&wire.ReadClosed{}, readClosedArguments, nil},
		"claim_task":                {&wire.ClaimTask{}, claimTaskArguments, nil},
		"export_conversation":       {&wire.ExportConversation{}, exportArguments, nil},
		"write_concept":             {&wire.WriteConcept{}, writeConceptArguments, nil},
		"list_concepts":             {&wire.ListConcepts{}, tokenArguments, nil},
		"search_concepts":           {&wire.SearchConcepts{}, searchConceptsArguments, nil},
		"share_file":                {&wire.ShareFile{}, shareFileArguments, map[int]string{1: sourcePathArgument}},
		"read_file":                 {&wire.ReadFile{}, readFileArguments, nil},
	}
	fresh := map[string]toolBinding{
		"join_conversation":   {&wire.Join{}, nil, nil},
		"post_message":        {&wire.Post{}, freshPostArguments, nil},
		"read_messages":       {&wire.Read{}, freshReadArguments, nil},
		"conversation_status": {&wire.Status{}, nil, nil},
		"claim_task":          {&wire.ClaimTask{}, freshClaimTaskArguments, nil},
		"share_file":          {&wire.ShareFile{}, freshShareFileArguments, map[int]string{0: sourcePathArgument}},
		"read_file":           {&wire.ReadFile{}, freshReadFileArguments, nil},
	}
	checkBindings(t, protocol.MCPTools, protocol.MCPToolsAdditions, main)
	checkBindings(t, protocol.FreshWorkerTools, protocol.FreshWorkerToolsAdditions, fresh)
}

// checkBindings compares the bindings with the argument names of a golden tool list plus
// its additions.
func checkBindings(t *testing.T, golden, additions []byte, tools map[string]toolBinding) {
	t.Helper()
	entries, err := eraTools(golden, additions)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(tools) {
		t.Errorf("golden list has %d tools, the test knows %d", len(entries), len(tools))
	}
	for _, entry := range entries {
		name := textField(entry, "name")
		tool, found := tools[name]
		if !found {
			t.Errorf("no binding for tool %s", name)
			continue
		}
		schema, _ := entry.Get("inputSchema")
		properties, _ := schema.Get("properties")
		var bound []string
		for _, binding := range tool.bindings {
			bound = append(bound, binding.Name)
		}
		for position := range len(bound) + len(tool.shimArguments) {
			if name, own := tool.shimArguments[position]; own {
				bound = slices.Insert(bound, position, name)
			}
		}
		if !slices.Equal(bound, properties.Keys()) {
			t.Errorf("%s binds %v, the golden signature is %v", name, bound, properties.Keys())
		}
		// ReadArguments panics on a binding to a field that the request does not have.
		_ = wire.ReadArguments(tool.request, name, wire.NewObject(), tool.bindings)
	}
}

// A forged requestState stops any tool before it reads its arguments or calls the core.
func TestForgedRequestStateStopsEveryToolBeforeTheCore(t *testing.T) {
	core := &fakeCore{}
	client := connectRaw(t, newTestServer(t, core), true, `{}`)
	_, rpcError := client.call("tools/call", `{"name":"post_message","arguments":{"token":"t","submission_id":"s","body":"b"},"requestState":"forged.state"}`)
	if rpcError == nil || rpcError.Message != "Invalid or expired requestState" {
		t.Errorf("forged state: %v", rpcError)
	}
	if actions := core.actions(); len(actions) != 0 {
		t.Errorf("the core received %v", actions)
	}
}
