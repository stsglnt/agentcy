package shim

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witseko/agentcy/internal/hostusage"
	"github.com/witseko/agentcy/internal/wire"
)

const (
	// usageCaptureInterval is the shortest time between two captures for one member token.
	usageCaptureInterval = time.Minute
	// usageReportTimeout bounds one background report to the core.
	usageReportTimeout = 10 * time.Second
)

// usageCapture reports the token usage that the host recorded for its own session, so a
// stdio member's usage reaches the core without the model calling report_usage. It reads
// in the background, at most once per usageCaptureInterval for each member token.
type usageCapture struct {
	workspace string
	environ   []string
	core      Exchanger
	now       func() time.Time
	// start runs one capture off the request path. Tests replace it to run inline.
	start func(work func())

	mutex sync.Mutex
	// members is keyed by the digest of the member token, so no token is held here.
	members map[string]*capturedMember
}

// capturedMember is what the last capture of one member token started and reported.
type capturedMember struct {
	startedAt time.Time
	session   string
	reported  hostusage.Reading
}

// newUsageCapture returns the capture of a stdio shim, or nil over HTTP, where the shim
// does not run inside the host's session.
func newUsageCapture(workspace string, core Exchanger, environ []string, overHTTP bool) *usageCapture {
	if overHTTP {
		return nil
	}
	return &usageCapture{
		workspace: workspace,
		environ:   environ,
		core:      core,
		now:       time.Now,
		start:     func(work func()) { go work() },
		members:   map[string]*capturedMember{},
	}
}

// reader returns the reader of the host session behind a tool call. token is the member
// token of the call, which is how a Cursor session is recognized. Claude Code and Codex
// are recognized without it and take precedence.
func (capture *usageCapture) reader(request *mcp.CallToolRequest, token string) (hostusage.Reader, bool) {
	if capture == nil {
		return nil, false
	}
	var meta map[string]any
	if request != nil && request.Params != nil {
		meta = request.Params.GetMeta()
	}
	if reader, found := hostusage.Detect(capture.environ, meta); found {
		return reader, true
	}
	return hostusage.DetectCursor(capture.environ, token)
}

// sessionKey returns the usage session name of the host session behind a tool call, and
// false when no host session is recognized.
func (capture *usageCapture) sessionKey(request *mcp.CallToolRequest, token string) (string, bool) {
	reader, found := capture.reader(request, token)
	if !found {
		return "", false
	}
	return reader.SessionKey(), true
}

// touch starts a background capture for the member token of a tool call, unless one
// started for that token within usageCaptureInterval.
func (capture *usageCapture) touch(request *mcp.CallToolRequest, token string) {
	reader, found := capture.reader(request, token)
	if !found || token == "" {
		return
	}
	digest := tokenDigest(token)
	now := capture.now()
	capture.mutex.Lock()
	member := capture.members[digest]
	if member == nil {
		member = &capturedMember{}
		capture.members[digest] = member
	} else if now.Sub(member.startedAt) < usageCaptureInterval {
		capture.mutex.Unlock()
		return
	}
	member.startedAt = now
	capture.mutex.Unlock()
	capture.start(func() { capture.report(reader, token, member) })
}

// report reads the host session and sends its counters and windows when they are new.
func (capture *usageCapture) report(reader hostusage.Reader, token string, member *capturedMember) {
	reading, err := reader.Read()
	if errors.Is(err, hostusage.ErrNoSessionFile) {
		// The host writes the file with its first response, so a new session has none.
		return
	}
	if err != nil {
		log.Printf("agentcy: usage capture could not read the host session: %v", err)
		return
	}
	session := reader.SessionKey()
	if reading.Counters.IsZero() || !capture.isNew(member, session, reading) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), usageReportTimeout)
	defer cancel()
	counters := reading.Counters
	request := &wire.ReportUsage{
		Workspace: capture.workspace, Token: token, Session: &session,
		InputTokens: counters.Input, OutputTokens: counters.Output,
		CacheReadTokens: counters.CacheRead, CacheCreationTokens: counters.CacheCreation,
		ContextTokens: counters.ContextTokens, ContextWindow: counters.ContextWindow,
	}
	if reading.Model != "" {
		request.Model = &reading.Model
	}
	request.FiveHourUsedPercent, request.FiveHourResetsAt = windowFields(reading.Limits.FiveHour)
	request.WeeklyUsedPercent, request.WeeklyResetsAt = windowFields(reading.Limits.Weekly)
	if _, err := capture.core.Exchange(ctx, request); err != nil {
		// The same reading is taken again by the next capture.
		log.Printf("agentcy: usage capture could not report: %s", clientErrorText(err))
		return
	}
	capture.mutex.Lock()
	member.session, member.reported = session, reading
	capture.mutex.Unlock()
}

// isNew reports whether a reading differs from the last report of the member's session.
func (capture *usageCapture) isNew(member *capturedMember, session string, reading hostusage.Reading) bool {
	capture.mutex.Lock()
	defer capture.mutex.Unlock()
	return member.session != session || member.reported != reading
}

// windowFields returns the report fields of a window: its percent used and its reset
// time, nil when the window or the reset time is unknown.
func windowFields(window hostusage.Window) (usedPercent, resetsAt *int64) {
	if !window.Known {
		return nil, nil
	}
	if window.ResetsAt != 0 {
		resetsAt = &window.ResetsAt
	}
	return &window.UsedPercent, resetsAt
}

// memberToken returns the member token that a successful tool call returned or was
// called with, or "".
func memberToken(call toolCall, result wire.Value) string {
	if token, found := result.Get("token"); found && token.Kind == wire.String && token.Text != "" {
		return token.Text
	}
	if token, found := call.arguments.Get("token"); found && token.Kind == wire.String {
		return token.Text
	}
	return ""
}

// reportUsage sends the model's own usage report. When the host session is known, the
// report takes the session name of the automatic capture, so both land in one row and
// the core keeps the higher counts instead of adding them.
func (shim *shimServer) reportUsage(call toolCall) (wire.Value, error) {
	request := &wire.ReportUsage{Workspace: shim.workspace}
	if err := wire.ReadArguments(request, call.tool, call.arguments, usageArguments); err != nil {
		return wire.Value{}, err
	}
	if session, found := shim.usage.sessionKey(call.request, request.Token); found {
		request.Session = &session
	}
	return exchangeRest(call.ctx, shim.core, request, usageArguments)
}
