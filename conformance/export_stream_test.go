//go:build conformance

package conformance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

// TestLargeOperatorExportTransfersOneSnapshot exercises the CLI transport over the daemon socket.
func TestLargeOperatorExportTransfersOneSnapshot(t *testing.T) {
	daemon := startDaemon(t)
	client := wire.NewOperatorClient(daemon.home)
	directory := t.TempDir()
	var created struct {
		Conversation string `json:"conversation"`
	}
	if err := client.Call(t.Context(), "operator_create", map[string]any{
		"directory": directory, "brief": "Export a long transcript", "lead": "Lead", "invitees": []string{"Worker"},
	}, &created); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("x", wire.MaxBodyLength-20)
	count := wire.MaxResponseBytes/len(body) + 1
	for index := range count {
		var posted any
		if err := client.Call(t.Context(), "operator_post", map[string]any{
			"directory": directory, "conversation": created.Conversation,
			"submission_id": fmt.Sprintf("note-%d", index), "body": fmt.Sprintf("%s %d", body, index),
		}, &posted); err != nil {
			t.Fatalf("post %d: %v", index, err)
		}
	}
	var exported struct {
		Conversation string `json:"conversation"`
		Files        []struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		} `json:"files"`
	}
	request := wire.ExportStreamRequest{Directory: directory, Conversation: created.Conversation, Stream: true}
	if err := client.Call(t.Context(), "operator_export", request, &exported); err != nil {
		t.Fatal(err)
	}
	if exported.Conversation != created.Conversation {
		t.Fatalf("export returned conversation %q", exported.Conversation)
	}
	for _, file := range exported.Files {
		if file.Path == "references/transcript.md" {
			if strings.Count(file.Content, body) != count || len(file.Content) <= wire.MaxResponseBytes {
				t.Fatal("the large transcript is incomplete")
			}
			return
		}
	}
	t.Fatal("the bundle has no transcript")
}
