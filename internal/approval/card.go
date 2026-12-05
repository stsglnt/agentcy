package approval

import (
	"fmt"
	"path/filepath"
)

// Button action IDs. The button value carries the request's opaque reference.
const (
	ActionAllowOnce   = "agentcy_allow_once"
	ActionDeny        = "agentcy_deny"
	ActionAnswerInApp = "agentcy_answer_in_app"
)

// notificationText is the fallback text of every card. Slack uses it for notification
// previews, so it never holds the command.
const notificationText = "A command is waiting for your decision"

// Card is the text and Block Kit blocks of one Slack message.
type Card struct {
	Text   string
	Blocks []any
}

// appName returns the desktop app a provider's request came from.
func appName(provider string) string {
	if provider == ProviderCodex {
		return "Codex Desktop"
	}
	return "Claude Desktop (Code tab)"
}

// plainText returns a Block Kit plain_text object, which Slack shows without markup.
func plainText(text string) map[string]any {
	return map[string]any{"type": "plain_text", "text": text, "emoji": false}
}

// RenderCard returns the card for a request in its current state. machine names this
// workstation.
func RenderCard(record Record, machine string) Card {
	app := appName(record.Action.Provider)
	blocks := []any{
		map[string]any{"type": "header", "text": plainText("Command approval: " + app)},
		map[string]any{"type": "section", "fields": []any{
			plainText("Machine: " + machine),
			plainText("Project: " + filepath.Base(record.Project)),
			plainText("Session: " + shortID(record.Action.SessionID)),
			plainText("Host: " + record.Host),
			plainText("Working directory: " + record.Action.Cwd),
			plainText("Scope: run once, this request only"),
		}},
	}
	if record.Action.Command != "" {
		blocks = append(blocks, map[string]any{"type": "section", "text": plainText(record.Action.Command)})
	}
	if record.State == StatePending {
		expires := record.DeadlineAt.Local().Format("15:04:05 MST")
		blocks = append(blocks,
			map[string]any{"type": "context", "elements": []any{plainText("Expires at " + expires +
				". Use Answer in app to release the hook.")}},
			map[string]any{"type": "actions", "block_id": "agentcy_decision", "elements": []any{
				button("Allow once", ActionAllowOnce, record.Ref, "primary"),
				button("Deny", ActionDeny, record.Ref, "danger"),
				button("Answer in app", ActionAnswerInApp, record.Ref, ""),
			}},
		)
	} else {
		blocks = append(blocks, map[string]any{"type": "section", "text": plainText(StatusLine(record))})
	}
	return Card{Text: notificationText, Blocks: blocks}
}

// button returns one card button.
func button(label, actionID, ref, style string) map[string]any {
	element := map[string]any{"type": "button", "text": plainText(label), "action_id": actionID, "value": ref}
	if style != "" {
		element["style"] = style
	}
	return element
}

// StatusLine says what is known about a request that is no longer pending. It claims
// what the broker knows about the hook handoff.
func StatusLine(record Record) string {
	app := appName(record.Action.Provider)
	switch record.State {
	case StateAllowed, StateDenied:
		return decisionLine(record, app)
	case StateReleased:
		return "Moved to " + app + ". Answer the dialog there."
	case StateResolvedAtHost:
		return "Resolved in " + app + ". Slack can no longer decide this request."
	case StateExpired:
		return "Expired. Answer the dialog in " + app + "."
	case StateInterrupted:
		return "Slack approvals became unavailable. Answer in " + app + "."
	case StateNotSent:
		return "Not offered in Slack. Answer in " + app + "."
	}
	return "Unknown state."
}

// decisionLine describes an Allow once or Deny decision and how far it got.
func decisionLine(record Record, app string) string {
	choice := "Allow once"
	if record.State == StateDenied {
		choice = "Deny"
	}
	switch record.Delivery {
	case DeliveryNone, DeliverySent:
		return fmt.Sprintf("Decision received: %s. Sending it to %s.", choice, app)
	case DeliveryNotDelivered:
		return fmt.Sprintf("%s did not reach the waiting %s hook.", choice, app)
	case DeliveryUnknown:
		return fmt.Sprintf("Outcome unknown. The broker could not confirm the %s handoff to the %s hook.", choice, app)
	}
	return fmt.Sprintf("The %s hook wrote %s. The app outcome is unknown.", app, choice)
}

// shortID returns the first eight characters of an identifier for display.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
