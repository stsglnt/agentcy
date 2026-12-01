package shim

import (
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

func TestMainShimKBToolsForwardWorkspaceAndDirectory(t *testing.T) {
	core := &fakeCore{answers: map[string]string{
		"record_finding": `{"claim_id":"c_abc1","tier":"live_verified"}`,
		"search_kb":      `{"claims":[]}`,
		"request_kb":     `{"gap_id":"g_xyz1","claims":[]}`,
		"claim_task":     `{"task_id":5,"claimed":true}`,
		"create":         `{"conversation":"0123456789abcdef01234567","token":"tok"}`,
		"post":           `{"message_id":9}`,
	}}
	client := connectRaw(t, newTestServer(t, core), true, `{}`)

	// 1. record_finding automatically attaches shim.workspace and shim.directory.
	res, rpcErr := client.call("tools/call", `{"name":"record_finding","arguments":{"submission_id":"sub-1","scope":"auth/jwt","claim":"JWT expires in 15m","kind":"contract","propose_markdown":true,"evidence":[{"path":"auth.go","start_line":10,"end_line":12,"excerpt":"\treturn 15 * time.Minute","commit":"deadbeef"}],"resolves_gap":"g_1"}}`)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if text, isErr := toolText(t, res); isErr || !strings.Contains(text, `"claim_id": "c_abc1"`) {
		t.Fatalf("record_finding result: isErr=%v text=%s", isErr, text)
	}
	rf, ok := core.requests[0].(*wire.RecordFinding)
	if !ok {
		t.Fatalf("expected *wire.RecordFinding, got %T", core.requests[0])
	}
	if rf.Workspace != testWorkspace || rf.Directory != "/tmp/checkout" || rf.Kind != "contract" || !rf.ProposeMarkdown {
		t.Fatalf("unexpected RecordFinding: %+v", rf)
	}
	if len(rf.Evidence) != 1 || rf.Evidence[0].Excerpt != "\treturn 15 * time.Minute" {
		t.Fatalf("unexpected evidence: %+v", rf.Evidence)
	}

	// 2. search_kb forwards workspace, directory, filters, and after_seq.
	res, _ = client.call("tools/call", `{"name":"search_kb","arguments":{"query":"JWT","repo":"api","group":"platform","kind":"contract","after_seq":4}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("search_kb failed: %s", res)
	}
	sk := core.requests[1].(*wire.SearchKB)
	if sk.Workspace != testWorkspace || sk.Directory == nil || *sk.Directory != "/tmp/checkout" || sk.AfterSeq != 4 || *sk.Group != "platform" {
		t.Fatalf("unexpected SearchKB: %+v", sk)
	}

	// 3. request_kb forwards workspace, directory, submission_id, target_repo, question.
	res, _ = client.call("tools/call", `{"name":"request_kb","arguments":{"submission_id":"rq-1","target_repo":"repo-api","scope":"auth","question":"What issuer is checked?"}}`)
	if text, isErr := toolText(t, res); isErr || !strings.Contains(text, `"gap_id": "g_xyz1"`) {
		t.Fatalf("request_kb result: isErr=%v text=%s", isErr, text)
	}
	rq := core.requests[2].(*wire.RequestKB)
	if rq.Workspace != testWorkspace || rq.Directory == nil || *rq.Directory != "/tmp/checkout" || rq.TargetRepo != "repo-api" {
		t.Fatalf("unexpected RequestKB: %+v", rq)
	}

	// 4. claim_task forwards token and optional task_id.
	res, _ = client.call("tools/call", `{"name":"claim_task","arguments":{"token":"tok-1","task_id":5}}`)
	if text, isErr := toolText(t, res); isErr || !strings.Contains(text, `"claimed": true`) {
		t.Fatalf("claim_task result: isErr=%v text=%s", isErr, text)
	}
	ct := core.requests[3].(*wire.ClaimTask)
	if ct.Workspace != testWorkspace || ct.Token != "tok-1" || ct.TaskID != 5 {
		t.Fatalf("unexpected ClaimTask: %+v", ct)
	}

	// 5. create_conversation passes isolated=true and post_message passes supersedes.
	res, _ = client.call("tools/call", `{"name":"create_conversation","arguments":{"brief":"Isolated work","your_name":"Lead","invitees":["W"],"isolated":true}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("create_conversation isolated failed: %s", res)
	}
	if !core.requests[4].(*wire.Create).Isolated {
		t.Fatal("expected Create.Isolated=true")
	}

	res, _ = client.call("tools/call", `{"name":"post_message","arguments":{"token":"tok","submission_id":"p1","body":"Replaced","supersedes":3}}`)
	if _, isErr := toolText(t, res); isErr {
		t.Fatalf("post_message supersedes failed: %s", res)
	}
	if core.requests[5].(*wire.Post).Supersedes != 3 {
		t.Fatalf("expected Post.Supersedes=3, got %d", core.requests[5].(*wire.Post).Supersedes)
	}
}

func TestRecordFindingRequiresCheckoutDirectory(t *testing.T) {
	core := &fakeCore{}
	server, err := NewServer(Config{Workspace: testWorkspace, Directory: "", Version: "9.9.9", Core: core})
	if err != nil {
		t.Fatal(err)
	}
	client := connectRaw(t, server, false, `{}`)
	res, _ := client.call("tools/call", `{"name":"record_finding","arguments":{"submission_id":"s1","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}}`)
	text, isErr := toolText(t, res)
	if !isErr || !strings.Contains(text, errNoCheckout.Error()) {
		t.Fatalf("expected errNoCheckout, got isErr=%v text=%q", isErr, text)
	}
	if len(core.requests) != 0 {
		t.Fatalf("core should not be called without checkout, got %v", core.actions())
	}
}

func TestFreshWorkerExposesKBToolsWithHiddenToken(t *testing.T) {
	core := &fakeCore{answers: map[string]string{
		"join":           `{"conversation":"c","token":"secret-fresh-token","brief":"B"}`,
		"record_finding": `{"claim_id":"c_fresh1","tier":"live_verified"}`,
		"search_kb":      `{"claims":[]}`,
		"request_kb":     `{"gap_id":"g_fresh1"}`,
		"claim_task":     `{"task_id":2,"claimed":true}`,
	}}
	server, err := NewFreshWorkerServerWithDirectory(testWorkspace, "/tmp/fresh-repo", "join-code", core, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := connectRaw(t, server, true, `{}`)

	// Before join_conversation, KB tools refuse cleanly.
	beforeJoin, _ := client.call("tools/call", `{"name":"search_kb","arguments":{"query":"retry"}}`)
	if text, isErr := toolText(t, beforeJoin); !isErr || !strings.Contains(text, errNotJoined.Error()) {
		t.Fatalf("expected join-first error, got isErr=%v text=%q", isErr, text)
	}

	// Join once; token stays hidden.
	joined, _ := client.call("tools/call", `{"name":"join_conversation","arguments":{}}`)
	if strings.Contains(joined, "secret-fresh-token") {
		t.Fatalf("fresh worker leaked token: %s", joined)
	}

	// Call all four KB / pool tools without passing token; shim injects hidden token + directory.
	for _, call := range []string{
		`{"name":"record_finding","arguments":{"submission_id":"f1","scope":"worker","claim":"Safe retry","evidence":[{"path":"retry.go","start_line":1,"end_line":2,"excerpt":"func Retry()"}]}}`,
		`{"name":"search_kb","arguments":{"query":"retry"}}`,
		`{"name":"request_kb","arguments":{"submission_id":"f2","target_repo":"repo-api","question":"Timeout?"}}`,
		`{"name":"claim_task","arguments":{}}`,
	} {
		res, rpcErr := client.call("tools/call", call)
		if rpcErr != nil {
			t.Fatalf("call %s rpcErr=%v", call, rpcErr)
		}
		if text, isErr := toolText(t, res); isErr || strings.Contains(text, "secret-fresh-token") {
			t.Fatalf("call %s failed or leaked token: isErr=%v text=%q", call, isErr, text)
		}
	}

	rf := core.requests[1].(*wire.RecordFinding)
	if rf.Directory != "/tmp/fresh-repo" || rf.Token == nil || *rf.Token != "secret-fresh-token" {
		t.Fatalf("fresh record_finding missing token/directory: %+v", rf)
	}
	sk := core.requests[2].(*wire.SearchKB)
	if sk.Directory == nil || *sk.Directory != "/tmp/fresh-repo" || sk.Token == nil || *sk.Token != "secret-fresh-token" {
		t.Fatalf("fresh search_kb missing token/directory: %+v", sk)
	}
	rq := core.requests[3].(*wire.RequestKB)
	if rq.Token == nil || *rq.Token != "secret-fresh-token" {
		t.Fatalf("fresh request_kb missing token: %+v", rq)
	}
	ct := core.requests[4].(*wire.ClaimTask)
	if ct.Token != "secret-fresh-token" || ct.TaskID != 0 {
		t.Fatalf("fresh claim_task unexpected: %+v", ct)
	}
}

func TestKBToolValidationErrorsReportCleanly(t *testing.T) {
	core := &fakeCore{}
	client := connectRaw(t, newTestServer(t, core), false, `{}`)

	// Missing required evidence fails at shim argument validation before reaching core.
	res, _ := client.call("tools/call", `{"name":"record_finding","arguments":{"submission_id":"s","scope":"auth","claim":"fact"}}`)
	text, isErr := toolText(t, res)
	if !isErr || !strings.Contains(text, "record_findingArguments") || !strings.Contains(text, "evidence") {
		t.Fatalf("unexpected validation error: isErr=%v text=%q", isErr, text)
	}

	// end_line < start_line rejected before reaching core.
	res, _ = client.call("tools/call", `{"name":"record_finding","arguments":{"submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":10,"end_line":5,"excerpt":"x"}]}}`)
	text, isErr = toolText(t, res)
	if !isErr || !strings.Contains(text, "end_line") {
		t.Fatalf("expected end_line error, got isErr=%v text=%q", isErr, text)
	}
	if len(core.requests) != 0 {
		t.Fatalf("core should not receive invalid requests, got %v", core.actions())
	}
}

func TestBothErasServeIdenticalKBToolsAndAdditiveProperties(t *testing.T) {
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

	kbTools := map[string]bool{
		"record_finding": false,
		"search_kb":      false,
		"request_kb":     false,
		"claim_task":     false,
	}
	for index := range modernTools {
		mName := textField(modernTools[index], "name")
		lName := textField(legacyTools[index], "name")
		if mName != lName {
			t.Fatalf("tool[%d] name mismatch: modern=%q legacy=%q", index, mName, lName)
		}
		if _, isKB := kbTools[mName]; isKB {
			kbTools[mName] = true
			if modernTools[index].Compact() != legacyTools[index].Compact() {
				t.Errorf("KB tool %s differs across eras", mName)
			}
		}
	}
	for name, seen := range kbTools {
		if !seen {
			t.Errorf("KB tool %s missing from tools/list", name)
		}
	}
}
