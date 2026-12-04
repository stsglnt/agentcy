package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// conceptLine returns a write_concept request line: a valid request with the members of
// changes set, and the members whose value in changes is nil removed.
func conceptLine(t *testing.T, changes map[string]any) []byte {
	t.Helper()
	request := map[string]any{
		"action": "write_concept", "workspace": strings.Repeat("a", 64), "token": "token",
		"path": "decisions/retry", "type": "Decision", "title": "Retry only idempotent jobs",
		"body": "Fail fast.[^m1]", "sources": []any{map[string]any{"id": "m1", "message": 1}},
	}
	for key, value := range changes {
		if value == nil {
			delete(request, key)
			continue
		}
		request[key] = value
	}
	line, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestWriteConceptDecodesDefaultsAndFileSources(t *testing.T) {
	decoded, err := DecodeRequest(conceptLine(t, map[string]any{
		"title": "  Padded  ", "tags": []any{" worker "}, "description": "One line.",
		"sources": []any{
			map[string]any{"id": "m1", "message": 1},
			map[string]any{"id": "retry-go", "resource": "internal/worker/retry.go#L40", "excerpt": "if !ok {", "commit": "abc1234"},
			map[string]any{"id": "spec", "resource": "https://example.com/spec"},
		},
	}))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	request := decoded.(*WriteConcept)
	if request.Status != "draft" || request.Title != "Padded" || request.Tags[0] != "worker" || len(request.Sources) != 3 {
		t.Errorf("decoded = %+v", request)
	}
	if *request.Sources[1].Commit != "abc1234" || request.Sources[1].Message != nil {
		t.Errorf("file source = %+v", request.Sources[1])
	}
}

// TestWriteConceptRejectsEachBrokenRule has one case per validation rule. want is a part
// of the error that names the field or the rule.
func TestWriteConceptRejectsEachBrokenRule(t *testing.T) {
	source := func(members map[string]any) map[string]any {
		entry := map[string]any{"id": "s"}
		for key, value := range members {
			entry[key] = value
		}
		return entry
	}
	manySources := make([]any, MaxConceptSources+1)
	for index := range manySources {
		manySources[index] = source(map[string]any{"id": "s" + strings.Repeat("x", index%30) + string(rune('a'+index%26)), "message": 1})
	}
	manyTags := make([]any, MaxConceptTags+1)
	for index := range manyTags {
		manyTags[index] = "tag"
	}
	cases := []struct {
		name    string
		changes map[string]any
		want    string
	}{
		{"path uppercase", map[string]any{"path": "Decisions/retry"}, "path\n  Value error, Path must be lowercase"},
		{"path empty segment", map[string]any{"path": "decisions//retry"}, "Path must be lowercase"},
		{"path five segments", map[string]any{"path": "a/b/c/d/e"}, "at most 4 segments"},
		{"path too long", map[string]any{"path": strings.Repeat("a", 201)}, "at most 200 characters"},
		{"path ends with index", map[string]any{"path": "decisions/index"}, `must not end with "index"`},
		{"path ends with log", map[string]any{"path": "log"}, `must not end with "log"`},
		{"path ends with conversation", map[string]any{"path": "a/conversation"}, `must not end with "conversation"`},
		{"path starts with tasks", map[string]any{"path": "tasks/t-1"}, `must not start with "tasks"`},
		{"path starts with findings", map[string]any{"path": "findings/x"}, `must not start with "findings"`},
		{"path starts with references", map[string]any{"path": "references/transcript"}, `must not start with "references"`},
		{"path missing", map[string]any{"path": nil}, "path\n  Field required"},
		{"type too long", map[string]any{"type": strings.Repeat("t", 81)}, "type\n  String should have at most 80 characters"},
		{"type two lines", map[string]any{"type": "Deci\nsion"}, "type\n  Value error, Text must be one line"},
		{"title too long", map[string]any{"title": strings.Repeat("t", 201)}, "title\n  String should have at most 200"},
		{"title blank", map[string]any{"title": "   "}, "title\n  String should have at least 1"},
		{"description too long", map[string]any{"description": strings.Repeat("d", 301)}, "description\n  String should have at most 300"},
		{"body too large", map[string]any{"body": strings.Repeat("b", MaxConceptBodyBytes+1)}, "body\n  Value error, Body must have at most 65536 bytes"},
		{"body empty", map[string]any{"body": " \n "}, "body\n  String should have at least 1"},
		{"body control character", map[string]any{"body": "a\x00b"}, "body\n  Value error, Body must not contain control"},
		{"too many tags", map[string]any{"tags": manyTags}, "tags\n  List should have at most 20 items"},
		{"tag too long", map[string]any{"tags": []any{strings.Repeat("g", 41)}}, "tags.0\n  String should have at most 40"},
		{"tag not a string", map[string]any{"tags": []any{1}}, "tags.0\n  Input should be a valid string"},
		{"tags not a list", map[string]any{"tags": "worker"}, "tags\n  Input should be a valid list"},
		{"status unknown", map[string]any{"status": "final"}, "status\n  Input should be 'draft', 'stable' or 'deprecated'"},
		{"superseded_by without deprecated", map[string]any{"superseded_by": "decisions/new"}, "superseded_by requires status 'deprecated'"},
		{"superseded_by invalid path", map[string]any{"status": "deprecated", "superseded_by": "../x"}, "superseded_by\n  Value error, Path must be lowercase"},
		{"sources missing", map[string]any{"sources": nil}, "sources\n  Field required"},
		{"sources empty", map[string]any{"sources": []any{}}, "sources\n  List should have at least 1 item"},
		{"too many sources", map[string]any{"sources": manySources}, "sources\n  List should have at most 50 items"},
		{"source not an object", map[string]any{"sources": []any{"m1"}}, "sources.0\n  Input should be a valid dictionary"},
		{"source unknown member", map[string]any{"sources": []any{source(map[string]any{"message": 1, "url": "x"})}}, "sources.0.url\n  Extra inputs"},
		{"source id invalid", map[string]any{"sources": []any{source(map[string]any{"id": "M_1", "message": 1})}}, "sources.0.id\n  String should match pattern"},
		{"source id too long", map[string]any{"sources": []any{source(map[string]any{"id": strings.Repeat("s", 41), "message": 1})}}, "sources.0.id"},
		{"source id twice", map[string]any{"sources": []any{source(map[string]any{"message": 1}), source(map[string]any{"message": 2})}}, `source id "s" is used twice`},
		{"source message zero", map[string]any{"sources": []any{source(map[string]any{"message": 0})}}, "sources.0.message\n  Input should be greater than or equal to 1"},
		{"source neither target", map[string]any{"sources": []any{source(nil)}}, "sources.0\n  Value error, A source needs exactly one of message or resource"},
		{"source both targets", map[string]any{"sources": []any{source(map[string]any{"message": 1, "resource": "a.go"})}}, "exactly one of message or resource"},
		{"message source with excerpt", map[string]any{"sources": []any{source(map[string]any{"message": 1, "excerpt": "x"})}}, "Only a resource source can have an excerpt or a commit"},
		{"resource too long", map[string]any{"sources": []any{source(map[string]any{"resource": strings.Repeat("r", 501)})}}, "sources.0.resource\n  String should have at most 500"},
		{"resource parent segment", map[string]any{"sources": []any{source(map[string]any{"resource": "docs/../../etc/passwd"})}}, "must not contain '..'"},
		{"resource absolute path", map[string]any{"sources": []any{source(map[string]any{"resource": "/etc/passwd"})}}, "relative file path or an https URL"},
		{"resource http URL", map[string]any{"sources": []any{source(map[string]any{"resource": "http://example.com"})}}, "relative file path or an https URL"},
		{"resource with space", map[string]any{"sources": []any{source(map[string]any{"resource": "a b.go"})}}, "white space"},
		{"excerpt too long", map[string]any{"sources": []any{source(map[string]any{"resource": "a.go", "excerpt": strings.Repeat("e", 2001)})}}, "sources.0.excerpt\n  String should have at most 2000"},
		{"commit invalid", map[string]any{"sources": []any{source(map[string]any{"resource": "a.go", "commit": "ABC1234"})}}, "sources.0.commit\n  String should match pattern"},
		{"commit too short", map[string]any{"sources": []any{source(map[string]any{"resource": "a.go", "commit": "abc12"})}}, "sources.0.commit"},
	}
	for _, testCase := range cases {
		_, err := DecodeRequest(conceptLine(t, testCase.changes))
		if err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Errorf("%s: error %v, want %q", testCase.name, err, testCase.want)
		}
	}
}

func TestOperatorVerifyConceptChecksThePath(t *testing.T) {
	line := `{"version": 1, "key": "k", "action": "operator_verify_concept", "directory": "/work", "conversation": "0123456789abcdef01234567", "path": "Bad Path", "revision": 1}`
	if _, err := DecodeIncoming([]byte(line)); err == nil {
		t.Error("an invalid path decodes")
	}
}
