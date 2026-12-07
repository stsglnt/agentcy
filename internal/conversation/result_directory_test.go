package conversation

import (
	"context"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// directoryResults is the create, join and status results of one conversation.
type directoryResults struct {
	create wire.Value
	join   wire.Value
	status wire.Value
}

// createJoinAndStatus creates a conversation with directory, joins its worker slot, and
// reads the worker's status.
func (test directoryTest) createJoinAndStatus(t *testing.T, directory *string) directoryResults {
	t.Helper()
	member := func(request wire.Request) wire.Value {
		t.Helper()
		outcome, err := test.handler.Member(context.Background(), request, time.Unix(startUnix, 0))
		if err != nil {
			t.Fatal(err)
		}
		return outcome.Result
	}
	created := member(&wire.Create{
		Workspace: test.workspace, Brief: "Folder check", Initiator: "Lead",
		Invitees: []wire.Slot{{Name: "Worker"}}, Directory: directory,
	})
	joined := member(&wire.Join{Workspace: test.workspace, Code: text(created, "invitations", "Worker")})
	current := member(&wire.Status{Workspace: test.workspace, Token: text(joined, "token")})
	return directoryResults{create: created, join: joined, status: current}
}

func TestResultsReturnTheStoredFolder(t *testing.T) {
	test := newDirectoryTest(t)
	results := test.createJoinAndStatus(t, &test.alias)
	for name, result := range map[string]wire.Value{"create": results.create, "join": results.join, "status": results.status} {
		if got := text(result, "directory"); got != test.checkout {
			t.Errorf("%s directory = %q, want %q", name, got, test.checkout)
		}
	}
}

func TestResultsOmitTheFolderWhenNoneIsStored(t *testing.T) {
	test := newDirectoryTest(t)
	results := test.createJoinAndStatus(t, nil)
	for name, result := range map[string]wire.Value{"create": results.create, "join": results.join, "status": results.status} {
		if result.Has("directory") {
			t.Errorf("%s result has directory %v, want none", name, field(result, "directory"))
		}
	}
}
