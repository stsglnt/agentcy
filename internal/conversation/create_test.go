package conversation

import (
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

// An agent that creates a conversation over MCP gets the same session titles as a
// conversation created in the terminal UI, each starting with the conversation ID.
func TestCreateTitlesSessionsWithConversationID(t *testing.T) {
	f := newFixture(t)
	created := f.createRoom(wire.Create{
		Brief: "Fix the retry backoff\nDetails", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Tracer"}, {Invitation: &wire.Invitation{Name: "Pair", Role: "co-lead"}}},
	}, startUnix)
	id := text(created, "conversation")
	wantNext := `If your app lets you rename this session, set its title to "[` + id + `] Lead (co-lead) - Fix the retry backoff".`
	if got := text(created, "next"); got != wantNext {
		t.Errorf("next = %q, want %q", got, wantNext)
	}
	tracer := text(created, "join_prompts", "Tracer")
	wantTracer := "[" + id + "] Tracer (worker) - Fix the retry backoff: Use agentcy to join with " + text(created, "invitations", "Tracer") + "."
	if !strings.HasPrefix(tracer, wantTracer) || !strings.HasSuffix(tracer, `set its title to "[`+id+`] Tracer (worker) - Fix the retry backoff".`) {
		t.Errorf("Tracer join prompt = %q", tracer)
	}
	if pair := text(created, "join_prompts", "Pair"); !strings.Contains(pair, "You lead this conversation.") ||
		!strings.HasPrefix(pair, "["+id+"] Pair (co-lead) - ") {
		t.Errorf("co-lead join prompt = %q", pair)
	}
	if shared := text(created, "join_prompt"); !strings.HasPrefix(shared, "["+id+"] Fix the retry backoff: Use agentcy to join with CODE.") {
		t.Errorf("shared join prompt = %q", shared)
	}
}
