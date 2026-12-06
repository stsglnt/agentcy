package conversation

import (
	"context"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/station"
	"github.com/witseko/agentcy/internal/wire"
)

// quietSampler reports a computer with plenty of free RAM and a quiet CPU.
type quietSampler struct{}

func (quietSampler) Sample(time.Time) station.Sample {
	return station.Sample{Load1: 2, Load5: 1.5, CPUUsedPercent: -1, TotalMB: 16384, AvailableMB: 8192}
}

// statusWithContext runs a member status in ctx and returns its result.
func statusWithContext(t *testing.T, ctx context.Context, handler *Handler, token string, now int64) wire.Value {
	t.Helper()
	outcome, err := handler.Member(ctx, &wire.Status{Workspace: testWorkspace, Token: token}, time.Unix(now, 0))
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	return outcome.Result
}

// lastKey returns the last member name of an object.
func lastKey(value wire.Value) string {
	keys := value.Keys()
	if len(keys) == 0 {
		return ""
	}
	return keys[len(keys)-1]
}

func TestOpenStatusCarriesTheStationAsItsLastField(t *testing.T) {
	handler := newTestHandler(t)
	lead := text(routedRoom(t, handler), "token")
	manager := station.NewManager(func() *station.Settings { return nil }, quietSampler{}, 16)
	ctx := core.WithStation(context.Background(), manager)

	result := statusWithContext(t, ctx, handler, lead, startUnix)
	if lastKey(result) != "station" {
		t.Fatalf("status keys %v, want station last", result.Keys())
	}
	got, _ := result.Get("station")
	want := manager.Snapshot(time.Unix(startUnix, 0))
	if got.Compact() != want.Compact() {
		t.Errorf("station %s, want %s", got.Compact(), want.Compact())
	}
	if budget, _ := got.Get("budget"); budget.Compact() != "12" {
		t.Errorf("budget %s, want 12 of 16 cores", budget.Compact())
	}
}

func TestStatusOmitsTheStationWithoutAManagerOrWhenClosed(t *testing.T) {
	handler := newTestHandler(t)
	lead := text(routedRoom(t, handler), "token")
	if _, found := statusWithContext(t, context.Background(), handler, lead, startUnix).Get("station"); found {
		t.Error("status without a station manager carries station")
	}
	mustMember(t, handler, &wire.Close{Workspace: testWorkspace, Token: lead}, startUnix+1)
	manager := station.NewManager(func() *station.Settings { return nil }, quietSampler{}, 16)
	ctx := core.WithStation(context.Background(), manager)
	if _, found := statusWithContext(t, ctx, handler, lead, startUnix+2).Get("station"); found {
		t.Error("the status of a closed conversation carries station")
	}
}
