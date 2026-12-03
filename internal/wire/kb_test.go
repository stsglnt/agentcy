package wire

import (
	"errors"
	"strings"
	"testing"
)

const testKBWorkspace = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestAdditiveFieldsOnExistingRequests(t *testing.T) {
	// Create.Isolated defaults to false and is omitted when false.
	rawDefaultCreate := `{"workspace":"` + testKBWorkspace + `","action":"create","brief":"Work","initiator":"Lead","invitees":["W"]}`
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
	rawIsolatedCreate := `{"workspace":"` + testKBWorkspace + `","action":"create","brief":"Work","initiator":"Lead","invitees":["W"],"isolated":true}`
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
	rawPoolTask := `{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s1","body":"Do work","kind":"task","due_minutes":30}`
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

	rawSupersede := `{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s2","body":"Updated","supersedes":7}`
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
	rawNullSupersede := `{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s3","body":"Hi","supersedes":null}`
	req, err = DecodeRequest([]byte(rawNullSupersede))
	if err != nil || req.(*Post).Supersedes != nil {
		t.Fatalf("null supersedes: req=%+v err=%v", req, err)
	}

	for _, bad := range []string{
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":0}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":-3}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":"7"}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"post","submission_id":"s","body":"Hi","supersedes":7.0}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("expected error for %s", bad)
		}
	}
}

