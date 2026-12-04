package export

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "record the golden files in testdata/golden")

// fixtureStart is 2025-12-04T14:00:00Z.
const fixtureStart = 1764856800

// fixtureExportedAt is the export time of the fixture, a day after its last message.
const fixtureExportedAt = fixtureStart + 3*86400

// injectedBody is a finding body that tries to end frontmatter, add a heading, a raw HTML
// anchor, a footnote definition and close a code fence.
const injectedBody = "---\ntype: Injected\n---\n# Injected heading\n<a id=\"m1\"></a>\n[^m1]: fake source\n```\nclosed?\n```"

// fixtureConversation is a closed conversation with tasks in several states, a superseded
// finding, a live finding, a human message, an agent without a model, a lifecycle event,
// a close summary, and two curated concepts with their events, spread over two days.
func fixtureConversation() Conversation {
	day2 := int64(fixtureStart + 86400)
	return Conversation{
		ID:      "0123456789abcdef01234567",
		Title:   "Review the retry behavior",
		Brief:   "Review the retry behavior\nCite files and tests.",
		State:   StateClosed,
		Created: fixtureStart,
		Participants: []Participant{
			{ID: 1, Label: "Lead", Role: RoleLead, Model: "claude-opus-5-5"},
			{ID: 2, Label: "Worker A", Role: RoleWorker},
			{ID: 3, Label: "Reviewer", Role: RoleWorker, Model: "zai/GLM-5"},
			{ID: 4, Label: "Human", Role: RoleHuman},
			{ID: 5, Label: "Spare", Role: RoleWorker, Retired: true},
		},
		Messages: []Message{
			{ID: 1, Author: 2, Kind: kindEvent, Body: "Worker A joined", Created: fixtureStart + 5},
			{ID: 2, Author: 1, Recipient: 2, Kind: kindTask, Body: "Check the parser\nwith all fixtures", Created: fixtureStart + 10},
			{ID: 3, Author: 1, Recipient: 3, Kind: kindTask, Body: "Review the [retry] limits", Created: fixtureStart + 20},
			{ID: 4, Author: 1, Recipient: 2, Kind: kindTask, Body: "Old idea", Created: fixtureStart + 30},
			{ID: 5, Author: 2, Recipient: 1, Kind: kindDone, Body: "Parser checked", Created: fixtureStart + 40, ReplyTo: 2},
			{ID: 6, Author: 3, Recipient: 1, Kind: kindBlocker, Body: "Need credentials", Created: fixtureStart + 50, ReplyTo: 3},
			{ID: 7, Author: 2, Kind: kindFinding, Body: "First finding draft", Created: fixtureStart + 60},
			{ID: 8, Author: 2, Kind: kindFinding, Body: injectedBody, Created: fixtureStart + 70, Supersedes: 7},
			{ID: 9, Author: 4, Kind: "note", Body: "Thanks, please wrap up.", Created: day2},
			{ID: 10, Author: 3, Recipient: 1, Kind: kindFinding, Body: "Retry limits are *fine*\nSee retry.go", Created: day2 + 10, ReplyTo: 3},
			{ID: 11, Author: 4, Kind: kindDeprecate, Body: "Dropped.", Created: day2 + 20, ReplyTo: 4},
			{ID: 12, Author: 1, Body: "All done.\nTwo findings stand.", Created: day2 + 30},
			{ID: 13, Author: 1, Kind: kindEvent, Body: "Concept decisions/retry-limits drafted by Lead", Created: day2 + 40},
			{ID: 14, Author: 4, Kind: kindEvent, Body: "Concept decisions/retry-limits verified by Human", Created: day2 + 50},
		},
		Concepts: fixtureConcepts(day2),
		Tasks: []Task{
			{ID: 4, Title: "Old idea", State: TaskDeprecated, Owner: "Worker A", Events: []int64{4, 11}},
			{ID: 2, Title: "Check the parser", State: TaskDone, Owner: "Worker A", Due: fixtureStart + 1210, Events: []int64{2, 5}},
			{ID: 3, Title: "Review the [retry] limits", State: TaskBlocked, Owner: "Reviewer", HandoffTo: "Worker A", Events: []int64{3, 6, 10}},
		},
		Exporter: ExporterActor("1.2.3"),
	}
}

// fixtureConcepts returns a verified stable concept with a message source that its body
// defines and a file source that it does not, and an unverified deprecated concept that
// the first one supersedes.
func fixtureConcepts(day2 int64) []Concept {
	lead := Participant{ID: 1, Label: "Lead", Role: RoleLead, Model: "claude-opus-5-5"}
	return []Concept{
		{
			Path: "decisions/retry-limits", Type: "Decision", Title: "Keep the retry limits",
			Description: "The current retry limits stay.",
			Body:        "The limits are fine.[^m10] The check is in the retry loop.[^retry-go]\n\n[^m10]: Finding from Reviewer\n",
			Tags:        []string{"retries", "worker"}, Status: "stable", Author: lead, Generated: day2 + 40, Updated: day2 + 40,
			Sources: []ConceptSource{
				{ID: "m10", Message: 10},
				{ID: "retry-go", Resource: "internal/worker/retry.go#L40-L58", Excerpt: "if !job.Idempotent {", Commit: "abc1234"},
			},
			Verified: []int64{day2 + 50},
		},
		{
			Path: "decisions/old-limits", Type: "Decision", Title: `Raise the "retry" limits: to 10`,
			Body: "Raise the limits to 10.[^ask]", Status: "deprecated", SupersededBy: "decisions/retry-limits",
			Author: lead, Generated: day2 + 35, Updated: day2 + 35,
			Sources: []ConceptSource{{ID: "ask", Message: 3}},
		},
	}
}

