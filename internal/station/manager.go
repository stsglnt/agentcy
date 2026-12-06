package station

import (
	"errors"
	"sync"
	"time"
)

// The bounds of the manager: running grants and waiting requests.
const (
	maxRunning = 64
	maxWaiting = 64
)

// The reasons a waiting request or pressure alert gives.
const (
	ReasonCores  = "cores"
	ReasonCPU    = "cpu"
	ReasonMemory = "memory"
)

// ErrTooManyRuns is returned by Request when 64 runs already hold grants or 64 wait.
var ErrTooManyRuns = errors.New("Too many station runs")

// RunSpec is one request for cores.
type RunSpec struct {
	// Cores is the requested core count; 0 or less means the default request.
	Cores int
	// Label and Directory describe the run in snapshots.
	Label, Directory string
	// Reattach marks a run that was already running under a core that stopped. It is
	// counted at once, even over budget.
	Reattach bool
}

// Grant is the permission to run with Cores cores at nice level Nice.
type Grant struct {
	Cores int
	Nice  int
}

// Position is a waiting request's place in the queue.
type Position struct {
	// Position counts from 1 at the queue head.
	Position int
	// Reason is ReasonCores or ReasonMemory.
	Reason string
	// Cores is the request after the default and the clamp: the cores the run waits for.
	Cores   int
	Budget  int
	Granted int
}

// ticketState is the life stage of a Ticket.
type ticketState int

const (
	ticketWaiting ticketState = iota
	ticketRunning
	ticketReleased
)

// Ticket is one request's handle. Its fields are guarded by the manager's mutex.
type Ticket struct {
	manager   *Manager
	cores     int
	label     string
	directory string
	state     ticketState
	queuedAt  time.Time
	startedAt time.Time
	position  Position
	granted   chan Grant
	changed   chan struct{}
}

// Granted receives once when the request is granted. It is already filled when the
// grant happened inside Request.
func (ticket *Ticket) Granted() <-chan Grant {
	return ticket.granted
}

// Position returns the current queue position; it is zero once granted.
func (ticket *Ticket) Position() Position {
	ticket.manager.mutex.Lock()
	defer ticket.manager.mutex.Unlock()
	return ticket.position
}

// Changed signals when the queue position or the reason changed.
func (ticket *Ticket) Changed() <-chan struct{} {
	return ticket.changed
}

// Manager holds the station's core budget and its strict FIFO queue. It is safe for
// concurrent use.
type Manager struct {
	settings      func() *Settings
	sampler       Sampler
	detectedCores int

	mutex   sync.Mutex
	running []*Ticket
	waiting []*Ticket
	// memoryWaitSince is when the queue head began to wait on the RAM gate while no run
	// held a grant; zero otherwise.
	memoryWaitSince time.Time
}

// NewManager returns a manager. settings is read on every decision and may return nil
// for the defaults; cores is the detected core count (runtime.NumCPU).
func NewManager(settings func() *Settings, sampler Sampler, cores int) *Manager {
	return &Manager{settings: settings, sampler: sampler, detectedCores: cores}
}

// limits are the effective values of the settings for this station.
type limits struct {
	cores, budget, defaultCores, maxPerRun, nice int
	memoryMinPercent, memoryAlertPercent         int
	loadAlertPercent                             int
	memoryGateMaxWait                            time.Duration
}

// resolveLimits turns settings (nil for the defaults) and the detected core count into
// effective values.
func resolveLimits(settings *Settings, detectedCores int) limits {
	if settings == nil {
		settings = DefaultSettings()
	}
	cores := max(detectedCores, 1)
	if settings.TotalCores > 0 {
		cores = settings.TotalCores
	}
	reserve := settings.ReserveCores
	if reserve < 0 {
		reserve = max(2, cores/4)
	}
	budget := max(cores-reserve, 1)
	maxPerRun := budget
	if settings.MaxCoresPerRun > 0 {
		maxPerRun = min(settings.MaxCoresPerRun, budget)
	}
	defaultCores := (budget + 1) / 2
	if settings.DefaultCores > 0 {
		defaultCores = settings.DefaultCores
	}
	return limits{
		cores:              cores,
		budget:             budget,
		defaultCores:       min(defaultCores, maxPerRun),
		maxPerRun:          maxPerRun,
		nice:               settings.Nice,
		memoryMinPercent:   settings.MemoryMinAvailablePercent,
		memoryAlertPercent: settings.MemoryAlertPercent,
		loadAlertPercent:   settings.LoadAlertPercent,
		memoryGateMaxWait:  time.Duration(settings.MemoryGateMaxWaitSeconds) * time.Second,
	}
}

// limits returns the effective values of the current settings.
func (manager *Manager) limits() limits {
	return resolveLimits(manager.settings(), manager.detectedCores)
}

// requestCores applies the default request and the clamp to a requested core count.
func (limits limits) requestCores(requested int) int {
	if requested <= 0 {
		requested = limits.defaultCores
	}
	return max(1, min(requested, limits.maxPerRun))
}