func TestRecordFindingDecodeAndValidation(t *testing.T) {
	validMinimal := `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"sub-1","scope":"  auth/jwt  ","claim":"  Tokens expire in 15m.\nDetails.  ","evidence":[{"path":"internal/auth.go","start_line":10,"end_line":12,"excerpt":"\treturn ttl"}]}`
	req, err := DecodeRequest([]byte(validMinimal))
	if err != nil {
		t.Fatalf("decode minimal record_finding: %v", err)
	}
	finding := req.(*RecordFinding)
	if finding.Kind != "fact" || finding.ProposeMarkdown {
		t.Fatalf("unexpected defaults: kind=%q propose=%v", finding.Kind, finding.ProposeMarkdown)
	}
	if finding.Scope != "auth/jwt" {
		t.Fatalf("scope not stripped: %q", finding.Scope)
	}
	if finding.Claim != "Tokens expire in 15m.\nDetails." {
		t.Fatalf("claim not normalized: %q", finding.Claim)
	}
	// Leading tab indentation in excerpt must be preserved for exact line matching.
	if finding.Evidence[0].Excerpt != "\treturn ttl" {
		t.Fatalf("excerpt indentation altered: %q", finding.Evidence[0].Excerpt)
	}
	encoded := Encode(finding).Compact()
	if _, err := DecodeRequest([]byte(encoded)); err != nil {
		t.Fatalf("round-trip minimal record_finding: %v", err)
	}

	validFull := `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","token":"tok-1","submission_id":"sub-2","repo":"repo-api","group":"platform","scope":"http/v2","kind":"contract","claim":"POST /v2/orders requires Idempotency-Key","evidence":[{"path":"api/orders.go","start_line":42,"end_line":42,"excerpt":"const HeaderKey = \"Idempotency-Key\"","commit":"abc1234"}],"propose_markdown":true,"supersedes":"c_old1","contradicts":"c_other2","resolves_gap":"g_gap3"}`
	incoming, err := DecodeIncoming([]byte(validFull))
	if err != nil || incoming.Member == nil {
		t.Fatalf("decode full record_finding: incoming=%+v err=%v", incoming, err)
	}
	full := incoming.Member.(*RecordFinding)
	if full.Kind != "contract" || !full.ProposeMarkdown || *full.ResolvesGap != "g_gap3" || *full.Evidence[0].Commit != "abc1234" {
		t.Fatalf("unexpected full record_finding: %+v", full)
	}
	if roundTrip := Encode(full).Compact(); roundTrip == "" {
		t.Fatal("empty encode")
	} else if _, err := DecodeRequest([]byte(roundTrip)); err != nil {
		t.Fatalf("round-trip full record_finding: %v", err)
	}

	tooManyEvidence := strings.Repeat(`{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"},`, 9)
	tooManyEvidence = "[" + strings.TrimSuffix(tooManyEvidence, ",") + "]"
	base := func(override string) string {
		return `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]` + override + `}`
	}
	invalid := []struct {
		name string
		raw  string
	}{
		{"relative directory", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"directory with NUL", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/\u0000api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"missing submission_id", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"empty scope", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"   ","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"scope too long", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"` + strings.Repeat("a", 201) + `","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"scope control char", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"a\nb","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"bad kind", base(`,"kind":"rumor"`)},
		{"claim too long", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"` + strings.Repeat("c", 1001) + `","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"claim control char", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"bad\u0007text","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"empty evidence", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[]}`},
		{"too many evidence", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":` + tooManyEvidence + `}`},
		{"start_line zero", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":0,"end_line":1,"excerpt":"x"}]}`},
		{"end_line < start_line", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":5,"end_line":4,"excerpt":"x"}]}`},
		{"evidence path NUL", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a\u0000.go","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"evidence path too long", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"` + strings.Repeat("p", 501) + `","start_line":1,"end_line":1,"excerpt":"x"}]}`},
		{"evidence unknown field", `{"workspace":"` + testKBWorkspace + `","action":"record_finding","directory":"/work/api","submission_id":"s","scope":"auth","claim":"fact","evidence":[{"path":"a.go","start_line":1,"end_line":1,"excerpt":"x","extra":1}]}`},
		{"bad supersedes id", base(`,"supersedes":"has space"`)},
		{"supersedes too long", base(`,"supersedes":"` + strings.Repeat("x", 65) + `"`)},
		{"unknown top field", base(`,"unknown":true`)},
	}
	for _, tc := range invalid {
		if _, err := DecodeRequest([]byte(tc.raw)); err == nil {
			t.Errorf("%s: expected rejection", tc.name)
		}
	}
}

func TestSearchKBRequestKBAndClaimTask(t *testing.T) {
	// SearchKB minimal + full + invalid.
	searchMin := `{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"  retry limit  ","after_seq":null}`
	req, err := DecodeRequest([]byte(searchMin))
	if err != nil {
		t.Fatalf("decode minimal search_kb: %v", err)
	}
	s := req.(*SearchKB)
	if s.Query != "retry limit" || s.AfterSeq != 0 {
		t.Fatalf("unexpected search_kb: %+v", s)
	}
	if _, err := DecodeRequest([]byte(Encode(s).Compact())); err != nil {
		t.Fatalf("round-trip search_kb: %v", err)
	}

	searchFull := `{"workspace":"` + testKBWorkspace + `","action":"search_kb","directory":"/work/web","token":"t","query":"orders","repo":"api","group":"platform","scope":"http","kind":"contract","after_seq":12}`
	req, err = DecodeRequest([]byte(searchFull))
	if err != nil {
		t.Fatalf("decode full search_kb: %v", err)
	}
	if req.(*SearchKB).AfterSeq != 12 || *req.(*SearchKB).Kind != "contract" {
		t.Fatalf("unexpected full search_kb: %+v", req)
	}
	for _, bad := range []string{
		`{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"   "}`,
		`{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"` + strings.Repeat("q", 501) + `"}`,
		`{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"ok","after_seq":-1}`,
		`{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"ok","kind":"invalid"}`,
		`{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"ok","directory":"relative"}`,
		`{"workspace":"` + testKBWorkspace + `","action":"search_kb","query":"ok","extra":1}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("search_kb should reject %s", bad)
		}
	}

	// RequestKB minimal + full + invalid.
	reqKB := `{"workspace":"` + testKBWorkspace + `","action":"request_kb","directory":"/work/web","token":"t","submission_id":"rq-1","target_repo":"repo-api","scope":"auth","question":"What JWT signing algorithm is required?"}`
	req, err = DecodeRequest([]byte(reqKB))
	if err != nil {
		t.Fatalf("decode request_kb: %v", err)
	}
	if _, err := DecodeRequest([]byte(Encode(req).Compact())); err != nil {
		t.Fatalf("round-trip request_kb: %v", err)
	}
	for _, bad := range []string{
		`{"workspace":"` + testKBWorkspace + `","action":"request_kb","submission_id":"rq","target_repo":"","question":"why?"}`,
		`{"workspace":"` + testKBWorkspace + `","action":"request_kb","submission_id":"rq","target_repo":"api","question":"` + strings.Repeat("?", 1001) + `"}`,
		`{"workspace":"` + testKBWorkspace + `","action":"request_kb","target_repo":"api","question":"why?"}`,
		`{"workspace":"` + testKBWorkspace + `","action":"request_kb","submission_id":"rq","target_repo":"api","question":"why?","extra":1}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("request_kb should reject %s", bad)
		}
	}

	// ClaimTask without task_id, with task_id, and invalid inputs.
	claimAny := `{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1"}`
	req, err = DecodeRequest([]byte(claimAny))
	if err != nil {
		t.Fatalf("decode claim_task: %v", err)
	}
	if claim := req.(*ClaimTask); claim.TaskID != nil || claim.SubmissionID != "claim-1" {
		t.Fatalf("unexpected claim: %+v", claim)
	}
	if enc := Encode(req).Compact(); strings.Contains(enc, `"task_id"`) {
		t.Fatalf("expected task_id omitted when absent, got %s", enc)
	}

	claimSpecific := `{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":9}`
	req, err = DecodeRequest([]byte(claimSpecific))
	if err != nil || req.(*ClaimTask).TaskID == nil || *req.(*ClaimTask).TaskID != 9 {
		t.Fatalf("decode specific claim_task: req=%+v err=%v", req, err)
	}
	if _, err := DecodeRequest([]byte(Encode(req).Compact())); err != nil {
		t.Fatalf("round-trip specific claim_task: %v", err)
	}
	for _, bad := range []string{
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task"}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":""}`,
		`{"workspace":"` + testKBWorkspace + `","action":"claim_task","submission_id":"claim-1"}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":0}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":-2}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","task_id":"9"}`,
		`{"workspace":"` + testKBWorkspace + `","token":"tok","action":"claim_task","submission_id":"claim-1","extra":true}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("claim_task should reject %s", bad)
		}
	}
}

func TestOperatorKBRequestsAndCheckOrder(t *testing.T) {
	validPayloads := []struct {
		action string
		raw    string
	}{
		{"operator_kb_list", `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work/api","action":"operator_kb_list"}`},
		{"operator_kb_list", `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work/api","action":"operator_kb_list","group":"platform","tier":"pending_publish","include_stale":true}`},
		{"operator_kb_approve", `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work/api","action":"operator_kb_approve","claim_id":"c_0123abcd","target_path":"docs/auth.md"}`},
		{"operator_kb_reject", `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work/api","action":"operator_kb_reject","claim_id":"c_0123abcd"}`},
		{"operator_repo_group", `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work/api","action":"operator_repo_group","group":"platform-services"}`},
		{"operator_repo_group", `{"version":1,"key":"` + operatorCaseKey + `","directory":"/work/api","action":"operator_repo_group","group":""}`},
	}
	for _, tc := range validPayloads {
		incoming, err := DecodeIncoming([]byte(tc.raw))
		if err != nil {
			t.Fatalf("%s valid payload failed: %v", tc.action, err)
		}
		if incoming.Operator == nil || incoming.Operator.Action() != tc.action || incoming.Operator.OperatorKey() != operatorCaseKey {
			t.Fatalf("%s unexpected decode: %+v", tc.action, incoming)
		}
		encoded := Encode(incoming.Operator).Compact()
		round, err := DecodeIncoming([]byte(encoded))
		if err != nil || Encode(round.Operator).Compact() != encoded {
			t.Fatalf("%s round-trip mismatch: encoded=%s err=%v", tc.action, encoded, err)
		}
	}

	// Verify exact 4-step operator check order across all 4 KB operator actions.
	actions := []string{"operator_kb_list", "operator_kb_approve", "operator_kb_reject", "operator_repo_group"}
	for _, action := range actions {
		// Step 2: missing/empty/overlong key returns ErrOperatorKeyRejected EVEN when other fields are invalid.
		for _, badKey := range []string{
			`{"version":99,"directory":"relative","action":"` + action + `","extra":1}`,
			`{"version":99,"key":"","directory":"relative","action":"` + action + `"}`,
			`{"version":99,"key":123,"directory":"relative","action":"` + action + `"}`,
			`{"version":99,"key":"` + strings.Repeat("k", 129) + `","directory":"relative","action":"` + action + `"}`,
		} {
			_, err := DecodeIncoming([]byte(badKey))
			if !errors.Is(err, ErrOperatorKeyRejected) {
				t.Errorf("%s step 2 (%s): got %v, want ErrOperatorKeyRejected", action, badKey, err)
			}
		}

		// Step 3: well-formed (even wrong) key with bad version or unknown field returns InvalidArguments, NOT ErrOperatorKeyRejected.
		badArg := `{"version":2,"key":"wrong-but-well-formed","directory":"/repo","action":"` + action + `","extra":1}`
		_, err := DecodeIncoming([]byte(badArg))
		if err == nil || errors.Is(err, ErrOperatorKeyRejected) {
			t.Errorf("%s step 3: got %v, want non-key validation error", action, err)
		}
	}

	// Field-specific rejections for operator KB actions.
	badFields := []string{
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_kb_list","tier":"unknown"}`,
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_kb_approve","claim_id":""}`,
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_kb_approve","claim_id":"c_1","target_path":"bad\u0000path"}`,
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_kb_reject","claim_id":"has space"}`,
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_repo_group","group":"` + strings.Repeat("g", 81) + `"}`,
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_repo_group","group":"bad\nname"}`,
		`{"version":1,"key":"` + operatorCaseKey + `","directory":"/repo","action":"operator_repo_group"}`,
	}
	for _, raw := range badFields {
		_, err := DecodeIncoming([]byte(raw))
		if err == nil || errors.Is(err, ErrOperatorKeyRejected) {
			t.Errorf("expected argument rejection for %s, got %v", raw, err)
		}
	}
}

