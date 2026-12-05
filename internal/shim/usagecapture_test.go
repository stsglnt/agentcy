package shim

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witseko/agentcy/internal/hostusage"
	"github.com/witseko/agentcy/internal/wire"
)

const (
	captureSession = "11111111-2222-3333-4444-555555555555"
	captureToken   = "member-token"
)

// captureHarness is a usage capture on a fake core, a fixed clock and a temporary Claude
// session file. Captures run inline.
type captureHarness struct {
	t       *testing.T
	core    *fakeCore
	capture *usageCapture
	now     time.Time
	file    string
}

func newCaptureHarness(t *testing.T) *captureHarness {
	t.Helper()
	directory := t.TempDir()
	project := filepath.Join(directory, "projects", "-work")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	harness := &captureHarness{t: t, core: &fakeCore{}, now: time.Unix(1_800_000_000, 0),
		file: filepath.Join(project, captureSession+".jsonl")}
	environ := []string{"CLAUDE_CONFIG_DIR=" + directory, "CLAUDE_CODE_SESSION_ID=" + captureSession}
	harness.capture = newUsageCapture(testWorkspace, harness.core, environ, false)
	harness.capture.now = func() time.Time { return harness.now }
	harness.capture.start = func(work func()) { work() }
	return harness
}

// respond appends one model response with the given output tokens to the session file.
func (harness *captureHarness) respond(messageID string, output int) {
	harness.t.Helper()
	line := fmt.Sprintf(`{"type":"assistant","sessionId":%q,"message":{"id":%q,"model":"claude-opus-5-5","usage":{"input_tokens":3,`+
		`"cache_creation_input_tokens":20,"cache_read_input_tokens":100,"output_tokens":%d}}}`+"\n",
		captureSession, messageID, output)
	file, err := os.OpenFile(harness.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		harness.t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(line); err != nil {
		harness.t.Fatal(err)
	}
}

// reports returns the usage reports the core received.
func (harness *captureHarness) reports() []*wire.ReportUsage {
	harness.core.mutex.Lock()
	defer harness.core.mutex.Unlock()
	var reports []*wire.ReportUsage
	for _, request := range harness.core.requests {
		if report, ok := request.(*wire.ReportUsage); ok {
			reports = append(reports, report)
		}
	}
	return reports
}

func TestUsageCaptureReportsTheHostSession(t *testing.T) {
	harness := newCaptureHarness(t)
	harness.respond("msg_a", 7)
	harness.capture.touch(nil, captureToken)
	reports := harness.reports()
	if len(reports) != 1 {
		t.Fatalf("the core received %d reports, want 1", len(reports))
	}
	report := reports[0]
	if report.Token != captureToken || report.Workspace != testWorkspace {
		t.Errorf("the report is for another member: %+v", report)
	}
	if report.InputTokens != 3 || report.OutputTokens != 7 || report.CacheReadTokens != 100 || report.CacheCreationTokens != 20 {
		t.Errorf("the report has other counts: %+v", report)
	}
	// The context fill is the input of the latest response; a Claude transcript states no window.
	if report.ContextTokens != 123 || report.ContextWindow != 0 {
		t.Errorf("the report has another context fill: %+v", report)
	}
	// The model comes from the session file, so a new chat on a seat names its own model.
	if report.Model == nil || *report.Model != "claude-opus-5-5" {
		t.Errorf("the report has another model: %v", report.Model)
	}
	if report.Session == nil || !strings.HasPrefix(*report.Session, "claude-") || strings.Contains(*report.Session, captureSession[:8]) {
		t.Errorf("the report has no digest session name: %v", report.Session)
	}
}

func TestUsageCaptureRunsOncePerIntervalAndOnlyForNewCounts(t *testing.T) {
	harness := newCaptureHarness(t)
	harness.respond("msg_a", 7)
	harness.capture.touch(nil, captureToken)

	harness.respond("msg_b", 5)
	harness.now = harness.now.Add(usageCaptureInterval - time.Second)
	harness.capture.touch(nil, captureToken)
	if count := len(harness.reports()); count != 1 {
		t.Fatalf("a capture ran inside the interval: %d reports", count)
	}
	harness.capture.touch(nil, "other-token")
	if count := len(harness.reports()); count != 2 {
		t.Fatalf("another member's capture was held back: %d reports", count)
	}

	harness.now = harness.now.Add(time.Second)
	harness.capture.touch(nil, captureToken)
	reports := harness.reports()
	if len(reports) != 3 || reports[2].OutputTokens != 12 {
		t.Fatalf("the capture after the interval did not report the new total: %d reports", len(reports))
	}

	harness.now = harness.now.Add(usageCaptureInterval)
	harness.capture.touch(nil, captureToken)
	if count := len(harness.reports()); count != 3 {
		t.Fatalf("unchanged counts were reported again: %d reports", count)
	}
}

func TestUsageCaptureSkipsWithoutASessionFileOrToken(t *testing.T) {
	harness := newCaptureHarness(t)
	harness.capture.touch(nil, captureToken)
	harness.respond("msg_a", 7)
	harness.capture.touch(nil, "")
	if count := len(harness.reports()); count != 0 {
		t.Fatalf("the core received %d reports, want 0", count)
	}
}

func TestUsageCaptureIsOffOverHTTPAndWithoutAHost(t *testing.T) {
	if capture := newUsageCapture(testWorkspace, &fakeCore{}, []string{"CLAUDE_CODE_SESSION_ID=" + captureSession, "HOME=/home/user"}, true); capture != nil {
		t.Error("a capture was built over HTTP")
	}
	core := &fakeCore{}
	capture := newUsageCapture(testWorkspace, core, []string{"HOME=/home/user"}, false)
	capture.start = func(work func()) { work() }
	capture.touch(nil, captureToken)
	if len(core.actions()) != 0 {
		t.Error("a capture ran without a host session")
	}
}

// The model's own report takes the capture's session name, also over a name it sent.
func TestReportUsageTakesTheCaptureSessionName(t *testing.T) {
	harness := newCaptureHarness(t)
	shim := &shimServer{workspace: testWorkspace, core: harness.core, usage: harness.capture}
	arguments, err := wire.Parse([]byte(`{"token":"member-token","input_tokens":10,"output_tokens":5,"session":"mine"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shim.reportUsage(toolCall{ctx: context.Background(), tool: "report_usage", arguments: arguments}); err != nil {
		t.Fatal(err)
	}
	harness.respond("msg_a", 7)
	harness.capture.touch(nil, captureToken)
	reports := harness.reports()
	if len(reports) != 2 || reports[0].Session == nil || reports[1].Session == nil || *reports[0].Session != *reports[1].Session {
		t.Fatalf("the model's report and the capture use different session names")
	}

	shim.usage = nil
	if _, err := shim.reportUsage(toolCall{ctx: context.Background(), tool: "report_usage", arguments: arguments}); err != nil {
		t.Fatal(err)
	}
	if last := harness.reports()[2]; last.Session == nil || *last.Session != "mine" {
		t.Errorf("without capture the sent session name was not kept: %v", last.Session)
	}
}

// A Cursor chat linked by the hook is reported, and a Claude session in the same
// process still wins.
func TestUsageCaptureReadsTheCursorChatLinkedToTheToken(t *testing.T) {
	home := t.TempDir()
	environ := []string{"HOME=" + home}
	token := "abcdefghijklmnopqrstuv"
	arguments, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"conversation_id": captureSession,
		"mcp_server_name": "agentcy",
		"tool_input":      string(arguments),
	})
	if err != nil {
		t.Fatal(err)
	}
	hostusage.HandleCursorHook(environ, bytes.NewReader(payload), hostusage.CursorHookBefore)
	stop, err := json.Marshal(map[string]any{
		"conversation_id":   captureSession,
		"generation_id":     captureSession,
		"input_tokens":      30,
		"output_tokens":     4,
		"cache_read_tokens": 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostusage.HandleCursorHook(environ, bytes.NewReader(stop), hostusage.CursorHookStop)

	core := &fakeCore{}
	capture := newUsageCapture(testWorkspace, core, environ, false)
	capture.start = func(work func()) { work() }
	capture.touch(nil, token)
	if len(core.requests) != 1 {
		t.Fatalf("the core received %d reports, want 1", len(core.requests))
	}
	report := core.requests[0].(*wire.ReportUsage)
	if report.InputTokens != 20 || report.CacheReadTokens != 10 || report.OutputTokens != 4 || report.Session == nil || !strings.HasPrefix(*report.Session, "cursor-") {
		t.Errorf("the Cursor report is wrong: %+v", report)
	}

	claude := newCaptureHarness(t)
	claude.capture.environ = append(append([]string{}, claude.capture.environ...), "HOME="+home)
	claude.respond("msg_a", 7)
	claude.capture.touch(nil, token)
	reports := claude.reports()
	if len(reports) != 1 || reports[0].Session == nil || !strings.HasPrefix(*reports[0].Session, "claude-") {
		t.Fatalf("a Cursor link replaced the Claude session: %+v", reports)
	}
}

// A Codex session is found through the meta of the tool call.
func TestUsageCaptureReadsTheCodexSessionFromTheCallMeta(t *testing.T) {
	directory := t.TempDir()
	day := filepath.Join(directory, "sessions", "2026", "12", "03")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":` +
		`{"input_tokens":100,"cached_input_tokens":60,"cache_write_input_tokens":0,"output_tokens":9}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(day, "rollout-2026-12-03T22-53-28-"+captureSession+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	core := &fakeCore{}
	capture := newUsageCapture(testWorkspace, core, []string{"CODEX_HOME=" + directory}, false)
	capture.start = func(work func()) { work() }
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"sessionId": captureSession}}}
	capture.touch(request, captureToken)
	if len(core.requests) != 1 {
		t.Fatalf("the core received %d reports, want 1", len(core.requests))
	}
	report := core.requests[0].(*wire.ReportUsage)
	if report.InputTokens != 40 || report.CacheReadTokens != 60 || report.OutputTokens != 9 || !strings.HasPrefix(*report.Session, "codex-") {
		t.Errorf("the Codex report is wrong: %+v", report)
	}
}

// A ZCode session is found through the request context in the meta of the tool call, and
// its usage comes from the database that ZCode keeps for it.
func TestUsageCaptureReadsTheZcodeSessionFromTheCallMeta(t *testing.T) {
	directory := t.TempDir()
	database := filepath.Join(directory, "cli", "db", "db.sqlite")
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", "file:"+database+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.Exec("CREATE TABLE model_usage (session_id text, input_tokens integer, output_tokens integer, " +
		"cache_creation_input_tokens integer, cache_read_input_tokens integer)"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec("INSERT INTO model_usage VALUES (?, 1000, 9, 0, 600)", "sess_"+captureSession); err != nil {
		t.Fatal(err)
	}
	core := &fakeCore{}
	capture := newUsageCapture(testWorkspace, core, []string{"ZCODE_STORAGE_DIR=" + directory}, false)
	capture.start = func(work func()) { work() }
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Meta: mcp.Meta{"com.zcode/request-context": map[string]any{"session_id": "sess_" + captureSession}},
	}}
	capture.touch(request, captureToken)
	if len(core.requests) != 1 {
		t.Fatalf("the core received %d reports, want 1", len(core.requests))
	}
	report := core.requests[0].(*wire.ReportUsage)
	if report.InputTokens != 400 || report.CacheReadTokens != 600 || report.OutputTokens != 9 || !strings.HasPrefix(*report.Session, "zcode-") {
		t.Errorf("the ZCode report is wrong: %+v", report)
	}
	if report.FiveHourUsedPercent != nil || report.WeeklyUsedPercent != nil {
		t.Errorf("the ZCode report carries windows: %+v", report)
	}
}

// A capture sends the windows that the status line recorded, and sends again when only
// the windows changed.
func TestUsageCaptureReportsTheRateLimitWindows(t *testing.T) {
	harness := newCaptureHarness(t)
	harness.respond("msg_a", 7)
	limits := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(harness.file))), hostusage.ClaudeLimitsDirectory)
	if err := os.MkdirAll(limits, 0o700); err != nil {
		t.Fatal(err)
	}
	limitsFile := filepath.Join(limits, captureSession+".json")
	writeLimits := func(percent int) {
		content := fmt.Sprintf(`{"five_hour":{"used_percentage":%d,"resets_at":1800003600},"seven_day":{"used_percentage":40}}`, percent)
		if err := os.WriteFile(limitsFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeLimits(70)
	harness.capture.touch(nil, captureToken)
	writeLimits(85)
	harness.now = harness.now.Add(usageCaptureInterval)
	harness.capture.touch(nil, captureToken)

	reports := harness.reports()
	if len(reports) != 2 {
		t.Fatalf("the core received %d reports, want 2", len(reports))
	}
	last := reports[1]
	if last.FiveHourUsedPercent == nil || *last.FiveHourUsedPercent != 85 || last.FiveHourResetsAt == nil || *last.FiveHourResetsAt != 1800003600 {
		t.Errorf("the 5h window is wrong: %v %v", last.FiveHourUsedPercent, last.FiveHourResetsAt)
	}
	if last.WeeklyUsedPercent == nil || *last.WeeklyUsedPercent != 40 || last.WeeklyResetsAt != nil {
		t.Errorf("the weekly window is wrong: %v %v", last.WeeklyUsedPercent, last.WeeklyResetsAt)
	}
}