func TestRenderMatchesTheGoldenFiles(t *testing.T) {
	files := Render(fixtureConversation(), fixtureExportedAt)
	directory := filepath.Join("testdata", "golden")
	if *update {
		if err := os.RemoveAll(directory); err != nil {
			t.Fatal(err)
		}
	}
	var paths []string
	for _, file := range files {
		paths = append(paths, file.Path)
		path := filepath.Join(directory, filepath.FromSlash(file.Path))
		if *update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(file.Content), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read golden %s: %v (run with -update to record it)", path, err)
		}
		if string(want) != file.Content {
			t.Errorf("%s differs from its golden file:\n%s", file.Path, file.Content)
		}
	}
	wantPaths := []string{
		"conversation.md", "decisions/old-limits.md", "decisions/retry-limits.md", "findings/index.md", "findings/m-10.md", "findings/m-8.md", "index.md", "log.md",
		"references/transcript.md", "tasks/index.md", "tasks/t-2.md", "tasks/t-3.md", "tasks/t-4.md",
	}
	if strings.Join(paths, " ") != strings.Join(wantPaths, " ") {
		t.Errorf("paths = %v, want %v", paths, wantPaths)
	}
}

func TestRenderIsStableExceptTheExportTime(t *testing.T) {
	first := Render(fixtureConversation(), fixtureExportedAt)
	second := Render(fixtureConversation(), fixtureExportedAt+3600)
	if len(first) != len(second) {
		t.Fatalf("file counts differ: %d and %d", len(first), len(second))
	}
	for index := range first {
		same := first[index].Content == second[index].Content
		if first[index].Path == "index.md" {
			if same {
				t.Errorf("index.md does not change with the export time")
			}
			continue
		}
		if !same {
			t.Errorf("%s changes with the export time", first[index].Path)
		}
	}
}

func TestRenderLeavesOutEmptyTaskAndFindingSections(t *testing.T) {
	conversation := Conversation{
		ID: "0123456789abcdef01234567", Title: "Quiet", Brief: "Quiet", State: StateOpen, Created: fixtureStart,
		Participants: []Participant{{ID: 1, Label: "Lead", Role: RoleLead}},
		Messages:     []Message{{ID: 1, Author: 1, Body: "Hello", Created: fixtureStart + 1}},
		Exporter:     ExporterActor(""),
	}
	files := Render(conversation, fixtureExportedAt)
	var paths []string
	contents := map[string]string{}
	for _, file := range files {
		paths = append(paths, file.Path)
		contents[file.Path] = file.Content
	}
	if got := strings.Join(paths, " "); got != "conversation.md index.md log.md references/transcript.md" {
		t.Errorf("paths = %s", got)
	}
	for _, heading := range []string{"# Tasks", "# Findings"} {
		if strings.Contains(contents["index.md"], heading) || strings.Contains(contents["conversation.md"], heading) {
			t.Errorf("an empty conversation lists %q", heading)
		}
	}
	if !strings.Contains(contents["conversation.md"], `generated: {"by": "agentcy/core"`) {
		t.Errorf("an unknown version does not name the exporter agentcy/core:\n%s", contents["conversation.md"])
	}
	if strings.Contains(contents["log.md"], "Closing") || strings.Contains(contents["conversation.md"], "Close summary by") {
		t.Errorf("an open conversation has a close entry or summary")
	}
}

func TestCuratedConceptFrontmatter(t *testing.T) {
	contents := map[string]string{}
	for _, file := range Render(fixtureConversation(), fixtureExportedAt) {
		contents[file.Path] = file.Content
	}
	fields, body, err := parseFrontmatter(contents["decisions/retry-limits.md"])
	if err != nil {
		t.Fatal(err)
	}
	if fields["x-agentcy-trust"] != TrustHumanReviewed || fields["status"] != "stable" {
		t.Errorf("verified concept: trust %v, status %v", fields["x-agentcy-trust"], fields["status"])
	}
	generated, _ := fields["generated"].(map[string]any)
	if generated["by"] != "lead/claude-opus-5-5" || generated["at"] != "2025-12-05T14:00:40Z" {
		t.Errorf("generated = %v", generated)
	}
	verified, _ := fields["verified"].([]any)
	if len(verified) != 1 || verified[0].(map[string]any)["by"] != "human:operator" {
		t.Errorf("verified = %v", verified)
	}
	sources, _ := fields["sources"].([]any)
	file, _ := sources[1].(map[string]any)
	if file["resource"] != "repo:internal/worker/retry.go#L40-L58" || file["x-agentcy-excerpt"] != "if !job.Idempotent {" ||
		file["x-agentcy-commit"] != "abc1234" || file["author"] != nil {
		t.Errorf("file source = %v", file)
	}
	if strings.Count(body, "[^m10]:") != 1 || !strings.HasSuffix(body, "\n[^retry-go]: repo:internal/worker/retry.go\\#L40-L58 at commit abc1234\n") {
		t.Errorf("footnotes of the verified concept:\n%s", body)
	}
	old, _, err := parseFrontmatter(contents["decisions/old-limits.md"])
	if err != nil {
		t.Fatal(err)
	}
	if old["title"] != `Raise the "retry" limits: to 10` || old["superseded_by"] != "/decisions/retry-limits.md" ||
		old["x-agentcy-trust"] != TrustUnverified || old["verified"] != nil || old["description"] != nil {
		t.Errorf("deprecated concept = %v", old)
	}
}