// The shared text and name rules name the field that broke them.
func TestNormalizersNameTheirField(t *testing.T) {
	cases := []struct {
		name string
		got  func() *FieldError
		want string
	}{
		{"body", func() *FieldError { _, err := NormalizeBody("a\u0007b"); return err }, "Value error, Body must not contain control characters"},
		{"claim", func() *FieldError { _, err := normalizeText("a\u0007b", MaxClaimLength, "Claim"); return err }, "Value error, Claim must not contain control characters"},
		{"label", func() *FieldError { _, err := NormalizeLabel("a​b"); return err }, "Value error, Name must not contain control or format characters"},
		{"label NFKC", func() *FieldError { _, err := NormalizeLabel("Ａ"); return err }, "Value error, Name must be in Unicode NFKC normal form"},
		{"group", func() *FieldError { _, err := NormalizeRepoGroup("a​b", false); return err }, "Value error, Group must not contain control or format characters"},
		{"group NFKC", func() *FieldError { _, err := NormalizeRepoGroup("Ａ", false); return err }, "Value error, Group must be in Unicode NFKC normal form"},
	}
	for _, tc := range cases {
		err := tc.got()
		if err == nil || err.Message != tc.want {
			t.Errorf("%s: got %+v, want %q", tc.name, err, tc.want)
		}
	}
	if group, err := NormalizeRepoGroup("  ", true); err != nil || group != "" {
		t.Errorf("clearable empty group: %q %+v", group, err)
	}
	if _, err := NormalizeRepoGroup(strings.Repeat("g", MaxRepoGroupLength+1), false); err == nil {
		t.Error("group over the limit was accepted")
	}
}
