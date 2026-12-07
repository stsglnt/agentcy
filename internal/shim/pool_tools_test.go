package shim

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witseko/agentcy/internal/wire"
	"github.com/witseko/agentcy/protocol"
)

func TestMainShimPoolTaskAndIsolatedArgumentsForwardCleanly(t *testing.T) {
	core := &fakeCore{answers: map[string]string{
		"claim_task": `{"task_id":5,"claimed":true}`,
		"create":     `{"conversation":"0123456789abcdef01234567","token":"tok"}`,
		"post":       `{"message_id":9}`,
	}}
	client := connectRaw(t, newTestServer(t, core), true, `{}`)

	// 1. claim_task forwards token and optional task_id.
	res, rpcErr := client.call("tools/call", `{"name":"claim_task","arguments":{"token":"tok-1","submission_id":"claim-1","task_id":5}}`)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if text, isErr := toolText(t, res); isErr || !strings.Contains(text, `"claimed": true`) {
		t.Fatalf("claim_task result: isErr=%v text=%s", isErr, text)
	}
	ct := core.requests[0].(*wire.ClaimTask)
	if ct.Workspace != testWorkspace || ct.Token != "tok-1" || ct.SubmissionID != "claim-1" || ct.TaskID == nil || *ct.TaskID != 5 {
		t.Fatalf("unexpected ClaimTask: %+v", ct)
	}

	// 2. create_conversation passes isolated=true.
	res, _ = client.call("tools/call", `{"name":"create_conversation","arguments":{"brief":"Isolated work","your_name":"Lead","invitees":["W"],"isolated":true}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("create_conversation isolated failed: %s", res)
	}
	if !core.requests[1].(*wire.Create).Isolated {
		t.Fatal("expected Create.Isolated=true")
	}

	// 3. post_message passes supersedes.
	res, _ = client.call("tools/call", `{"name":"post_message","arguments":{"token":"tok","submission_id":"p1","body":"Replaced","supersedes":3}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("post_message supersedes failed: %s", res)
	}
	if supersedes := core.requests[2].(*wire.Post).Supersedes; supersedes == nil || *supersedes != 3 {
		t.Fatalf("expected Post.Supersedes=3, got %v", supersedes)
	}
}

// report_usage forwards the cache counts, the session and the context fill, and still
// accepts the old arguments.
func TestReportUsageForwardsCacheCountsAndSession(t *testing.T) {
	core := &fakeCore{answers: map[string]string{"report_usage": `{"participant":"W"}`}}
	client := connectRaw(t, newTestServer(t, core), true, `{}`)
	res, rpcErr := client.call("tools/call", `{"name":"report_usage","arguments":{"token":"tok","input_tokens":1,"output_tokens":2,"cache_read_tokens":30,"cache_creation_tokens":4,"session":"s-1","context_tokens":90000,"context_window":200000}}`)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("report_usage failed: %s", res)
	}
	full := core.requests[0].(*wire.ReportUsage)
	if full.CacheReadTokens != 30 || full.CacheCreationTokens != 4 || full.Session == nil || *full.Session != "s-1" ||
		full.ContextTokens != 90000 || full.ContextWindow != 200000 {
		t.Fatalf("unexpected ReportUsage: %+v", full)
	}
	res, _ = client.call("tools/call", `{"name":"report_usage","arguments":{"token":"tok","input_tokens":1,"output_tokens":2}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("old-style report_usage failed: %s", res)
	}
	old := core.requests[1].(*wire.ReportUsage)
	if old.CacheReadTokens != 0 || old.CacheCreationTokens != 0 || old.Session != nil || old.ContextTokens != 0 || old.ContextWindow != 0 {
		t.Fatalf("unexpected old-style ReportUsage: %+v", old)
	}
}

func TestFreshWorkerExposesClaimTaskWithHiddenToken(t *testing.T) {
	core := &fakeCore{answers: map[string]string{
		"join":       `{"conversation":"c","token":"secret-fresh-token","brief":"B"}`,
		"claim_task": `{"task_id":2,"claimed":true}`,
	}}
	server, err := NewFreshWorkerServer(testWorkspace, "join-code", core, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	client := connectRaw(t, server, true, `{}`)

	// Before join_conversation, claim_task refuses cleanly.
	beforeJoin, _ := client.call("tools/call", `{"name":"claim_task","arguments":{"submission_id":"claim-1"}}`)
	if text, isErr := toolText(t, beforeJoin); !isErr || !strings.Contains(text, errNotJoined.Error()) {
		t.Fatalf("expected join-first error, got isErr=%v text=%q", isErr, text)
	}

	// Join once; token stays hidden.
	joined, _ := client.call("tools/call", `{"name":"join_conversation","arguments":{}}`)
	if strings.Contains(joined, "secret-fresh-token") {
		t.Fatalf("fresh worker leaked token: %s", joined)
	}

	// Call claim_task without passing token; shim injects hidden token.
	res, rpcErr := client.call("tools/call", `{"name":"claim_task","arguments":{"submission_id":"claim-1"}}`)
	if rpcErr != nil {
		t.Fatalf("claim_task rpcErr=%v", rpcErr)
	}
	if text, isErr := toolText(t, res); isErr || strings.Contains(text, "secret-fresh-token") {
		t.Fatalf("claim_task failed or leaked token: isErr=%v text=%q", isErr, text)
	}
	ct := core.requests[1].(*wire.ClaimTask)
	if ct.Token != "secret-fresh-token" || ct.SubmissionID != "claim-1" || ct.TaskID != nil {
		t.Fatalf("fresh claim_task unexpected: %+v", ct)
	}
}

func TestBothErasServeIdenticalPoolTaskToolsAndAdditiveProperties(t *testing.T) {
	modern := connectRaw(t, newTestServer(t, &fakeCore{}), true, `{}`)
	legacy := connectRaw(t, newTestServer(t, &fakeCore{}), false, `{}`)

	modernRes, rpcErr := modern.call("tools/list", `{}`)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	legacyRes, rpcErr := legacy.call("tools/list", `{}`)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}

	modernTools := resultMember(t, modernRes, "tools").Items
	legacyTools := resultMember(t, legacyRes, "tools").Items
	if len(modernTools) != len(legacyTools) {
		t.Fatalf("era tool counts differ: modern=%d legacy=%d", len(modernTools), len(legacyTools))
	}

	seenClaim := false
	for index := range modernTools {
		mName := textField(modernTools[index], "name")
		lName := textField(legacyTools[index], "name")
		if mName != lName {
			t.Fatalf("tool[%d] name mismatch: modern=%q legacy=%q", index, mName, lName)
		}
		if mName == "claim_task" {
			seenClaim = true
			if modernTools[index].Compact() != legacyTools[index].Compact() {
				t.Errorf("tool %s differs across eras", mName)
			}
		}
	}
	if !seenClaim {
		t.Error("claim_task missing from tools/list")
	}
}

// The limits in the additions golden files are the limits that wire enforces.
func TestAdditionsGoldenLimitsMatchWire(t *testing.T) {
	limits := []struct {
		tool, path string
		want       int64
	}{
		{"claim_task", "task_id.anyOf.0.maximum", wire.MaxCursor},
		{"claim_task", "submission_id.maxLength", wire.MaxKeyLength},
	}
	for _, additions := range [][]byte{protocol.MCPToolsAdditions, protocol.FreshWorkerToolsAdditions} {
		tools := additionTools(t, additions)
		for _, limit := range limits {
			got, ok := schemaMember(tools[limit.tool], limit.path).IntOf()
			if !ok || got != limit.want {
				t.Errorf("%s %s is %d, wire allows %d", limit.tool, limit.path, got, limit.want)
			}
		}
	}
}

// The report_usage arguments that the additions file adds have the limits that wire enforces.
func TestAddedUsagePropertiesMatchWire(t *testing.T) {
	added := resultMember(t, string(protocol.MCPToolsAdditions), "addedProperties")
	usage, _ := added.Get("report_usage")
	for _, name := range []string{"cache_read_tokens", "cache_creation_tokens", "context_tokens", "context_window"} {
		minimum, minimumOK := schemaMember(usage, name+".minimum").IntOf()
		maximum, maximumOK := schemaMember(usage, name+".maximum").IntOf()
		if !minimumOK || !maximumOK || minimum != wire.CountRange.Minimum || maximum != wire.CountRange.Maximum {
			t.Errorf("report_usage %s allows %d to %d, wire allows %d to %d", name, minimum, maximum, wire.CountRange.Minimum, wire.CountRange.Maximum)
		}
	}
}

// additionTools maps each tool name of an additions golden file to its input schema
// properties.
func additionTools(t *testing.T, additions []byte) map[string]wire.Value {
	t.Helper()
	tools := map[string]wire.Value{}
	for _, entry := range resultMember(t, string(additions), "tools").Items {
		schema, _ := entry.Get("inputSchema")
		properties, _ := schema.Get("properties")
		tools[textField(entry, "name")] = properties
	}
	return tools
}

// read_messages waits up to wire.MaxWaitSeconds, and the shim gives up 10 seconds later.
// Its timeout hint covers that time, so a host that times out tool calls early, such as
// ZCode after 30 seconds, lets a waiting read finish. No other tool carries metadata.
func TestOnlyReadMessagesCarriesATimeoutHint(t *testing.T) {
	need := int64(wire.MaxWaitSeconds+10) * 1000
	for _, additions := range [][]byte{protocol.MCPToolsAdditions, protocol.FreshWorkerToolsAdditions} {
		metas := resultMember(t, string(additions), "meta")
		if keys := metas.Keys(); !slices.Equal(keys, []string{"read_messages"}) {
			t.Errorf("metadata names %v, want only read_messages", keys)
		}
		meta, _ := metas.Get("read_messages")
		if keys := meta.Keys(); !slices.Equal(keys, []string{"timeoutMs"}) {
			t.Errorf("read_messages metadata has %v, want only timeoutMs", keys)
		}
		if hint, ok := schemaMember(meta, "timeoutMs").IntOf(); !ok || hint < need {
			t.Errorf("read_messages hints %d ms, and a waiting read can take %d ms", hint, need)
		}
	}
}

// Every server serves the hint on read_messages, first as the SDK writes it, and metadata
// on no other tool.
func TestServedToolsHintTheWaitingRead(t *testing.T) {
	fresh, err := NewFreshWorkerServer(testWorkspace, "join-code", &fakeCore{}, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	servers := map[string]struct {
		server *mcp.Server
		modern bool
	}{
		"modern": {newTestServer(t, &fakeCore{}), true},
		"legacy": {newTestServer(t, &fakeCore{}), false},
		"fresh":  {fresh, false},
	}
	for name, entry := range servers {
		client := connectRaw(t, entry.server, entry.modern, `{}`)
		result, rpcError := client.call("tools/list", `{}`)
		if rpcError != nil {
			t.Fatal(rpcError)
		}
		for _, tool := range resultMember(t, result, "tools").Items {
			meta, found := tool.Get("_meta")
			toolName := textField(tool, "name")
			if toolName != "read_messages" {
				if found {
					t.Errorf("%s: %s carries metadata %s", name, toolName, meta.Compact())
				}
				continue
			}
			if hint, ok := schemaMember(meta, "timeoutMs").IntOf(); !found || tool.Keys()[0] != "_meta" || !ok || hint < int64(wire.MaxWaitSeconds)*1000 {
				t.Errorf("%s: read_messages is %s", name, tool.Compact()[:min(len(tool.Compact()), 60)])
			}
		}
	}
}

// The additions name a recorded tool when they describe it, give it metadata, or add a
// property to it, and the metadata is an object.
func TestAdditionsMustNameARecordedToolWithObjectMetadata(t *testing.T) {
	golden := protocol.MCPTools
	for name, additions := range map[string]string{
		"unknown described":   `{"descriptions":{"nope":"d"}}`,
		"unknown metadata":    `{"meta":{"nope":{"timeoutMs":1}}}`,
		"metadata not object": `{"meta":{"read_messages":60000}}`,
		"unknown property":    `{"addedProperties":{"nope":{"x":{}}}}`,
	} {
		if _, err := eraTools(golden, []byte(additions)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := eraTools(golden, []byte(`{"meta":{"read_messages":{"timeoutMs":60000}}}`)); err != nil {
		t.Errorf("valid metadata: %v", err)
	}
}

// schemaMember follows a dotted path of object keys and list indexes from value.
func schemaMember(value wire.Value, path string) wire.Value {
	for _, step := range strings.Split(path, ".") {
		if index, err := strconv.Atoi(step); err == nil && index < len(value.Items) {
			value = value.Items[index]
			continue
		}
		value, _ = value.Get(step)
	}
	return value
}

// The set_goal tool is in the main additions file only, because a fresh worker cannot set
// goals, and its limits and states are the ones that wire enforces.
func TestSetGoalToolMatchesWire(t *testing.T) {
	if _, found := additionTools(t, protocol.FreshWorkerToolsAdditions)["set_goal"]; found {
		t.Error("the fresh worker serves set_goal")
	}
	properties, found := additionTools(t, protocol.MCPToolsAdditions)["set_goal"]
	if !found {
		t.Fatal("set_goal missing from the main additions")
	}
	limits := map[string]int64{"text.maxLength": wire.MaxGoalLength, "member.anyOf.0.maxLength": wire.MaxLabelLength, "token.maxLength": wire.MaxKeyLength}
	for path, want := range limits {
		if got, ok := schemaMember(properties, path).IntOf(); !ok || got != want {
			t.Errorf("set_goal %s is %d, wire allows %d", path, got, want)
		}
	}
	states := schemaMember(properties, "state.anyOf.0.enum")
	if len(states.Items) != len(wire.GoalStates) {
		t.Fatalf("set_goal states = %s, want %v", states.Compact(), wire.GoalStates)
	}
	for index, state := range wire.GoalStates {
		if states.Items[index].StringOf() != state {
			t.Errorf("set_goal state %d is %s, want %s", index, states.Items[index].StringOf(), state)
		}
	}
}
