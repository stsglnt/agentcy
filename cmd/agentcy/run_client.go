package main

// This file holds the `station_run` wire client and background grant holder for
// `agentcy run`: acquiring a grant (with queue updates and retry), holding the socket
// open while the child runs, and reattaching if the core restarts.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/witseko/agentcy/internal/station"
	"github.com/witseko/agentcy/internal/wire"
)

// The texts and limits of the station_run reply lines (see internal/core/station.go).
const (
	stationReplyQueued   = "queued"
	stationReplyGranted  = "granted"
	maxStationReplyBytes = 64 * 1024
	// maxRunNice is the largest nice value a grant may carry.
	maxRunNice = 19
)

// grantOutcome is how the wait for a grant ended.
type grantOutcome int

const (
	outcomeGranted grantOutcome = iota
	outcomeTimedOut
	// outcomeRetry is a malformed or unknown reply, or a connection that closed while
	// queued: the wrapper connects once more.
	outcomeRetry
	// outcomeFailOpen runs the command without a grant.
	outcomeFailOpen
)

// grantResult is the end of the wait for a grant.
type grantResult struct {
	outcome grantOutcome
	cores   int
	nice    int
	// failure says why the run has no grant, for the fail open warning.
	failure string
	// connection belongs to a granted run and stays open while it runs.
	connection io.ReadWriteCloser
}

// acquireGrant asks the core for a grant, connecting once more after a reply that the
// wrapper cannot use. It returns outcomeGranted, outcomeTimedOut, or outcomeFailOpen.
func acquireGrant(dependencies runDependencies, request wire.StationRun, deadline <-chan time.Time) grantResult {
	failure := "station not reachable"
	for range 2 {
		connection, err := dependencies.connect(context.Background())
		if err != nil {
			return grantResult{outcome: outcomeFailOpen, failure: "station not reachable"}
		}
		result := requestGrant(connection, request, deadline, dependencies)
		if result.outcome != outcomeRetry {
			return result
		}
		failure = result.failure
	}
	return grantResult{outcome: outcomeFailOpen, failure: failure}
}

// requestGrant sends request on connection and waits for the grant. The connection is
// closed unless the run is granted.
func requestGrant(connection io.ReadWriteCloser, request wire.StationRun, deadline <-chan time.Time, dependencies runDependencies) grantResult {
	if err := wire.WriteLine(connection, []byte(wire.Encode(&request).Compact())); err != nil {
		connection.Close()
		return grantResult{outcome: outcomeRetry, failure: "station connection failed"}
	}
	stop := make(chan struct{})
	replies := readStationReplies(connection, stop)
	waiter := grantWaiter{stderr: dependencies.stderr, reminderInterval: dependencies.reminderInterval}
	result := waiter.await(replies, deadline)
	close(stop)
	if result.outcome != outcomeGranted {
		connection.Close()
		return result
	}
	result.connection = connection
	return result
}

// parsedReply is one decoded reply line or a read/parse error from the station connection.
type parsedReply struct {
	reply stationReply
	err   error
}

// readStationReplies reads station_run reply lines until a terminal (non-queued) reply,
// EOF, or stop. Stopping on the first terminal reply leaves connection idle for holdGrant.
func readStationReplies(reader io.Reader, stop <-chan struct{}) <-chan parsedReply {
	replies := make(chan parsedReply, 1)
	buffered := bufio.NewReader(reader)
	go func() {
		defer close(replies)
		for {
			line, err := wire.ReadLine(buffered, maxStationReplyBytes)
			if err != nil {
				return
			}
			reply, parseErr := parseStationReply(line)
			select {
			case replies <- parsedReply{reply: reply, err: parseErr}:
			case <-stop:
				return
			}
			if parseErr != nil || reply.failure != "" || reply.state != stationReplyQueued {
				return
			}
		}
	}()
	return replies
}

// stationReply is one decoded station_run reply line.
type stationReply struct {
	state    string
	position int64
	reason   string
	budget   int64
	granted  int64
	cores    int64
	nice     int64
	// failure is the core's error text, or "" for a result.
	failure string
}

// parseStationReply decodes {"result": {...}} or {"error": "..."}.
func parseStationReply(line []byte) (stationReply, error) {
	response, err := wire.Parse(line)
	if err != nil || response.Kind != wire.Object {
		return stationReply{}, wire.ErrInvalidResponse
	}
	if failure, found := response.Get("error"); found {
		return stationReply{failure: failure.StringOf()}, nil
	}
	result, found := response.Get("result")
	if !found || result.Kind != wire.Object {
		return stationReply{}, wire.ErrInvalidResponse
	}
	reply := stationReply{}
	if state, found := result.Get("state"); found {
		reply.state = state.StringOf()
	}
	if reason, found := result.Get("reason"); found {
		reply.reason = reason.StringOf()
	}
	reply.position = intMember(result, "position")
	reply.budget = intMember(result, "budget")
	reply.granted = intMember(result, "granted")
	reply.cores = intMember(result, "cores")
	reply.nice = intMember(result, "nice")
	return reply, nil
}

// intMember returns the integer member key of object, or 0.
func intMember(object wire.Value, key string) int64 {
	member, found := object.Get(key)
	if !found {
		return 0
	}
	number, _ := member.IntOf()
	return number
}

// grantWaiter prints the waiting line while a run waits for its grant.
type grantWaiter struct {
	stderr           io.Writer
	reminderInterval time.Duration
}

