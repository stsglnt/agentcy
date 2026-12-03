package hostusage

import (
	"errors"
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
	counters, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 10, Output: 11, CacheRead: 300, CacheCreation: 60}
	if counters != want {
		t.Fatalf("got %+v, want %+v", counters, want)
	}
}

// The Codex reader takes the last running total and moves cached counts out of input.
func TestCodexReaderTakesTheLastTotal(t *testing.T) {
	reader, found := Detect([]string{"CODEX_HOME=testdata/codex"}, map[string]any{"sessionId": fixtureSession})
	if !found {
		t.Fatal("the Codex session was not detected")
	}
	counters, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 47337 - 38656 - 100, Output: 10, CacheRead: 38656, CacheCreation: 100}
	if counters != want {
		t.Fatalf("got %+v, want %+v", counters, want)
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
