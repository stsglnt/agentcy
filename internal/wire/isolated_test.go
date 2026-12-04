package wire

import (
	"strings"
	"testing"
)

const testIsolatedWorkspace = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestAdditiveFieldsOnExistingRequests(t *testing.T) {
	// Create.Isolated defaults to false and is omitted when false.
	rawDefaultCreate := `{"workspace":"` + testIsolatedWorkspace + `","action":"create","brief":"Work","initiator":"Lead","invitees":["W"]}`
	req, err := DecodeRequest([]byte(rawDefaultCreate))
	if err != nil {
		t.Fatalf("decode default create: %v", err)
	}
	create := req.(*Create)
	if create.Isolated {
		t.Fatalf("expected default Isolated=false")
	}
	if encoded := Encode(create).Compact(); strings.Contains(encoded, `"isolated"`) {
		t.Fatalf("default create should omit isolated, got %s", encoded)
	}

	// Create.Isolated=true decodes, encodes, and round-trips.
	rawIsolatedCreate := `{"workspace":"` + testIsolatedWorkspace + `","action":"create","brief":"Work","initiator":"Lead","invitees":["W"],"isolated":true}`
	req, err = DecodeRequest([]byte(rawIsolatedCreate))
	if err != nil {
		t.Fatalf("decode isolated create: %v", err)
	}
	create = req.(*Create)
	if !create.Isolated {
		t.Fatalf("expected Isolated=true")
	}
	encoded := Encode(create).Compact()
	if !strings.Contains(encoded, `"isolated":true`) {
		t.Fatalf("expected isolated:true in %s", encoded)
	}
	if _, err := DecodeRequest([]byte(encoded)); err != nil {
		t.Fatalf("round-trip isolated create: %v", err)
	}

	// OperatorCreate.Isolated defaults to false (omitted) and accepts true.
	rawOpCreate := `{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_create","brief":"Work","lead":"Lead","invitees":["W"],"isolated":true}`
	incoming, err := DecodeIncoming([]byte(rawOpCreate))
	if err != nil {
		t.Fatalf("decode operator_create isolated: %v", err)
	}
	opCreate := incoming.Operator.(*OperatorCreate)
	if !opCreate.Isolated {
		t.Fatalf("expected OperatorCreate.Isolated=true")
	}
	if encodedOp := Encode(opCreate).Compact(); !strings.Contains(encodedOp, `"isolated":true`) {
		t.Fatalf("expected isolated:true in %s", encodedOp)
	}

	// Post.Supersedes: omitted/null -> nil (omitted), >= 1 -> round-trips, 0/-1/string rejected.
	rawPoolTask := `{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s1","body":"Do work","kind":"task","due_minutes":30}`
	req, err = DecodeRequest([]byte(rawPoolTask))
	if err != nil {
		t.Fatalf("decode unassigned pool task: %v", err)
	}
	post := req.(*Post)
	if post.To != nil || post.Supersedes != nil {
		t.Fatalf("unexpected post fields: %+v", post)
	}
	if encodedPost := Encode(post).Compact(); strings.Contains(encodedPost, `"supersedes"`) {
		t.Fatalf("absent supersedes should be omitted, got %s", encodedPost)
	}

	rawSupersede := `{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s2","body":"Updated","supersedes":7}`
	req, err = DecodeRequest([]byte(rawSupersede))
	if err != nil {
		t.Fatalf("decode post supersedes: %v", err)
	}
	post = req.(*Post)
	if post.Supersedes == nil || *post.Supersedes != 7 {
		t.Fatalf("got supersedes=%v, want 7", post.Supersedes)
	}
	encodedPost := Encode(post).Compact()
	if !strings.Contains(encodedPost, `"supersedes":7`) {
		t.Fatalf("expected supersedes:7 in %s", encodedPost)
	}
	if _, err := DecodeRequest([]byte(encodedPost)); err != nil {
		t.Fatalf("round-trip post supersedes: %v", err)
	}

	// Null supersedes is accepted as absent.
	rawNullSupersede := `{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s3","body":"Hi","supersedes":null}`
	req, err = DecodeRequest([]byte(rawNullSupersede))
	if err != nil || req.(*Post).Supersedes != nil {
		t.Fatalf("null supersedes: req=%+v err=%v", req, err)
	}

	for _, bad := range []string{
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":0}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":-3}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":"7"}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":7.0}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("expected error for %s", bad)
		}
	}
}

