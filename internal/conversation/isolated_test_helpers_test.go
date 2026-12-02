package conversation

import (
	"context"
	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/wire"
	"io"
	"log"
	"testing"
	"time"
)

func int64Ptr(value int64) *int64 { return &value }

func stringPtr(value string) *string { return &value }

// newTestHandler creates a standalone Handler backed by a fresh temp data directory.
func newTestHandler(t *testing.T) *Handler {
	t.Helper()
	return NewHandler(newTestShared(t, t.TempDir(), log.New(io.Discard, "", 0)), nil, nil)
}

// mustMember runs a Member request on handler and fails the test on error.
func mustMember(t *testing.T, handler *Handler, request wire.Request, now int64) core.Outcome {
	t.Helper()
	outcome, err := handler.Member(context.Background(), request, time.Unix(now, 0))
	if err != nil {
		t.Fatalf("%s failed: %v", request.Action(), err)
	}
	return outcome
}

// messageIDs extracts message IDs from a read or join result's "messages" list.
func messageIDs(result wire.Value) []int64 {
	list, _ := result.Get("messages")
	ids := make([]int64, 0, len(list.Items))
	for _, item := range list.Items {
		idField, _ := item.Get("id")
		id, _ := idField.IntOf()
		ids = append(ids, id)
	}
	return ids
}

// messageBodies extracts message bodies from a read or join result's "messages" list.
func messageBodies(result wire.Value) []string {
	list, _ := result.Get("messages")
	bodies := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		bodyField, _ := item.Get("body")
		bodies = append(bodies, bodyField.StringOf())
	}
	return bodies
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
