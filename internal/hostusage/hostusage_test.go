package hostusage

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const fixtureSession = "11111111-2222-3333-4444-555555555555"

// sessionNamePattern is the pattern that report_usage accepts for a session name.
var sessionNamePattern = regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,128}$`)

func claudeEnviron(session string) []string {
	return []string{"CLAUDE_CONFIG_DIR=testdata/claude", "CLAUDE_CODE_SESSION_ID=" + session}
}

// The Claude reader counts each own response once and skips copied history.
func TestClaudeReaderSumsOwnResponsesOnce(t *testing.T) {
	reader, found := Detect(claudeEnviron(fixtureSession), nil)
	if !found {
		t.Fatal("the Claude session was not detected")
	}
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 10, Output: 11, CacheRead: 300, CacheCreation: 60, ContextTokens: 15}
	if reading.Counters != want {
		t.Fatalf("got %+v, want %+v", reading.Counters, want)
	}
	if reading.Limits != (Limits{}) {
		t.Fatalf("got windows %+v without a status line file", reading.Limits)
	}
	if reading.Model != "claude-opus-5-5" {
		t.Fatalf("got model %q, want the model of the latest own response", reading.Model)
	}
}

// The Codex reader takes the last running total and moves cached counts out of input.
func TestCodexReaderTakesTheLastTotal(t *testing.T) {
	reader, found := Detect([]string{"CODEX_HOME=testdata/codex"}, map[string]any{"sessionId": fixtureSession})
	if !found {
		t.Fatal("the Codex session was not detected")
	}
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 47337 - 38656 - 100, Output: 10, CacheRead: 38656, CacheCreation: 100}
	if reading.Counters != want {
		t.Fatalf("got %+v, want %+v", reading.Counters, want)
	}
	wantLimits := Limits{
		FiveHour: Window{Known: true, UsedPercent: 83, ResetsAt: 1796800000},
		Weekly:   Window{Known: true, UsedPercent: 21, ResetsAt: 1796888422},
	}
	if reading.Limits != wantLimits {
		t.Fatalf("got windows %+v, want %+v", reading.Limits, wantLimits)
	}
	if reading.Model != "gpt-6" {
		t.Fatalf("got model %q, want the model of the latest turn", reading.Model)
	}
}

// A session key is a valid report_usage session name and does not contain the native ID.
func TestSessionKeysHideTheNativeID(t *testing.T) {
	claude, _ := Detect(claudeEnviron(fixtureSession), nil)
	codex, _ := Detect([]string{"HOME=/home/user"}, map[string]any{"sessionId": fixtureSession})
	for prefix, reader := range map[string]Reader{"claude-": claude, "codex-": codex} {
		key := reader.SessionKey()
		if !strings.HasPrefix(key, prefix) || !sessionNamePattern.MatchString(key) {
			t.Errorf("session key %q is not a valid name with prefix %q", key, prefix)
		}
		if strings.Contains(key, fixtureSession[:8]) {
			t.Errorf("session key %q contains the native ID", key)
		}
	}
	if claude.SessionKey()[len("claude-"):] != codex.SessionKey()[len("codex-"):] {
		t.Error("the same native ID gave two digests")
	}
}

// No reader is returned without a session ID, with an unsafe one, or without a home.
func TestDetectRejectsUnknownHosts(t *testing.T) {
	cases := map[string]struct {
		environ []string
		meta    map[string]any
	}{
		"no host":              {[]string{"HOME=/home/user"}, nil},
		"claude path in id":    {claudeEnviron("../../etc/passwd"), nil},
		"claude pattern in id": {claudeEnviron("11111111-*"), nil},
		"claude without home":  {[]string{"CLAUDE_CODE_SESSION_ID=" + fixtureSession}, nil},
		"codex path in id":     {[]string{"HOME=/home/user"}, map[string]any{"sessionId": "../" + fixtureSession}},
		"codex id not text":    {[]string{"HOME=/home/user"}, map[string]any{"sessionId": 7}},
		"codex without home":   {nil, map[string]any{"sessionId": fixtureSession}},
	}
	for name, test := range cases {
		if _, found := Detect(test.environ, test.meta); found {
			t.Errorf("%s: a reader was returned", name)
		}
	}
}

// A session without a file gives ErrNoSessionFile, whose text has no path.
func TestReadWithoutASessionFile(t *testing.T) {
	missing := "99999999-2222-3333-4444-555555555555"
	claude, _ := Detect(claudeEnviron(missing), nil)
	codex, _ := Detect([]string{"CODEX_HOME=testdata/codex"}, map[string]any{"sessionId": missing})
	for _, reader := range []Reader{claude, codex} {
		if _, err := reader.Read(); !errors.Is(err, ErrNoSessionFile) {
			t.Errorf("got %v, want ErrNoSessionFile", err)
		}
	}
}

// Counts outside the report range are clamped to it.
func TestCountersAreClamped(t *testing.T) {
	got := Counters{Input: -5, Output: 2_000_000_000, CacheRead: 7, CacheCreation: 1_000_000_000}.clamped()
	want := Counters{Input: 0, Output: 1_000_000_000, CacheRead: 7, CacheCreation: 1_000_000_000}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// The Claude context size is the input side of the last own response, so it drops after a
// compaction, and subagent, forked and resumed lines do not change it.
func TestClaudeContextTokensFollowTheLatestOwnResponse(t *testing.T) {
	reader, _ := Detect(claudeEnviron("aaaaaaaa-1111-2222-3333-444444444444"), nil)
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	counters := reading.Counters
	if counters.ContextTokens != 3+0+40 || counters.ContextWindow != 0 {
		t.Fatalf("got context %d window %d, want 43 and 0", counters.ContextTokens, counters.ContextWindow)
	}
	// The subagent turn still counts toward the cumulative usage.
	if counters.Input != 1+2+3+9 {
		t.Fatalf("got input %d, want 15", counters.Input)
	}
}

// A session with only subagent lines reports no context size.
func TestClaudeContextTokensSkipSidechainLines(t *testing.T) {
	reader, _ := Detect(claudeEnviron("bbbbbbbb-1111-2222-3333-444444444444"), nil)
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	counters := reading.Counters
	if counters.ContextTokens != 0 || counters.Input != 9 {
		t.Fatalf("got %+v, want no context and input 9", counters)
	}
}

// The Codex context size is the input of the latest request, and the window comes from the file.
func TestCodexReaderReadsContextAndWindow(t *testing.T) {
	reader, _ := Detect([]string{"CODEX_HOME=testdata/codex"}, map[string]any{"sessionId": "cccccccc-1111-2222-3333-444444444444"})
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	counters := reading.Counters
	if counters.ContextTokens != 120 || counters.ContextWindow != 258400 {
		t.Fatalf("got context %d window %d, want 120 and 258400", counters.ContextTokens, counters.ContextWindow)
	}
	if counters.Input != 100 || counters.CacheRead != 200 {
		t.Fatalf("cumulative counts changed: %+v", counters)
	}
}

// A Codex file without the new fields reports no context size and no window.
func TestCodexReaderWithoutContextFields(t *testing.T) {
	reader, _ := Detect([]string{"CODEX_HOME=testdata/codex"}, map[string]any{"sessionId": fixtureSession})
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	counters := reading.Counters
	if counters.ContextTokens != 0 || counters.ContextWindow != 0 {
		t.Fatalf("got %+v, want no context", counters)
	}
}

// Negative context values are clamped, and counts-only counters are not zero.
func TestContextFieldsAreClamped(t *testing.T) {
	got := Counters{ContextTokens: -1, ContextWindow: 5}.clamped()
	if got.ContextTokens != 0 || got.ContextWindow != 5 {
		t.Fatalf("got %+v", got)
	}
	if (Counters{Input: 1}).IsZero() || !(Counters{}).IsZero() {
		t.Fatal("IsZero is wrong")
	}
}

// The Claude reader takes the windows from the status line file, bounded to the report
// range, and ignores a file it cannot parse.
func TestClaudeReaderReadsTheStatusLineWindows(t *testing.T) {
	directory := t.TempDir()
	project := filepath.Join(directory, "projects", "-work")
	limits := filepath.Join(directory, ClaudeLimitsDirectory)
	for _, path := range []string{project, limits} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	session, err := os.ReadFile(filepath.Join("testdata", "claude", "projects", "-work", fixtureSession+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(project, fixtureSession+".jsonl"), string(session))
	limitsFile := filepath.Join(limits, fixtureSession+".json")
	writeFile(t, limitsFile, `{"five_hour":{"used_percentage":79.6,"resets_at":1796800000},"seven_day":{"used_percentage":140,"resets_at":-5}}`)
	reader, _ := Detect([]string{"CLAUDE_CONFIG_DIR=" + directory, "CLAUDE_CODE_SESSION_ID=" + fixtureSession}, nil)

	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Limits{
		FiveHour: Window{Known: true, UsedPercent: 80, ResetsAt: 1796800000},
		Weekly:   Window{Known: true, UsedPercent: 100, ResetsAt: 0},
	}
	if reading.Limits != want {
		t.Fatalf("got windows %+v, want %+v", reading.Limits, want)
	}

	writeFile(t, limitsFile, `{"five_hour":`)
	if reading, err := reader.Read(); err != nil || reading.Limits != (Limits{}) || reading.Counters.IsZero() {
		t.Fatalf("a partial file gave %+v, %v", reading, err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