func TestClaimTaskDecodeAndValidation(t *testing.T) {
	// ClaimTask without task_id, with task_id, and invalid inputs.
	claimAny := `{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1"}`
	req, err := DecodeRequest([]byte(claimAny))
	if err != nil {
		t.Fatalf("decode claim_task: %v", err)
	}
	if claim := req.(*ClaimTask); claim.TaskID != nil || claim.SubmissionID != "claim-1" {
		t.Fatalf("unexpected claim: %+v", claim)
	}
	if enc := Encode(req).Compact(); strings.Contains(enc, `"task_id"`) {
		t.Fatalf("expected task_id omitted when absent, got %s", enc)
	}

	claimSpecific := `{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":9}`
	req, err = DecodeRequest([]byte(claimSpecific))
	if err != nil || req.(*ClaimTask).TaskID == nil || *req.(*ClaimTask).TaskID != 9 {
		t.Fatalf("decode specific claim_task: req=%+v err=%v", req, err)
	}
	if _, err := DecodeRequest([]byte(Encode(req).Compact())); err != nil {
		t.Fatalf("round-trip specific claim_task: %v", err)
	}
	for _, bad := range []string{
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task"}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":""}`,
		`{"workspace":"` + testIsolatedWorkspace + `","action":"claim_task","submission_id":"claim-1"}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":0}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":-2}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":"9"}`,
		`{"workspace":"` + testIsolatedWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","extra":true}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("claim_task should reject %s", bad)
		}
	}
}

// report_usage accepts the cache and session fields, and a request without them encodes as before.
func TestReportUsageAdditiveFields(t *testing.T) {
	prefix := `{"workspace":"` + testIsolatedWorkspace + `","action":"report_usage","token":"tok","input_tokens":1,"output_tokens":2`
	request, err := DecodeRequest([]byte(prefix + `,"cache_read_tokens":30,"cache_creation_tokens":4,"session":"s-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	usage := request.(*ReportUsage)
	if usage.CacheReadTokens != 30 || usage.CacheCreationTokens != 4 || usage.Session == nil || *usage.Session != "s-1" {
		t.Fatalf("unexpected request: %+v", usage)
	}
	request, err = DecodeRequest([]byte(prefix + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if encoded := Encode(request).Compact(); strings.Contains(encoded, "cache_") || strings.Contains(encoded, "session") {
		t.Fatalf("old request should encode without the new fields, got %s", encoded)
	}
	for _, bad := range []string{`,"session":""`, `,"session":"a b"`, `,"cache_read_tokens":-1`, `,"cache_creation_tokens":1000000001`} {
		if _, err := DecodeRequest([]byte(prefix + bad + `}`)); err == nil {
			t.Fatalf("expected %s to be rejected", bad)
		}
	}
}

// report_usage accepts the context fill and window as bounded counts, and a request
// without them encodes as before.
func TestReportUsageContextFields(t *testing.T) {
	prefix := `{"workspace":"` + testIsolatedWorkspace + `","action":"report_usage","token":"tok","input_tokens":1,"output_tokens":2`
	request, err := DecodeRequest([]byte(prefix + `,"context_tokens":120000,"context_window":1000000000}`))
	if err != nil {
		t.Fatal(err)
	}
	usage := request.(*ReportUsage)
	if usage.ContextTokens != 120000 || usage.ContextWindow != MaxTokenCount {
		t.Fatalf("unexpected request: %+v", usage)
	}
	request, err = DecodeRequest([]byte(prefix + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if encoded := Encode(request).Compact(); strings.Contains(encoded, "context_") {
		t.Fatalf("old request should encode without the context fields, got %s", encoded)
	}
	for _, bad := range []string{`,"context_tokens":-1`, `,"context_tokens":1000000001`, `,"context_window":-5`,
		`,"context_window":1000000001`, `,"context_tokens":"5"`, `,"context_tokens":1.5`} {
		if _, err := DecodeRequest([]byte(prefix + bad + `}`)); err == nil {
			t.Errorf("expected %s to be rejected", bad)
		}
	}
}

// The report_usage window fields are optional, bounded, and left out of the encoding while unset.
func TestReportUsageWindowFields(t *testing.T) {
	prefix := `{"workspace":"` + testIsolatedWorkspace + `","action":"report_usage","token":"tok","input_tokens":1,"output_tokens":2`
	request, err := DecodeRequest([]byte(prefix + `,"five_hour_used_percent":85,"five_hour_resets_at":1800003600,"weekly_used_percent":100}`))
	if err != nil {
		t.Fatal(err)
	}
	usage := request.(*ReportUsage)
	if *usage.FiveHourUsedPercent != 85 || *usage.FiveHourResetsAt != 1800003600 || *usage.WeeklyUsedPercent != 100 || usage.WeeklyResetsAt != nil {
		t.Fatalf("unexpected request: %+v", usage)
	}
	for _, bad := range []string{`,"five_hour_used_percent":101`, `,"weekly_used_percent":-1`, `,"weekly_resets_at":-1`, `,"five_hour_resets_at":1.5`} {
		if _, err := DecodeRequest([]byte(prefix + bad + `}`)); err == nil {
			t.Errorf("expected %s to be rejected", bad)
		}
	}
	request, err = DecodeRequest([]byte(prefix + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if encoded := Encode(request).Compact(); strings.Contains(encoded, "percent") || strings.Contains(encoded, "resets") {
		t.Errorf("a request without windows encodes them: %s", encoded)
	}
}
