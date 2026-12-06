package shim

import (
	"testing"

	"github.com/witseko/agentcy/internal/wire"
	"github.com/witseko/agentcy/protocol"
)

// post_message forwards checkpoint=true and leaves it false when absent.
func TestPostMessageForwardsCheckpoint(t *testing.T) {
	core := &fakeCore{answers: map[string]string{"post": `{"message_id":9}`}}
	client := connectRaw(t, newTestServer(t, core), true, `{}`)
	res, _ := client.call("tools/call", `{"name":"post_message","arguments":{"token":"tok","submission_id":"c1","body":"State","checkpoint":true}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("post_message checkpoint failed: %s", res)
	}
	res, _ = client.call("tools/call", `{"name":"post_message","arguments":{"token":"tok","submission_id":"c2","body":"Plain"}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("post_message failed: %s", res)
	}
	if !core.requests[0].(*wire.Post).Checkpoint || core.requests[1].(*wire.Post).Checkpoint {
		t.Fatalf("checkpoint flags = %v, %v; want true, false", core.requests[0].(*wire.Post).Checkpoint, core.requests[1].(*wire.Post).Checkpoint)
	}
}

// Every join's 'next' asks the member to title its session by the naming rule. A join
// that carries a checkpoint also says how to continue, and tells the chat to page on when
// more messages follow.
func TestJoinNextAsksForTheSessionTitleAndContinuesFromTheCheckpoint(t *testing.T) {
	rename := `Check your session title now. If your app lets you rename this session, set its title to "[ab12] W (worker) - Fix the cache".`
	base := "You continue this slot from its checkpoint. Read older history only if a task needs it."
	more := base + " More messages follow your checkpoint than one page holds: read on after the cursor with wait_seconds=0 until more is false, and check conversation_status for your open tasks before you act."
	member := `"conversation":"c0ffeeab12","participant":"W","role":"worker","brief":"Fix the cache\nDetails","token":"tok"`
	cases := []struct {
		answer   string
		wantNext string
	}{
		{`{` + member + `,"checkpoint":{"id":4,"label":"W","body":"State"},"messages":[],"cursor":4,"more":false}`, rename + " " + base},
		{`{` + member + `,"checkpoint":{"id":4,"label":"W","body":"State"},"messages":[],"cursor":4,"more":true}`, rename + " " + more},
		{`{` + member + `,"messages":[],"cursor":0,"more":true}`, rename},
		{`{"conversation":"c0ffeeab12","participant":"Lead","role":"lead","brief":"Fix the cache","token":"tok","messages":[],"cursor":0,"more":false}`,
			`Check your session title now. If your app lets you rename this session, set its title to "[ab12] Lead - Fix the cache".`},
	}
	for index, testCase := range cases {
		core := &fakeCore{answers: map[string]string{"join": testCase.answer}}
		client := connectRaw(t, newTestServer(t, core), true, `{}`)
		res, _ := client.call("tools/call", `{"name":"join_conversation","arguments":{"code":"code-1"}}`)
		text, isErr := toolText(t, res)
		if isErr {
			t.Fatalf("join failed: %s", res)
		}
		result, err := wire.Parse([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if next, _ := result.Get("next"); next.StringOf() != testCase.wantNext {
			t.Errorf("case %d: next = %q, want %q", index, next.StringOf(), testCase.wantNext)
		}
	}
}

// The checkpoint argument is in the main shim's additions, which both eras get, and not
// in the fresh worker's, whose runs are not reinvited.
func TestCheckpointArgumentIsInTheMainAdditionsOnly(t *testing.T) {
	added := resultMember(t, string(protocol.MCPToolsAdditions), "addedProperties")
	post, _ := added.Get("post_message")
	if kind := schemaMember(post, "checkpoint.type").StringOf(); kind != "boolean" {
		t.Errorf("post_message checkpoint type = %q, want boolean", kind)
	}
	fresh := resultMember(t, string(protocol.FreshWorkerToolsAdditions), "addedProperties")
	freshPost, _ := fresh.Get("post_message")
	if freshPost.Has("checkpoint") {
		t.Error("the fresh worker serves checkpoint")
	}
	for _, golden := range [][]byte{protocol.MCPTools, protocol.MCPToolsLegacy} {
		tools, err := eraTools(golden, protocol.MCPToolsAdditions)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range tools {
			if textField(tool, "name") == "post_message" {
				found = schemaMember(tool, "inputSchema.properties.checkpoint.type").StringOf() == "boolean"
			}
		}
		if !found {
			t.Error("an era serves post_message without checkpoint")
		}
	}
}
