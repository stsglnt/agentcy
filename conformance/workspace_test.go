//go:build conformance

package conformance

import (
	"os"
	"path/filepath"
	"testing"
)

// From the former Python core's storage/database.py and test_status.py: in a git repository the
// workspace key is the SHA-256 of the resolved common git directory, so a subdirectory and
// a linked worktree share the store. A join code reaches its store with any key.
func TestGitWorkspaceKey(t *testing.T) {
	s := newGitScenario(t)
	runGit(t, s.directory, "-c", "user.name=Conformance", "-c", "user.email=conformance@example.invalid",
		"commit", "-q", "--allow-empty", "-m", "init")
	subdirectory := filepath.Join(s.directory, "sub", "dir")
	if err := os.MkdirAll(subdirectory, 0o700); err != nil {
		t.Fatalf("make subdirectory: %v", err)
	}
	linked := filepath.Join(filepath.Dir(s.directory), "linked")
	runGit(t, s.directory, "worktree", "add", "-q", linked)
	created := s.operator("human creates from the main checkout", "operator_create", fields{"brief": "Git workspace", "lead": "Lead", "invitees": []any{"Worker"}})
	s.member("lead joins with the key of the common git directory", "join", fields{"code": created.invitationCode("Lead")})
	s.operator("list from a subdirectory", "operator_list", fields{"directory": subdirectory})
	s.operator("list from a linked worktree", "operator_list", fields{"directory": linked})
	s.member("the worker joins with the key of the checkout path", "join", fields{
		"code": created.invitationCode("Worker"), "workspace": sha256Hex(resolvePath(t, s.directory)),
	})
}

// From test_status.py: a token works with the key of another workspace, and a plain
// directory's key is the SHA-256 of its resolved path, symlinks included.
func TestPlainWorkspaceKey(t *testing.T) {
	s := newScenario(t)
	other := plainWorkspace(t, s.normalizer, "<other-checkout>")
	link := filepath.Join(shortTempDir(t, "agentcy-link-"), "checkout")
	if err := os.Symlink(s.directory, link); err != nil {
		t.Fatalf("make symlink: %v", err)
	}
	s.normalizer.addLiteral(link, "<checkout-symlink>")
	created := s.operator("human creates", "operator_create", fields{"brief": "Plain workspace", "lead": "Lead", "invitees": []any{"Worker"}})
	lead := s.member("lead joins", "join", fields{"code": created.invitationCode("Lead")}).text("token")
	s.operator("list through a symlink to the checkout", "operator_list", fields{"directory": link})
	s.member("status in the right workspace", "status", fields{"token": lead})
	s.member("status with another workspace key finds the token's store", "status", fields{"token": lead, "workspace": other.workspace})
	s.operator("list in the other checkout", "operator_list", fields{"directory": other.directory})
	s.member("a chat in the other workspace creates its own conversation", "create", fields{
		"workspace": other.workspace, "brief": "Other", "initiator": "Lead", "invitees": []any{"Worker"},
	})
	s.operator("list in the other checkout shows it", "operator_list", fields{"directory": other.directory})
	s.operator("list in the first checkout is unchanged", "operator_list", fields{})
}

// Requests with all cover every store: lists and search from another folder find a
// conversation of the first folder, with that folder. Without all they keep to the
// checkout's store, and an open conversation stays unknown to tokenless reads.
func TestAllFoldersLists(t *testing.T) {
	s := newScenario(t)
	other := plainWorkspace(t, s.normalizer, "<other-checkout>")
	created := s.operator("human creates in the first folder", "operator_create", fields{"brief": "Upload limits", "lead": "Lead", "invitees": []any{"Worker"}})
	conversation := created.text("conversation")
	s.operator("human closes it", "operator_close", fields{"conversation": conversation})
	s.operator("human archives it", "operator_archive", fields{"conversation": conversation, "archived": true})
	openOther := s.member("a chat in the other folder creates a conversation", "create", fields{
		"workspace": other.workspace, "directory": other.directory, "brief": "Other work", "initiator": "Lead", "invitees": []any{"Worker"},
	}).text("conversation")

	s.operator("archived list of the other folder is empty", "operator_list", fields{"directory": other.directory, "archived": true})
	s.operator("archived list of every folder shows the first folder's conversation", "operator_list", fields{"directory": other.directory, "archived": true, "all": true})
	s.operator("search in the other folder finds nothing", "operator_search", fields{"directory": other.directory, "query": "upload"})
	s.operator("search in every folder finds the first folder's brief", "operator_search", fields{"directory": other.directory, "query": "upload", "all": true})
	s.operator("show from the other folder finds the conversation", "operator_show", fields{"directory": other.directory, "conversation": conversation})

	s.member("list_closed in the other folder is empty", "list_closed", fields{"workspace": other.workspace})
	s.member("list_closed with all shows the first folder's conversation", "list_closed", fields{"workspace": other.workspace, "all": true})
	s.member("read_closed in the other folder does not find it", "read_closed", fields{"workspace": other.workspace, "conversation": conversation})
	s.member("read_closed with all reads it", "read_closed", fields{"workspace": other.workspace, "conversation": conversation, "all": true})
	s.member("read_closed with all keeps an open conversation private", "read_closed", fields{"conversation": openOther, "all": true})
}

// operator_stores lists each store with its folder, conversation count and last activity,
// the most recently active first. It takes no directory.
func TestOperatorStores(t *testing.T) {
	s := newScenario(t)
	other := plainWorkspace(t, s.normalizer, "<other-checkout>")
	stores := func(label string) {
		request := s.operatorRequest("operator_stores", fields{})
		delete(request, "directory")
		s.send(label, request)
	}
	stores("no stores yet")
	created := s.operator("human creates", "operator_create", fields{"brief": "Stores", "lead": "Lead", "invitees": []any{"Worker"}})
	s.operator("human posts", "operator_post", fields{"conversation": created.text("conversation"), "submission_id": "s1", "body": "Hello"})
	s.member("a failed join in the other folder leaves an empty store", "join", fields{"workspace": other.workspace, "code": "AAAAAAAAAAAAAAAAAAAAAA"})
	stores("one store with a folder and one empty store")
	s.operator("operator_stores rejects a directory", "operator_stores", fields{})
}
