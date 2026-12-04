package conversation

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

// messageBodies returns the bodies of the harness conversation's messages by author label.
func (h *cacheHarness) messageBodies(author string) []string {
	h.t.Helper()
	opened, err := h.shared.Stores.Open(h.ctx, h.workspace)
	if err != nil {
		h.t.Fatal(err)
	}
	var bodies []string
	err = opened.Read(h.ctx, func(tx *sql.Tx) error {
		cursor, err := tx.QueryContext(h.ctx, `SELECT message.body FROM message
			JOIN participant ON participant.id = message.author
			WHERE message.room = ? AND participant.label = ? AND message.kind IS NULL ORDER BY message.id`, h.room, author)
		if err != nil {
			return err
		}
		defer cursor.Close()
		for cursor.Next() {
			var body string
			if err := cursor.Scan(&body); err != nil {
				return err
			}
			bodies = append(bodies, body)
		}
		return cursor.Err()
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return bodies
}

// reportWindows sends a usage report from Worker with the given 5-hour and weekly windows.
func (h *cacheHarness) reportWindows(fiveHour, weekly *int64, resetsAt int64) {
	h.t.Helper()
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 10, OutputTokens: 5,
		FiveHourUsedPercent: fiveHour, FiveHourResetsAt: &resetsAt, WeeklyUsedPercent: weekly, WeeklyResetsAt: &resetsAt})
}

// A member warns the conversation once per threshold and window, and only for the highest
// threshold that a report crossed.
func TestUsageReportAnnouncesEachThresholdOncePerWindow(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	resetsAt := h.now + 3600

	h.reportWindows(pointer[int64](79), pointer[int64](10), resetsAt)
	if bodies := h.messageBodies("Worker"); len(bodies) != 0 {
		t.Fatalf("a window under every threshold was announced: %v", bodies)
	}
	h.reportWindows(pointer[int64](81), pointer[int64](10), resetsAt)
	h.reportWindows(pointer[int64](90), pointer[int64](10), resetsAt)
	h.reportWindows(pointer[int64](97), pointer[int64](96), resetsAt)
	h.reportWindows(pointer[int64](99), pointer[int64](99), resetsAt)
	bodies := h.messageBodies("Worker")
	want := []string{"80% or more of my 5-hour", "95% or more of my 5-hour", "95% or more of my weekly"}
	if len(bodies) != len(want) {
		t.Fatalf("got %d alerts, want %d: %v", len(bodies), len(want), bodies)
	}
	for index, fragment := range want {
		if !strings.Contains(bodies[index], fragment) || !strings.Contains(bodies[index], "resets at") {
			t.Errorf("alert %d = %q, want it to contain %q", index, bodies[index], fragment)
		}
	}

	// The next window has a new reset time, so its thresholds are announced again.
	h.reportWindows(pointer[int64](85), nil, resetsAt+5*3600)
	if bodies := h.messageBodies("Worker"); len(bodies) != 4 || !strings.Contains(bodies[3], "80% or more of my 5-hour") {
		t.Fatalf("the next window was not announced: %v", bodies)
	}
	h.check("after limit alerts")
}

// A window without a reset time, or with one in the past, is not announced.
func TestUsageReportSkipsStaleWindows(t *testing.T) {
	h := newCacheHarness(t, wire.Create{Invitees: []wire.Slot{{Name: "Worker"}}}, "Worker")
	h.member(&wire.ReportUsage{Workspace: h.workspace, Token: h.tokens["Worker"], InputTokens: 10, OutputTokens: 5,
		FiveHourUsedPercent: pointer[int64](99)})
	h.reportWindows(pointer[int64](99), pointer[int64](99), h.now)
	if bodies := h.messageBodies("Worker"); len(bodies) != 0 {
		t.Fatalf("a stale window was announced: %v", bodies)
	}
}
