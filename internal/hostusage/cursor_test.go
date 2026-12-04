package hostusage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	cursorToken = "abcdefghijklmnopqrstuv"
	cursorChat  = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	cursorTurn  = "11111111-2222-3333-4444-555555555555"
	cursorTurn2 = "22222222-2222-3333-4444-555555555555"
)

func cursorEnviron(t *testing.T) []string {
	t.Helper()
	return []string{"HOME=" + t.TempDir()}
}

func cursorHook(t *testing.T, environ []string, phase string, fields map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(HandleCursorHook(environ, strings.NewReader(string(encoded)), phase))
}

func TestCursorHookLinksTheTokenAndSumsTurns(t *testing.T) {
	environ := cursorEnviron(t)
	arguments, err := json.Marshal(map[string]string{"token": cursorToken})
	if err != nil {
		t.Fatal(err)
	}
	response := cursorHook(t, environ, CursorHookBefore, map[string]any{
		"conversation_id": cursorChat,
		"mcp_server_name": "agentcy",
		"tool_input":      string(arguments),
	})
	if response != "{\"permission\":\"allow\"}\n" {
		t.Fatalf("before response %q", response)
	}
	cursorHook(t, environ, CursorHookStop, map[string]any{
		"conversation_id":    cursorChat,
		"generation_id":      cursorTurn,
		"input_tokens":       100,
		"output_tokens":      5,
		"cache_read_tokens":  40,
		"cache_write_tokens": 10,
	})
	cursorHook(t, environ, CursorHookStop, map[string]any{
		"conversation_id": cursorChat,
		"generation_id":   cursorTurn2,
		"input_tokens":    10,
		"output_tokens":   2,
	})
	// The same turn reported again replaces its counts.
	cursorHook(t, environ, CursorHookStop, map[string]any{
		"conversation_id": cursorChat,
		"generation_id":   cursorTurn2,
		"input_tokens":    12,
		"output_tokens":   3,
	})

	reader, found := DetectCursor(environ, cursorToken)
	if !found {
		t.Fatal("the linked Cursor chat was not detected")
	}
	reading, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	want := Counters{Input: 50 + 12, Output: 5 + 3, CacheRead: 40, CacheCreation: 10}
	if reading.Counters != want {
		t.Fatalf("got %+v, want %+v", reading.Counters, want)
	}
	if reading.Limits != (Limits{}) {
		t.Fatalf("Cursor reported windows %+v", reading.Limits)
	}
	if key := reader.SessionKey(); !strings.HasPrefix(key, "cursor-") || strings.Contains(key, cursorChat[:8]) {
		t.Fatalf("session key %q reveals the chat id", key)
	}
	if !sessionNamePattern.MatchString(reader.SessionKey()) {
		t.Fatalf("session key %q is not a report_usage name", reader.SessionKey())
	}
	usage := cursorUsageDirectory(environ)
	tree, err := os.ReadFile(filepath.Join(usage, "tokens", cursorTokenFile(cursorToken)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(tree), cursorToken) {
		t.Fatal("the token file contains the token")
	}
}

func TestCursorHookIgnoresOtherServersAndUnlinkedChats(t *testing.T) {
	environ := cursorEnviron(t)
	arguments, err := json.Marshal(map[string]string{"token": cursorToken})
	if err != nil {
		t.Fatal(err)
	}
	cursorHook(t, environ, CursorHookBefore, map[string]any{
		"conversation_id": cursorChat,
		"mcp_server_name": "linear",
		"tool_input":      string(arguments),
	})
	cursorHook(t, environ, CursorHookStop, map[string]any{
		"conversation_id": cursorChat,
		"generation_id":   cursorTurn,
		"output_tokens":   4,
	})
	if _, found := DetectCursor(environ, cursorToken); found {
		t.Fatal("another server's tool linked a Cursor chat")
	}
	if _, err := os.Stat(cursorUsageDirectory(environ)); err == nil {
		t.Fatal("an unlinked chat created the usage directory")
	}
}

func TestCursorHookRejectsUnsafeIdentifiers(t *testing.T) {
	environ := cursorEnviron(t)
	home := strings.TrimPrefix(environ[0], "HOME=")
	arguments, err := json.Marshal(map[string]string{"token": "../" + cursorToken})
	if err != nil {
		t.Fatal(err)
	}
	cursorHook(t, environ, CursorHookBefore, map[string]any{
		"conversation_id": "../" + cursorChat,
		"mcp_server_name": "agentcy",
		"tool_input":      string(arguments),
	})
	cursorHook(t, environ, CursorHookAfter, map[string]any{
		"conversation_id": cursorChat,
		"mcp_server_name": "agentcy",
		"result_json":     `{"content":[{"type":"text","text":"{\"token\":\"../secret-token-value-xxxx\"}"}]}`,
	})
	outside := filepath.Join(filepath.Dir(home), "secret-token-value-xxxx")
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("a token path was created outside HOME")
	}
	if _, found := DetectCursor(environ, cursorToken); found {
		t.Fatal("an unsafe payload linked a chat")
	}
}

func TestCursorHookLinksTheTokenReturnedByJoin(t *testing.T) {
	environ := cursorEnviron(t)
	body, err := json.Marshal(map[string]string{"token": cursorToken, "role": "worker"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(map[string]any{
		"content": []map[string]string{{"type": "text", "text": string(body)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	response := cursorHook(t, environ, CursorHookAfter, map[string]any{
		"conversation_id": cursorChat,
		"mcp_server_name": "agentcy",
		"tool_input":      `{"code":"abcdefghijklmnopqrstuv.0123456789ab"}`,
		"result_json":     string(result),
	})
	if response != "{}\n" {
		t.Fatalf("after response %q", response)
	}
	reader, found := DetectCursor(environ, cursorToken)
	if !found {
		t.Fatal("the token from the join result was not linked")
	}
	if _, err := reader.Read(); !errors.Is(err, ErrNoSessionFile) {
		t.Fatalf("a linked chat with no turn gave %v", err)
	}
}

func TestCursorHookAllowsAPayloadItCannotParse(t *testing.T) {
	environ := cursorEnviron(t)
	if got := string(HandleCursorHook(environ, strings.NewReader("{"), CursorHookBefore)); got != "{\"permission\":\"allow\"}\n" {
		t.Fatalf("unparsed before response %q", got)
	}
	if got := string(HandleCursorHook(environ, strings.NewReader("{"), CursorHookStop)); got != "{}\n" {
		t.Fatalf("unparsed stop response %q", got)
	}
}