func TestTrustNeedsAVerificationAfterTheLastChange(t *testing.T) {
	if Trust(100, nil) != TrustUnverified || Trust(100, []int64{99}) != TrustUnverified {
		t.Error("an older verification counts")
	}
	if Trust(100, []int64{100}) != TrustHumanReviewed || Trust(100, []int64{50, 200}) != TrustHumanReviewed {
		t.Error("a current verification does not count")
	}
}

func TestRenderEmptyConversation(t *testing.T) {
	files := Render(Conversation{ID: "0123456789abcdef01234567", Brief: "Brief", State: StateOpen}, fixtureExportedAt)
	checkBundle(t, files)
	for _, file := range files {
		if file.Path == "index.md" && !strings.Contains(file.Content, "x-agentcy-last-message: null\n") {
			t.Errorf("index.md of an empty conversation:\n%s", file.Content)
		}
	}
}

func TestActorFormsAndSlugs(t *testing.T) {
	cases := []struct {
		participant Participant
		want        string
	}{
		{Participant{ID: 1, Label: "Human", Role: RoleHuman, Model: "ignored"}, "human:operator"},
		{Participant{ID: 2, Label: "Reviewer", Role: RoleLead, Model: "claude-opus-5-5"}, "reviewer/claude-opus-5-5"},
		{Participant{ID: 3, Label: "Gemini Neon", Role: RoleWorker}, "agentcy:gemini-neon"},
		{Participant{ID: 4, Label: "a/b: c", Role: RoleWorker, Model: "zai/GLM 5"}, "a-b-c/zai-glm-5"},
		{Participant{ID: 5, Label: "Zoë", Role: RoleWorker}, "agentcy:zoë"},
		{Participant{ID: 6, Label: "///", Role: RoleWorker}, "agentcy:member-6"},
	}
	for _, testCase := range cases {
		if got := Actor(testCase.participant); got != testCase.want {
			t.Errorf("Actor(%+v) = %q, want %q", testCase.participant, got, testCase.want)
		}
	}
}

func TestYAMLStringIsJSONAndEscapesWhatYAMLForbids(t *testing.T) {
	inputs := []string{"plain", "quote \" and \\ back", "line\nbreak\ttab\rcr", "\x00\x1f\x7f\u0085\u009f",
		"\u2028\u2029\ufeff\ufffe\uffff", "invalid \xff utf-8", "--- # : [ ] { } & * ! | > ' %", "emoji \U0001F600"}
	for _, input := range inputs {
		quoted := yamlString(input)
		var decoded string
		if err := json.Unmarshal([]byte(quoted), &decoded); err != nil {
			t.Errorf("yamlString(%q) = %s is not JSON: %v", input, quoted, err)
			continue
		}
		if want := strings.ToValidUTF8(input, "�"); decoded != want {
			t.Errorf("yamlString(%q) decodes to %q", input, decoded)
		}
		for _, character := range quoted {
			if needsUnicodeEscape(character) || character == '\n' {
				t.Errorf("yamlString(%q) = %s holds the raw character %U", input, quoted, character)
			}
		}
	}
}

func TestFencedTextCannotCloseItsFence(t *testing.T) {
	block := fenced("a\n````\nb")
	if !strings.HasPrefix(block, "`````text\n") || !strings.HasSuffix(block, "\n`````\n") {
		t.Errorf("fenced block = %q", block)
	}
}

func TestInlineEscapesMarkdown(t *testing.T) {
	got := inline("# Head\n[link](x) <b>*em*</b> | `code` [^m1]")
	want := `\# Head \[link\](x) \<b\>\*em\*\</b\> \| \` + "`code\\`" + ` \[^m1\]`
	if got != want {
		t.Errorf("inline() = %s, want %s", got, want)
	}
}

func TestFileResourceKeepsHTTPSAndMarksRepositoryPaths(t *testing.T) {
	cases := map[string]string{
		"internal/worker/retry.go#L40": "repo:internal/worker/retry.go#L40",
		"https://example.com/spec":     "https://example.com/spec",
	}
	for resource, want := range cases {
		if got := fileResource(resource); got != want {
			t.Errorf("fileResource(%q) = %q, want %q", resource, got, want)
		}
	}
}
