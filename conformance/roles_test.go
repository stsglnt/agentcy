//go:build conformance

package conformance

import "testing"

// From test_set_role.py: lead, co-lead and worker transitions keep exactly one leader.
func TestSetRoleTransitions(t *testing.T) {
	s := newScenario(t)
	created := s.member("lead creates", "create", fields{"brief": "Roles", "initiator": "Lead", "invitees": []any{"Alice", "Bob", "Carol"}})
	lead := created.text("token")
	alice := s.member("Alice joins", "join", fields{"code": created.text("invitations", "Alice")}).text("token")
	bob := s.member("Bob joins", "join", fields{"code": created.text("invitations", "Bob")}).text("token")
	s.member("lead makes Alice a co-lead", "set_role", fields{"token": lead, "name": "alice", "role": "co-lead"})
	s.member("making Alice a co-lead again records nothing", "set_role", fields{"token": lead, "name": "Alice", "role": "co-lead"})
	s.member("Alice makes Bob the lead, demoting both co-leads", "set_role", fields{"token": alice, "name": "Bob", "role": "lead"})
	s.member("Alice is a worker now and cannot change roles", "set_role", fields{"token": alice, "name": "Carol", "role": "worker"})
	s.member("the former lead cannot change roles", "set_role", fields{"token": lead, "name": "Bob", "role": "worker"})
	s.member("status after the lead change", "status", fields{"token": lead})
	s.member("Bob makes the unjoined Carol a co-lead", "set_role", fields{"token": bob, "name": "Carol", "role": "co-lead"})
	s.member("Bob demotes himself, leaving Carol as the lead", "set_role", fields{"token": bob, "name": "Bob", "role": "worker"})
	s.member("status with Carol as the lead", "status", fields{"token": lead})
	s.member("lead reads the role events", "read", fields{"token": lead})
}

// From test_set_role.py: unauthorized callers, invalid roles, retired targets, the human,
// demoting the only lead and closed conversations.
func TestSetRoleRejections(t *testing.T) {
	s := newScenario(t)
	created := s.operator("human creates", "operator_create", fields{"brief": "Roles", "lead": "Lead", "invitees": []any{"Alice", "Bob"}})
	conversation := created.text("conversation")
	lead := s.member("lead joins", "join", fields{"code": created.invitationCode("Lead")}).text("token")
	alice := s.member("Alice joins", "join", fields{"code": created.invitationCode("Alice")}).text("token")
	s.member("a worker cannot change roles", "set_role", fields{"token": alice, "name": "Bob", "role": "co-lead"})
	s.member("the human role fails validation", "set_role", fields{"token": lead, "name": "Alice", "role": "human"})
	s.member("the only lead cannot be demoted", "set_role", fields{"token": lead, "name": "Lead", "role": "worker"})
	s.member("making the lead lead again records nothing", "set_role", fields{"token": lead, "name": "Lead", "role": "lead"})
	s.member("an unknown participant", "set_role", fields{"token": lead, "name": "Ghost", "role": "lead"})
	s.operator("the human retires Bob", "operator_retire", fields{"conversation": conversation, "name": "Bob"})
	s.member("a retired participant cannot change role", "set_role", fields{"token": lead, "name": "Bob", "role": "lead"})
	s.member("the human's role cannot change", "set_role", fields{"token": lead, "name": "Human", "role": "lead"})
	s.operator("the human makes Alice a co-lead", "operator_set_role", fields{"conversation": conversation, "name": "Alice", "role": "co-lead"})
	s.operator("the human demotes the lead, leaving Alice as sole lead", "operator_set_role", fields{"conversation": conversation, "name": "Lead", "role": "worker"})
	s.operator("the human cannot change its own role", "operator_set_role", fields{"conversation": conversation, "name": "Human", "role": "worker"})
	s.operator("show lists retired and active members", "operator_show", fields{"conversation": conversation})
	s.member("Alice closes", "close", fields{"token": alice})
	s.member("set_role on a closed conversation", "set_role", fields{"token": alice, "name": "Lead", "role": "lead"})
	s.operator("operator_set_role on a closed conversation", "operator_set_role", fields{"conversation": conversation, "name": "Lead", "role": "lead"})
	s.operator("operator_retire on a closed conversation", "operator_retire", fields{"conversation": conversation, "name": "Lead"})
}

