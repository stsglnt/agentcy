package conversation

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// limitAlertThresholds are the percents of a rate-limit window at which a member warns
// the conversation, highest first. Each is announced once per window.
var limitAlertThresholds = []int64{95, 80}

// limitAlertTimeLayout formats a window's reset time in the core's local time zone,
// which is the user's, because the core runs on the user's machine.
const limitAlertTimeLayout = "2006-01-02 15:04 MST"

// limitWindow is one rate-limit window from a usage report.
type limitWindow struct {
	name        string
	usedPercent *int64
	resetsAt    *int64
}

const selectOwnMessageWithBody = `SELECT message.id
FROM message
WHERE message.room = ? AND message.author = ? AND message.body = ?`

// announceLimitWindows posts a note from the member when a reported rate-limit window
// crossed an alert threshold that was not yet announced for that window, so the other
// members learn why the member may stop responding. A window without a future reset time
// is skipped, because it may be stale and could not be told apart from the next window.
func announceLimitWindows(ctx context.Context, tx *sql.Tx, member *participant, request *wire.ReportUsage, now int64) error {
	windows := []limitWindow{
		{name: "5-hour", usedPercent: request.FiveHourUsedPercent, resetsAt: request.FiveHourResetsAt},
		{name: "weekly", usedPercent: request.WeeklyUsedPercent, resetsAt: request.WeeklyResetsAt},
	}
	for _, window := range windows {
		body, due := limitAlertBody(window, now)
		if !due {
			continue
		}
		if err := postLimitAlert(ctx, tx, member, body, now); err != nil {
			return err
		}
	}
	return nil
}

// limitAlertBody returns the note for the highest threshold that window crossed, and
// false when it crossed none or has no future reset time. The body names the window and
// its reset time, so the same body means the same threshold of the same window.
func limitAlertBody(window limitWindow, now int64) (string, bool) {
	if window.usedPercent == nil || window.resetsAt == nil || *window.resetsAt <= now {
		return "", false
	}
	for _, threshold := range limitAlertThresholds {
		if *window.usedPercent < threshold {
			continue
		}
		resets := time.Unix(*window.resetsAt, 0).Local().Format(limitAlertTimeLayout)
		return fmt.Sprintf("Usage alert: I have used %d%% or more of my %s usage limit. "+
			"It resets at %s. I may stop responding before then.", threshold, window.name, resets), true
	}
	return "", false
}

// postLimitAlert stores body as a note from the member to everyone, unless the member
// already posted it. The note is not counted as the member's output, because the core
// wrote it.
func postLimitAlert(ctx context.Context, tx *sql.Tx, member *participant, body string, now int64) error {
	posted, err := firstValueSet(ctx, tx, selectOwnMessageWithBody, member.Room, member.ID, body)
	if err != nil || posted {
		return err
	}
	_, err = tx.ExecContext(ctx, insertFullMessage, member.Room, member.ID, body, now,
		nil, nil, nil, nil, nil, false)
	return err
}
