//go:build conformance

package conformance

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"
)

// stationConfig fixes the station at 16 cores, so the budget is 12 and the default
// request is 6, and turns the RAM gate off, so the memory of the test machine cannot
// hold a run.
const stationConfig = `{"total_cores": 16, "memory_min_available_percent": 0}`

// stationLineTimeout bounds the wait for one station_run reply line.
const stationLineTimeout = 10 * time.Second

// stationRun is one station_run connection that stays open while the run holds or
// waits for cores.
type stationRun struct {
	s          *scenario
	connection net.Conn
	reader     *bufio.Reader
}

// startStationRun opens a connection, sends a station_run request and records its first
// reply line. The test closes the connection when it ends.
func (s *scenario) startStationRun(label string, request fields) *stationRun {
	s.t.Helper()
	full := fields{"action": "station_run"}
	for key, value := range request {
		full[key] = value
	}
	line, err := encodeRequest(full)
	if err != nil {
		s.t.Fatalf("%s: encode request: %v", label, err)
	}
	decoded, err := decodeOrdered(line)
	if err != nil {
		s.t.Fatalf("%s: decode own request: %v", label, err)
	}
	connection, err := net.DialTimeout("unix", s.daemon.socket, 5*time.Second)
	if err != nil {
		s.t.Fatalf("%s: connect: %v", label, err)
	}
	s.t.Cleanup(func() { _ = connection.Close() })
	if _, err := connection.Write(line); err != nil {
		s.t.Fatalf("%s: write request: %v", label, err)
	}
	run := &stationRun{s: s, connection: connection, reader: bufio.NewReader(connection)}
	run.record(label, formatJSON(s.normalizer.value(decoded, ""), false))
	return run
}

// next records the next reply line on the run's open connection.
func (run *stationRun) next(label string) reply {
	run.s.t.Helper()
	return run.record(label, "<same connection, no request>")
}

// record reads one reply line within stationLineTimeout and records it as a step.
func (run *stationRun) record(label, shownRequest string) reply {
	run.s.t.Helper()
	if err := run.connection.SetReadDeadline(time.Now().Add(stationLineTimeout)); err != nil {
		run.s.t.Fatalf("%s: set deadline: %v", label, err)
	}
	line, err := run.reader.ReadString('\n')
	if err != nil {
		run.s.t.Fatalf("%s: read reply: %v", label, err)
	}
	return run.s.record(label, shownRequest, strings.TrimSuffix(line, "\n"))
}

// stop closes the connection, which frees the run's grant or its place in the queue.
func (run *stationRun) stop() {
	_ = run.connection.Close()
}

// The station budget: with 16 cores two default runs get 6 cores each and fill the
// budget of 12, a third run waits at position 1, and closing the first connection grants
// it. operator_station shows the budget, the runs and the queue; the CPU, RAM, pressure,
// ages and processes of the test machine are placeholders.
func TestStationBudgetAndQueue(t *testing.T) {
	s := newScenario(t)
	for _, key := range []string{"pressure", "pressure_reasons", "cpu", "memory", "processes", "age_seconds", "waiting_seconds"} {
		s.normalizer.replaceKey(key, "<"+strings.ReplaceAll(key, "_", "-")+">")
	}
	writeSetting(s, "station.json", stationConfig, 0o600)
	first := s.startStationRun("a default run is granted 6 cores", fields{"label": "go test", "directory": s.directory})
	s.startStationRun("a second default run is granted 6 cores", fields{"cores": nil, "label": "cargo", "directory": s.directory, "reattach": false})
	third := s.startStationRun("a third run waits at position 1 for cores", fields{"label": "pytest", "directory": s.directory})
	s.send("operator_station shows the budget, the runs and the queue",
		deleteField(s.operatorRequest("operator_station", fields{}), "directory"))
	first.stop()
	third.next("closing the first connection grants the third run")
	s.send("operator_station shows the third run holding cores and an empty queue",
		deleteField(s.operatorRequest("operator_station", fields{}), "directory"))
}

// station_run rejects unknown fields and out-of-range values with one generic error and
// closes the connection; operator_station needs the operator key.
func TestStationRejections(t *testing.T) {
	s := newScenario(t)
	writeSetting(s, "station.json", stationConfig, 0o600)
	valid := func(changes fields) fields {
		request := fields{"action": "station_run", "label": "go test", "directory": s.directory}
		for key, value := range changes {
			request[key] = value
		}
		return request
	}
	s.send("zero cores are rejected", valid(fields{"cores": 0}))
	s.send("more than 1024 cores are rejected", valid(fields{"cores": 1025}))
	s.send("fractional cores are rejected", valid(fields{"cores": 1.5}))
	s.send("a missing label is rejected", deleteField(valid(fields{}), "label"))
	s.send("an empty label is rejected", valid(fields{"label": ""}))
	s.send("a label over 64 characters is rejected", valid(fields{"label": strings.Repeat("l", 65)}))
	s.send("a missing directory is rejected", deleteField(valid(fields{}), "directory"))
	s.send("a relative directory is rejected", valid(fields{"directory": "relative/folder"}))
	s.send("a directory with a control character is rejected", valid(fields{"directory": "/work/a\nb"}))
	s.send("a reattach that is not a boolean word is rejected", valid(fields{"reattach": "maybe"}))
	s.send("a workspace field is rejected", valid(fields{"workspace": s.workspace}))
	s.send("a token field is rejected", valid(fields{"token": "member-token"}))
	station := deleteField(s.operatorRequest("operator_station", fields{}), "directory")
	s.send("operator_station without the key is rejected", deleteField(copyFields(station), "key"))
	wrongKey := copyFields(station)
	wrongKey["key"] = "wrong"
	s.send("operator_station with a wrong key is rejected", wrongKey)
	extra := copyFields(station)
	extra["directory"] = s.directory
	s.send("operator_station with a directory is rejected", extra)
}