// operator_rename_participant and rename_participant give a slot a new name: messages, tasks, and addressing
// follow the slot, and names that another slot or the human holds are refused.
func TestRenameParticipant(t *testing.T) {
	s := newScenario(t)
	created := s.operator("human creates", "operator_create", fields{"brief": "Names", "lead": "Lead", "invitees": []any{"Worker 1", "Worker 2", "Spare"}})
	conversation := created.text("conversation")
	lead := s.member("lead joins", "join", fields{"code": created.invitationCode("Lead")}).text("token")
	worker := s.member("Worker 1 joins", "join", fields{"code": created.invitationCode("Worker 1")}).text("token")
	s.post("lead assigns a task to Worker 1", lead, fields{"body": "Check the retry rules", "kind": "task", "to": "Worker 1", "due_minutes": 10})
	s.operator("the human renames Worker 1", "operator_rename_participant", fields{"conversation": conversation, "name": "worker 1", "new_name": "  Builder  "})
	s.operator("the same name again records nothing", "operator_rename_participant", fields{"conversation": conversation, "name": "Builder", "new_name": "Builder"})
	s.operator("a case change renames", "operator_rename_participant", fields{"conversation": conversation, "name": "builder", "new_name": "BUILDER"})
	s.operator("a name another slot uses is refused", "operator_rename_participant", fields{"conversation": conversation, "name": "BUILDER", "new_name": "worker 2"})
	s.operator("the human's name is reserved", "operator_rename_participant", fields{"conversation": conversation, "name": "Spare", "new_name": "You"})
	s.operator("the human cannot be renamed", "operator_rename_participant", fields{"conversation": conversation, "name": "Human", "new_name": "Boss"})
	s.operator("an unknown participant", "operator_rename_participant", fields{"conversation": conversation, "name": "Ghost", "new_name": "Casper"})
	s.operator("an empty new name fails validation", "operator_rename_participant", fields{"conversation": conversation, "name": "Spare", "new_name": "  "})
	s.member("a worker cannot rename", "rename_participant", fields{"token": worker, "name": "Worker 2", "new_name": "Tester"})
	s.member("the lead renames Worker 2", "rename_participant", fields{"token": lead, "name": "Worker 2", "new_name": "Tester"})
	s.member("the lead cannot take a used name", "rename_participant", fields{"token": lead, "name": "Tester", "new_name": "lead"})
	s.post("lead addresses the new name", lead, fields{"body": "Any news?", "to": "BUILDER"})
	s.post("the old name is unknown", lead, fields{"body": "Any news?", "to": "Worker 1"})
	s.member("the renamed worker keeps its token and task", "status", fields{"token": worker})
	s.operator("the human retires Spare", "operator_retire", fields{"conversation": conversation, "name": "Spare"})
	s.operator("a retired participant cannot be renamed", "operator_rename_participant", fields{"conversation": conversation, "name": "Spare", "new_name": "Reserve"})
	s.operator("a retired slot keeps its name", "operator_rename_participant", fields{"conversation": conversation, "name": "Tester", "new_name": "spare"})
	s.operator("show lists the new names and the rename events", "operator_show", fields{"conversation": conversation})
	s.operator("the human closes", "operator_close", fields{"conversation": conversation})
	s.operator("rename on a closed conversation", "operator_rename_participant", fields{"conversation": conversation, "name": "BUILDER", "new_name": "Closer"})
	s.member("rename_participant on a closed conversation", "rename_participant", fields{"token": lead, "name": "BUILDER", "new_name": "Closer"})
}
