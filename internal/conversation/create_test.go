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
	id = id[len(id)-4:]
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

// Every join prompt tells the member to protect its context window.
func TestJoinPromptsHoldTheContextRule(t *testing.T) {
	for name, prompt := range map[string]string{"worker": joinPrompt, "open": openJoinPrompt, "lead": leadJoinPrompt} {
		for _, want := range []string{"Protect your context window", "subagents", "checkpoint", "checkpoint=true", "'supersedes'", "be verbatim"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s join prompt lacks %q", name, want)
			}
		}
	}
	if strings.Contains(leadJoinPrompt, "substantive") || !strings.Contains(leadJoinPrompt, "only where no member fits") {
		t.Error("lead join prompt lacks the split-first rule")
	}
	if !strings.Contains(leadJoinPrompt, "only where no member fits. "+leadWorkspaceRule) {
		t.Error("lead join prompt lacks the workspace rule after the split-first rule")
	}
}
