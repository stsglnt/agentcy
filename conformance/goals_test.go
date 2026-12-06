//go:build conformance

package conformance

import (
	"strings"
	"testing"
)

// Go core only: who may set a goal, what a goal text may hold, the goal message, and where
// the goals show up: the join result, a read from cursor zero, and the status.
func TestGoals(t *testing.T) {
	s := newScenario(t)
	created := s.member("lead creates", "create", fields{"brief": "Fix retries", "initiator": "Lead", "invitees": []any{"Alpha", "Bravo"}})
	lead := created.text("token")
	conversation := created.text("conversation")
	alpha := s.member("Alpha joins", "join", fields{"code": created.text("invitations", "Alpha")}).text("token")

	s.member("a worker cannot set a goal", "set_goal", fields{"token": alpha, "text": "My own plan"})
	s.member("a goal needs a text", "set_goal", fields{"token": lead})
	s.member("the empty text of an absent goal clears nothing", "set_goal", fields{"token": lead, "text": ""})
	s.member("a state needs a text", "set_goal", fields{"token": lead, "text": "", "state": "met"})
	s.member("an unknown state fails validation", "set_goal", fields{"token": lead, "text": "Ship it", "state": "paused"})
	s.member("a text with a newline fails validation", "set_goal", fields{"token": lead, "text": "one\ntwo"})
	s.member("a text with a format character fails validation", "set_goal", fields{"token": lead, "text": "zero​width"})
	s.member("a text of 2001 characters fails validation", "set_goal", fields{"token": lead, "text": strings.Repeat("g", 2001)})
	s.member("an unknown member", "set_goal", fields{"token": lead, "member": "Ghost", "text": "Ship it"})
	s.member("a goal needs a token", "set_goal", fields{"text": "Ship it"})

	s.member("lead sets the team goal", "set_goal", fields{"token": lead, "text": "  Ship the retry fix  "})
	s.member("a retry changes nothing", "set_goal", fields{"token": lead, "text": "Ship the retry fix", "state": "active"})
	s.member("lead sets a member goal with a text of 2000 characters", "set_goal", fields{"token": lead, "member": "alpha", "text": strings.Repeat("g", 2000)})
	s.member("lead changes the member goal", "set_goal", fields{"token": lead, "member": "Alpha", "text": "Fix the flaky retry test"})
	s.member("lead sets the goal of a member that has not joined", "set_goal", fields{"token": lead, "member": "Bravo", "text": "Own the migration"})
	s.member("Alpha reads goals and their messages", "read", fields{"token": alpha})
	s.member("lead reads goals and their messages", "read", fields{"token": lead})
	s.member("Alpha reads from cursor zero", "read", fields{"token": alpha, "after": 0})
	bravo := s.member("Bravo joins and sees the team goal and its own", "join", fields{"code": created.text("invitations", "Bravo")}).text("token")

	s.member("lead marks a member goal met", "set_goal", fields{"token": lead, "member": "Alpha", "text": "Fix the flaky retry test", "state": "met"})
	s.member("lead drops the team goal", "set_goal", fields{"token": lead, "text": "Ship the retry fix", "state": "dropped"})
	s.member("lead clears a member goal", "set_goal", fields{"token": lead, "member": "Bravo", "text": ""})
	s.member("lead sees every goal in its status", "status", fields{"token": lead})
	s.member("Bravo status", "status", fields{"token": bravo})
	s.member("lead reads from cursor zero", "read", fields{"token": lead, "after": 0})

	s.operator("human sets the team goal", "operator_set_goal", fields{"conversation": conversation, "text": "Ship before Friday", "state": "active"})
	s.operator("human sets a member goal", "operator_set_goal", fields{"conversation": conversation, "member": "Bravo", "text": "Review every change"})
	s.operator("the human has no goal", "operator_set_goal", fields{"conversation": conversation, "member": "Human", "text": "Relax"})
	s.operator("human clears the goal of Alpha", "operator_set_goal", fields{"conversation": conversation, "member": "Alpha", "text": ""})
	s.operator("clearing it again changes nothing", "operator_set_goal", fields{"conversation": conversation, "member": "Alpha", "text": ""})
	s.operator("a goal state needs a text", "operator_set_goal", fields{"conversation": conversation, "text": "", "state": "met"})
	s.operator("an unknown conversation", "operator_set_goal", fields{"conversation": "0123456789abcdef01234567", "text": "x"})
	s.operator("show lists the goals in the status", "operator_show", fields{"conversation": conversation, "tail": true})

	wrongKey := s.operatorRequest("operator_set_goal", fields{"conversation": conversation, "text": "Taken over"})
	wrongKey["key"] = "wrong"
	s.send("operator_set_goal with a wrong key", wrongKey)

	s.operator("human closes", "operator_close", fields{"conversation": conversation})
	s.operator("no goal in a closed conversation", "operator_set_goal", fields{"conversation": conversation, "text": "Late"})
	s.member("lead cannot set a goal in a closed conversation", "set_goal", fields{"token": lead, "text": "Late"})
}

// Go core only: a goal stays with its slot through a reinvite, and an isolated worker sees
// the team goal and its own goal only.
func TestGoalsInIsolatedConversationsAndReinvites(t *testing.T) {
	s := newScenario(t)
	created := s.member("lead creates an isolated conversation", "create", fields{"brief": "Fix retries", "initiator": "Lead", "invitees": []any{"Alpha", "Bravo"}, "isolated": true})
	lead := created.text("token")
	alpha := s.member("Alpha joins", "join", fields{"code": created.text("invitations", "Alpha")}).text("token")
	bravo := s.member("Bravo joins", "join", fields{"code": created.text("invitations", "Bravo")}).text("token")
	s.member("lead sets the team goal", "set_goal", fields{"token": lead, "text": "Ship the retry fix"})
	s.member("lead sets the goal of Alpha", "set_goal", fields{"token": lead, "member": "Alpha", "text": "Fix the flaky retry test"})
	s.member("lead sets the goal of Bravo", "set_goal", fields{"token": lead, "member": "Bravo", "text": "Own the migration"})
	s.member("Alpha reads only the team goal and its own", "read", fields{"token": alpha, "after": 0})
	s.member("Bravo reads only the team goal and its own", "read", fields{"token": bravo, "after": 0})
	s.member("Alpha status hides the goal of Bravo", "status", fields{"token": alpha})
	s.member("lead status shows every goal", "status", fields{"token": lead})

	reinvited := s.member("lead reinvites Alpha", "invite", fields{"token": lead, "name": "Alpha", "reinvite": true})
	s.member("the reinvited Alpha joins and keeps its goal", "join", fields{"code": reinvited.text("code")})
}
