package core

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/witseko/agentcy/internal/station"
	"github.com/witseko/agentcy/internal/wire"
)

// stationPollInterval is how often a waiting station run asks the manager to check the
// RAM gate again. The timer exists only while that run waits.
const stationPollInterval = 2 * time.Second

// stationProcessLimit is the number of processes that operator_station lists.
const stationProcessLimit = 15

// The states of a station_run reply line.
const (
	stationStateQueued  = "queued"
	stationStateGranted = "granted"
)

type stationContextKey struct{}

// WithStation attaches the station manager to ctx, so a conversation status can show it.
// The daemon attaches its manager to every request; store tests attach their own.
func WithStation(ctx context.Context, manager *station.Manager) context.Context {
	return context.WithValue(ctx, stationContextKey{}, manager)
}

// StationFromContext returns the station manager when ctx runs inside the daemon, or nil
// in standalone store tests.
func StationFromContext(ctx context.Context) *station.Manager {
	manager, _ := ctx.Value(stationContextKey{}).(*station.Manager)
	return manager
}

// serveStationRun holds one station run on its connection. It sends a queued line while
// the run waits and the granted line once, then keeps the connection open and silent
// until the client closes it or the daemon drains. The grant or the place in the queue is
// always released when it returns.
func (server *server) serveStationRun(ctx context.Context, connection net.Conn, request *wire.StationRun) {
	manager := server.settings.station
	ticket, err := manager.Request(stationSpec(request), server.settings.now())
	if err != nil {
		_ = connection.SetWriteDeadline(time.Now().Add(requestTimeout))
		_ = wire.WriteLine(connection, server.stationFailure(err))
		return
	}
	defer func() { manager.Release(ticket, server.settings.now()) }()
	if err := connection.SetDeadline(time.Time{}); err != nil {
		return
	}
	peerGone := make(chan struct{})
	go func() {
		defer close(peerGone)
		// The client sends nothing more; end of input or an error means it is gone.
		_, _ = io.Copy(io.Discard, connection)
	}()
	defer func() {
		_ = connection.Close()
		<-peerGone
	}()
	if !server.awaitGrant(ctx, connection, ticket, peerGone) {
		return
	}
	select {
	case <-peerGone:
	case <-server.draining:
	case <-ctx.Done():
	}
}

// awaitGrant writes the queued lines and the granted line of ticket. It reports false
// when the client left, the daemon drains, or a write failed before the grant was sent.
func (server *server) awaitGrant(ctx context.Context, connection net.Conn, ticket *station.Ticket, peerGone <-chan struct{}) bool {
	select {
	case grant := <-ticket.Granted():
		return writeStationResult(connection, grantedResult(grant)) == nil
	default:
	}
	poll := time.NewTicker(stationPollInterval)
	defer poll.Stop()
	var sent station.Position
	for {
		position := ticket.Position()
		if position.Position > 0 && (position.Position != sent.Position || position.Reason != sent.Reason) {
			if writeStationResult(connection, queuedResult(position)) != nil {
				return false
			}
			sent = position
		}
		select {
		case grant := <-ticket.Granted():
			return writeStationResult(connection, grantedResult(grant)) == nil
		case <-ticket.Changed():
		case <-poll.C:
			server.settings.station.Poll(server.settings.now())
		case <-peerGone:
			return false
		case <-server.draining:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// stationSpec turns a validated station_run into the manager's request.
func stationSpec(request *wire.StationRun) station.RunSpec {
	spec := station.RunSpec{Label: request.Label, Directory: request.Directory, Reattach: request.Reattach}
	if request.Cores != nil {
		spec.Cores = int(*request.Cores)
	}
	return spec
}

// stationFailure encodes the error line of a refused station run. Only the action name is
// logged, never the label or the folder.
func (server *server) stationFailure(err error) []byte {
	if errors.Is(err, station.ErrTooManyRuns) {
		return errorReply(station.ErrTooManyRuns.Error())
	}
	server.settings.logger.Printf("%s (action station_run)", coreOperationFailed)
	return errorReply(coreOperationFailed)
}

// queuedResult encodes the place of a waiting run.
func queuedResult(position station.Position) wire.Value {
	result := wire.NewObject()
	result.Set("state", wire.TextValue(stationStateQueued))
	result.Set("position", wire.IntValue(int64(position.Position)))
	result.Set("reason", wire.TextValue(position.Reason))
	result.Set("cores", wire.IntValue(int64(position.Cores)))
	result.Set("budget", wire.IntValue(int64(position.Budget)))
	result.Set("granted", wire.IntValue(int64(position.Granted)))
	return result
}

// grantedResult encodes a run's grant.
func grantedResult(grant station.Grant) wire.Value {
	result := wire.NewObject()
	result.Set("state", wire.TextValue(stationStateGranted))
	result.Set("cores", wire.IntValue(int64(grant.Cores)))
	result.Set("nice", wire.IntValue(int64(grant.Nice)))
	return result
}

// writeStationResult writes {"result": result} as one line within requestTimeout.
func writeStationResult(connection net.Conn, result wire.Value) error {
	if err := connection.SetWriteDeadline(time.Now().Add(requestTimeout)); err != nil {
		return err
	}
	reply := wire.NewObject()
	reply.Set("result", result)
	return wire.WriteLine(connection, []byte(reply.Compact()))
}

// stationStatus answers operator_station: the station snapshot with the busiest
// processes appended. A failed process listing gives an empty list, not an error.
func (server *server) stationStatus(ctx context.Context, now time.Time) wire.Value {
	result := server.settings.station.Snapshot(now)
	processes, err := station.TopProcesses(ctx, stationProcessLimit)
	if err != nil {
		processes = []station.Process{}
	}
	result.Set("processes", station.ProcessesValue(processes))
	return result
}