// Request queues spec, or grants it at once when it is first in line and fits. A
// Reattach request is granted at once even over budget. It returns ErrTooManyRuns at
// the 64 running or 64 waiting bound.
func (manager *Manager) Request(spec RunSpec, now time.Time) (*Ticket, error) {
	limits := manager.limits()
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	ticket := &Ticket{
		manager:   manager,
		cores:     limits.requestCores(spec.Cores),
		label:     spec.Label,
		directory: spec.Directory,
		queuedAt:  now,
		granted:   make(chan Grant, 1),
		changed:   make(chan struct{}, 1),
	}
	if spec.Reattach {
		if len(manager.running) >= maxRunning {
			return nil, ErrTooManyRuns
		}
		manager.grantLocked(ticket, limits, now)
		return ticket, nil
	}
	if len(manager.waiting) >= maxWaiting {
		return nil, ErrTooManyRuns
	}
	manager.waiting = append(manager.waiting, ticket)
	manager.admitLocked(limits, now)
	return ticket, nil
}

// Poll re-evaluates the queue head: the RAM gate and its maximum wait.
func (manager *Manager) Poll(now time.Time) {
	limits := manager.limits()
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	manager.admitLocked(limits, now)
}

// Release frees a grant or removes a waiter, then admits what now fits. It is
// idempotent and accepts nil.
func (manager *Manager) Release(ticket *Ticket, now time.Time) {
	if ticket == nil {
		return
	}
	limits := manager.limits()
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	switch ticket.state {
	case ticketRunning:
		manager.running = removeTicket(manager.running, ticket)
	case ticketWaiting:
		manager.waiting = removeTicket(manager.waiting, ticket)
	default:
		return
	}
	ticket.state = ticketReleased
	manager.admitLocked(limits, now)
}

// Busy reports whether any run holds a grant or waits.
func (manager *Manager) Busy() bool {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	return len(manager.running) > 0 || len(manager.waiting) > 0
}

// removeTicket returns tickets without ticket, keeping the order.
func removeTicket(tickets []*Ticket, ticket *Ticket) []*Ticket {
	for index, candidate := range tickets {
		if candidate == ticket {
			return append(tickets[:index], tickets[index+1:]...)
		}
	}
	return tickets
}

// grantedLocked returns the cores held by running tickets.
func (manager *Manager) grantedLocked() int {
	total := 0
	for _, ticket := range manager.running {
		total += ticket.cores
	}
	return total
}

// grantLocked moves ticket to the running list and sends its grant.
func (manager *Manager) grantLocked(ticket *Ticket, limits limits, now time.Time) {
	ticket.state = ticketRunning
	ticket.startedAt = now
	ticket.position = Position{}
	manager.running = append(manager.running, ticket)
	ticket.granted <- Grant{Cores: ticket.cores, Nice: limits.nice}
}

// admitLocked grants queue heads in order while they fit and the RAM gate lets them
// through. The head blocks everyone behind it (head-of-line blocking), so a large
// request cannot starve. Then it updates every waiter's position.
func (manager *Manager) admitLocked(limits limits, now time.Time) {
	reason := ""
	var sample *Sample
	for len(manager.waiting) > 0 {
		head := manager.waiting[0]
		if len(manager.running) >= maxRunning || manager.grantedLocked()+head.cores > limits.budget {
			reason = ReasonCores
			manager.memoryWaitSince = time.Time{}
			break
		}
		if limits.memoryMinPercent > 0 {
			if sample == nil {
				reading := manager.sampler.Sample(now)
				sample = &reading
			}
			if belowMemoryGate(*sample, limits) && !manager.memoryWaitOverLocked(limits, now) {
				reason = ReasonMemory
				break
			}
		}
		manager.memoryWaitSince = time.Time{}
		manager.waiting = manager.waiting[1:]
		manager.grantLocked(head, limits, now)
	}
	manager.updatePositionsLocked(limits, reason)
}

// memoryWaitOverLocked reports whether the RAM gate has held the head long enough. With
// a grant held the gate waits without limit, because releases will free memory. With
// none held it waits limits.memoryGateMaxWait and then admits one run, because memory
// used outside agentcy is only measured.
func (manager *Manager) memoryWaitOverLocked(limits limits, now time.Time) bool {
	if len(manager.running) > 0 {
		manager.memoryWaitSince = time.Time{}
		return false
	}
	if manager.memoryWaitSince.IsZero() {
		manager.memoryWaitSince = now
	}
	return now.Sub(manager.memoryWaitSince) >= limits.memoryGateMaxWait
}

// belowMemoryGate reports whether available RAM is under the gate or the operating
// system reports critical memory pressure. An unknown total never closes the gate.
func belowMemoryGate(sample Sample, limits limits) bool {
	if limits.memoryMinPercent <= 0 {
		return false
	}
	if sample.MemoryCritical {
		return true
	}
	return sample.TotalMB > 0 && sample.AvailableMB*100 < int64(limits.memoryMinPercent)*sample.TotalMB
}

// updatePositionsLocked gives every waiter its place and the head's reason, and signals
// Changed to the waiters whose place or reason changed.
func (manager *Manager) updatePositionsLocked(limits limits, reason string) {
	granted := manager.grantedLocked()
	for index, ticket := range manager.waiting {
		next := Position{Position: index + 1, Reason: reason, Cores: ticket.cores, Budget: limits.budget, Granted: granted}
		moved := next.Position != ticket.position.Position || next.Reason != ticket.position.Reason
		ticket.position = next
		if moved {
			select {
			case ticket.changed <- struct{}{}:
			default:
				// A signal is already pending; the reader will see the new position.
			}
		}
	}
}