// await reads reply lines until the grant, a reply that ends the wait, or the deadline.
func (waiter grantWaiter) await(replies <-chan parsedReply, deadline <-chan time.Time) grantResult {
	reminder := time.NewTicker(waiter.reminderInterval)
	defer reminder.Stop()
	var queued *stationReply
	for {
		select {
		case incoming, open := <-replies:
			if !open {
				return grantResult{outcome: outcomeRetry, failure: "station connection closed"}
			}
			if incoming.err != nil {
				return grantResult{outcome: outcomeRetry, failure: "station sent an unreadable reply"}
			}
			reply := incoming.reply
			if reply.failure != "" || reply.state != stationReplyQueued {
				return replyOutcome(reply)
			}
			queued = &reply
			fmt.Fprintln(waiter.stderr, waitingLine(reply))
			reminder.Reset(waiter.reminderInterval)
		case <-reminder.C:
			if queued != nil {
				fmt.Fprintln(waiter.stderr, waitingLine(*queued))
			}
		case <-deadline:
			return grantResult{outcome: outcomeTimedOut}
		}
	}
}

// replyOutcome maps a reply that ends the wait: a grant, an error, or an unknown state.
func replyOutcome(reply stationReply) grantResult {
	switch {
	case reply.failure == station.ErrTooManyRuns.Error():
		return grantResult{outcome: outcomeFailOpen, failure: "station has too many runs"}
	case strings.HasPrefix(reply.failure, wire.InvalidArguments):
		return grantResult{outcome: outcomeFailOpen, failure: "station refused the request"}
	case reply.failure != "":
		return grantResult{outcome: outcomeRetry, failure: "station failed"}
	case reply.state == stationReplyGranted && reply.cores >= 1 && reply.cores <= wire.MaxStationCores &&
		reply.nice >= 0 && reply.nice <= maxRunNice:
		return grantResult{outcome: outcomeGranted, cores: int(reply.cores), nice: int(reply.nice)}
	default:
		return grantResult{outcome: outcomeRetry, failure: "station sent an unreadable reply"}
	}
}

// waitingLine is the line the wrapper prints to stderr while it waits, for example
// "agentcy run: waiting for 6 cores, position 2, 12 of 12 in use (reason: cores)".
func waitingLine(reply stationReply) string {
	wanted := "cores"
	if reply.cores > 0 {
		wanted = coreCount(int(reply.cores))
	}
	return fmt.Sprintf("agentcy run: waiting for %s, position %d, %d of %d in use (reason: %s)",
		wanted, reply.position, reply.granted, reply.budget, cleanCell(reply.reason))
}

// coreCount names a number of cores in words, "1 core" or "6 cores".
func coreCount(cores int) string {
	if cores == 1 {
		return "1 core"
	}
	return fmt.Sprintf("%d cores", cores)
}

// holdGrant keeps the grant's connection open while the command runs. When the core
// closes it, for example because the core stopped, it connects again with reattach set
// so the new core counts the run. The returned function closes the connection and waits
// until the holder has stopped.
func holdGrant(dependencies runDependencies, request wire.StationRun, grantedCores int, connection io.ReadWriteCloser) func() {
	ctx, cancel := context.WithCancel(context.Background())
	reattach := request
	cores := int64(grantedCores)
	reattach.Cores, reattach.Reattach = &cores, true
	holder := grantHolder{connect: dependencies.connect, request: reattach, pause: dependencies.reattachPause}
	done := make(chan struct{})
	go func() {
		defer close(done)
		holder.hold(ctx, connection)
	}()
	return func() {
		cancel()
		<-done
	}
}

// grantHolder holds a grant and reattaches it after the connection closes.
type grantHolder struct {
	connect stationConnector
	request wire.StationRun
	pause   time.Duration
}

// hold waits until ctx ends, reconnecting each time the connection closes. It gives up
// when the core refuses the reattach or every reconnect attempt fails: the command keeps
// running without a grant.
func (holder grantHolder) hold(ctx context.Context, connection io.ReadWriteCloser) {
	for {
		peerClosed := waitForDisconnect(ctx, connection)
		connection.Close()
		if !peerClosed {
			return
		}
		connection = holder.reconnect(ctx)
		if connection == nil {
			return
		}
	}
}

// waitForDisconnect waits until connection reaches EOF (returns true) or ctx ends
// (closes connection, waits for the reader to exit, and returns false).
func waitForDisconnect(ctx context.Context, connection io.ReadWriteCloser) bool {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_, _ = io.Copy(io.Discard, connection)
	}()
	select {
	case <-ctx.Done():
		_ = connection.Close()
		<-closed
		return false
	case <-closed:
		return true
	}
}

// reconnect sends the reattach request on a new connection and verifies the core's
// granted reply, trying up to reattachAttempts times with a pause before each. It returns
// nil when ctx ends, the core terminally refuses the request, or every attempt fails.
func (holder grantHolder) reconnect(ctx context.Context) io.ReadWriteCloser {
	line := []byte(wire.Encode(&holder.request).Compact())
	for range reattachAttempts {
		timer := time.NewTimer(holder.pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		connection, err := holder.connect(ctx)
		if err != nil {
			continue
		}
		outcome := confirmReattach(ctx, connection, line)
		if outcome == outcomeGranted {
			return connection
		}
		connection.Close()
		if outcome == outcomeFailOpen || ctx.Err() != nil {
			return nil
		}
	}
	return nil
}

// confirmReattach writes line and reads one reply line, unblocking if ctx is cancelled.
func confirmReattach(ctx context.Context, connection io.ReadWriteCloser, line []byte) grantOutcome {
	if err := wire.WriteLine(connection, line); err != nil {
		return outcomeRetry
	}
	stopWatch := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stopWatch()
	replyLine, err := wire.ReadLine(bufio.NewReader(connection), maxStationReplyBytes)
	if err != nil {
		return outcomeRetry
	}
	reply, err := parseStationReply(replyLine)
	if err != nil {
		return outcomeRetry
	}
	return replyOutcome(reply).outcome
}
