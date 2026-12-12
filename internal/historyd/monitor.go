package historyd

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// Probe cadence and the failure rule of the availability monitor
// (docs/specs/history_service_integration.md §4).
const (
	// healthInterval is the pause between Health probes while available.
	healthInterval = 10 * time.Second
	// recoveryInterval is the pause between Hello probes while unavailable.
	recoveryInterval = 2 * time.Second
	// incompatibleInterval is the pause between Hello probes while
	// incompatible: only an operator fixes that, so it is probed lazily.
	incompatibleInterval = 30 * time.Second
	// failureThreshold is the number of consecutive observed ErrUnavailable
	// outcomes, with no success or answer between, that make the daemon
	// unavailable without waiting for a Health probe.
	failureThreshold = 3
	// failureSummaryInterval bounds the failure summary log to one record per
	// interval.
	failureSummaryInterval = time.Minute
)

// prober is what the monitor asks of the client, so tests can fake it.
type prober interface {
	Hello(ctx context.Context) (HelloInfo, error)
	Health(ctx context.Context) error
}

// MonitorIntervals overrides the probe intervals; a zero field means its
// default. Production leaves it zero; tests in other packages shorten it.
type MonitorIntervals struct {
	// Health is the pause between Health probes while available.
	Health time.Duration
	// Recovery is the pause between Hello probes while unavailable.
	Recovery time.Duration
	// Incompatible is the pause between Hello probes while incompatible.
	Incompatible time.Duration
}

func (i MonitorIntervals) withDefaults() MonitorIntervals {
	if i.Health <= 0 {
		i.Health = healthInterval
	}
	if i.Recovery <= 0 {
		i.Recovery = recoveryInterval
	}
	if i.Incompatible <= 0 {
		i.Incompatible = incompatibleInterval
	}

	return i
}

// MonitorConfig configures a Monitor.
type MonitorConfig struct {
	// Client is the daemon client to probe and to watch. Required.
	Client *Client
	// Initial is the status found by the startup Hello.
	Initial state.AvailabilityStatus
	// Logger receives the monitor logs; nil means slog.Default().
	Logger *slog.Logger
	// OnChange runs on the monitor goroutine after each State change, outside
	// locks. It must not call Stop: Stop waits for that goroutine, so the call
	// would deadlock.
	OnChange func(prev, next state.AvailabilityStatus)
	// Intervals overrides the probe intervals; zero fields mean the defaults.
	Intervals MonitorIntervals
}

// MonitorStats are counters for logs.
type MonitorStats struct {
	// ObservedFailures counts the client calls that ended in ErrUnavailable.
	ObservedFailures int64
	// Changes counts the State changes, the initial edge included.
	Changes int64
}

// Monitor is the state.AvailabilitySource of a historyd client. It learns
// from the outcomes of the client's calls and from its own probes: Health
// every healthInterval while the daemon is available, Hello while it is not.
//
// Every State change is announced from the one probe goroutine, in order, to
// the log and to OnChange.
type Monitor struct {
	prober    prober
	cell      *state.AvailabilityCell
	logger    *slog.Logger
	onChange  func(prev, next state.AvailabilityStatus)
	intervals MonitorIntervals
	initial   state.AvailabilityStatus

	// wake asks the probe goroutine for an early probe; capacity 1 keeps at
	// most one request pending, and the goroutine runs one probe at a time.
	wake chan struct{}

	observedFailures atomic.Int64
	changes          atomic.Int64

	// stopMu serializes Stop, so that a second Stop returns only once the first
	// has finished.
	stopMu sync.Mutex
	// summaryMu serializes the summary logs, so that Stop's flush waits for a
	// periodic summary already running and nothing is logged after it.
	summaryMu sync.Mutex
	// client and observer are the client the monitor watches and its
	// registration there; both are nil for a monitor over a fake prober.
	client   *Client
	observer *callObserver

	mu sync.Mutex
	// streak counts the consecutive observed failures; streakSince is the
	// time of the first.
	streak      int
	streakSince time.Time
	// edges are the State changes not yet announced, in order.
	edges []monitorEdge
	// unreported counts the observed failures since the last summary log.
	unreported   int64
	summaryTimer *time.Timer
	started      bool
	stopped      bool
	cancel       context.CancelFunc
	done         chan struct{}

	// afterChangedTaken is a test hook of the probe goroutine, called between
	// taking the Changed channel and announcing the queued edges.
	afterChangedTaken func()
}

type monitorEdge struct {
	prev, next state.AvailabilityStatus
	// cause is the probe error that made the change, constant text only; nil
	// for a change a probe did not make.
	cause error
}

// NewMonitor returns a Monitor for cfg.Client and registers itself as the
// client's call observer. It does no I/O until Start.
func NewMonitor(cfg MonitorConfig) *Monitor {
	m := newMonitor(cfg, cfg.Client)
	m.client = cfg.Client
	m.observer = cfg.Client.setObserver(m.observe)

	return m
}

func newMonitor(cfg MonitorConfig, p prober) *Monitor {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Monitor{
		prober:    p,
		cell:      state.NewAvailabilityCell(cfg.Initial),
		logger:    logger,
		onChange:  cfg.OnChange,
		intervals: cfg.Intervals.withDefaults(),
		initial:   cfg.Initial,
		wake:      make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
}

// Status returns the current availability.
func (m *Monitor) Status() state.AvailabilityStatus { return m.cell.Status() }

// Changed returns a channel closed at the next State change.
func (m *Monitor) Changed() <-chan struct{} { return m.cell.Changed() }

// Stats returns the monitor's counters.
func (m *Monitor) Stats() MonitorStats {
	return MonitorStats{ObservedFailures: m.observedFailures.Load(), Changes: m.changes.Load()}
}

// Start starts the probe goroutine; it ends with ctx or Stop. When Initial is
// not available the goroutine's first act is OnChange(zero, Initial), so every
// edge comes from one goroutine in order; its first Hello follows one recovery
// interval later, not at once. Start after Stop or a second Start does nothing.
func (m *Monitor) Start(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started || m.stopped {
		return
	}
	m.started = true
	ctx, m.cancel = context.WithCancel(ctx)
	go m.run(ctx)
}

// Stop ends the probe goroutine and waits for it, removes the monitor's call
// observer from the client (unless another has replaced it), so later calls are
// no longer counted (one already in flight reaches observe but changes
// nothing), and logs the failures counted since the last summary, if
// any, as that summary. Nothing is logged once it returns. It is idempotent
// and safe before Start; it must not be called from OnChange.
func (m *Monitor) Stop() {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()

	m.mu.Lock()
	m.stopped = true
	started, cancel, timer := m.started, m.cancel, m.summaryTimer
	m.mu.Unlock()

	if m.client != nil {
		m.client.clearObserver(m.observer)
	}
	if timer != nil {
		timer.Stop()
	}
	if cancel != nil {
		cancel()
	}
	if started {
		<-m.done
	}
	m.summarizeFailures()
}

// observe is the client's call observer: the final outcome of one call. Once
// the monitor is stopped it changes nothing: a call already in flight at Stop
// may still report here after Stop returned.
func (m *Monitor) observe(_ string, err error) {
	switch {
	case err == nil || isAnswered(err):
		m.observeAlive()
	case errors.Is(err, state.ErrIncompatible):
		m.mu.Lock()
		if !m.stopped {
			m.transition(state.Incompatible, time.Now(), nil)
		}
		m.mu.Unlock()
	case errors.Is(err, state.ErrUnavailable):
		m.observeFailure()
	}
}

// isAnswered reports that the daemon answered with an error of the request.
func isAnswered(err error) bool {
	return errors.Is(err, state.ErrInvalid) || errors.Is(err, state.ErrStale) ||
		errors.Is(err, state.ErrNotFound) || errors.Is(err, state.ErrEpochChanged)
}

// observeAlive handles a success or an answered error: the daemon is there. It
// ends a failure streak and, while the daemon is not available, asks for an
// early Hello.
func (m *Monitor) observeAlive() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()

		return
	}
	m.streak = 0
	m.mu.Unlock()

	if m.cell.Status().State != state.Available {
		m.signalWake()
	}
}

// observeFailure counts one ErrUnavailable outcome. The failureThreshold-th in
// a row makes the daemon unavailable, dated from the first. While it is
// available, every one asks for an early Health.
func (m *Monitor) observeFailure() {
	now := time.Now()

	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()

		return
	}
	m.observedFailures.Add(1)
	m.unreported++
	if m.unreported == 1 {
		m.summaryTimer = time.AfterFunc(failureSummaryInterval, m.summarizeFailures)
	}
	if m.streak == 0 {
		m.streakSince = now
	}
	m.streak++
	if m.streak >= failureThreshold {
		m.transitionFromAvailable(m.streakSince, nil)
	}
	m.mu.Unlock()

	if m.cell.Status().State == state.Available {
		m.signalWake()
	}
}

// summarizeFailures logs the failures counted since the last summary.
func (m *Monitor) summarizeFailures() {
	m.summaryMu.Lock()
	defer m.summaryMu.Unlock()

	m.mu.Lock()
	n := m.unreported
	m.unreported = 0
	m.summaryTimer = nil
	m.mu.Unlock()

	if n > 0 {
		m.logger.Warn("historyd calls failed", "failures", n, "window", failureSummaryInterval)
	}
}

func (m *Monitor) signalWake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// transition moves the monitor to next and queues the edge for announcement,
// with cause, the probe error that made it (nil when none). m.mu must be held,
// so the queue order is the order of the changes.
func (m *Monitor) transition(next state.Availability, since time.Time, cause error) {
	nextStatus := state.AvailabilityStatus{State: next, Since: since}
	if prev, changed := m.cell.Set(nextStatus); changed {
		m.edges = append(m.edges, monitorEdge{prev: prev, next: nextStatus, cause: cause})
	}
}

// transitionFromAvailable makes the daemon unavailable unless it is not
// available already: an unavailable daemon keeps its Since, an incompatible
// one stays incompatible. m.mu must be held.
func (m *Monitor) transitionFromAvailable(since time.Time, cause error) {
	if m.cell.Status().State == state.Available {
		m.transition(state.Unavailable, since, cause)
	}
}

func (m *Monitor) intervalFor(s state.Availability) time.Duration {
	switch s {
	case state.Available:
		return m.intervals.Health
	case state.Incompatible:
		return m.intervals.Incompatible
	default:
		return m.intervals.Recovery
	}
}

// run is the probe goroutine.
func (m *Monitor) run(ctx context.Context) {
	defer close(m.done)

	if m.initial.State != state.Available {
		m.announce(monitorEdge{next: m.initial})
	}
	for {
		// Take the channel before draining the queue: an observed change
		// lands from a client goroutine at any moment. One before this point is
		// already queued; one after it closes changed. Draining first would
		// leave a change in the gap with its edge queued but its channel
		// already replaced, and nothing would announce it until the next probe.
		changed := m.cell.Changed()
		if m.afterChangedTaken != nil {
			m.afterChangedTaken()
		}
		m.announcePending()
		timer := time.NewTimer(m.intervalFor(m.cell.Status().State))
		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-changed:
			// Announce the edge and wait the new state's interval.
			timer.Stop()
			m.dropStaleWake()

			continue
		case <-m.wake:
		case <-timer.C:
		}
		timer.Stop()
		m.probe(ctx, changed)
		select {
		case <-changed:
			m.dropStaleWake()
		default:
		}
	}
}

// dropStaleWake discards a wake request made for the state before a change: a
// Health asked for while available must not become a Hello at once.
func (m *Monitor) dropStaleWake() {
	select {
	case <-m.wake:
	default:
	}
}

// probe runs one Health while the daemon is available and one Hello while it
// is not. A State change under the probe, an observed failure that made the
// daemon unavailable say, makes the probe moot: it is canceled, so that the
// edge is announced without waiting for the probe's own timeout.
func (m *Monitor) probe(ctx context.Context, changed <-chan struct{}) {
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-changed:
			cancel()
		case <-probeCtx.Done():
		}
	}()

	if m.cell.Status().State == state.Available {
		m.probeHealth(probeCtx, ctx)

		return
	}
	m.probeHello(probeCtx, ctx)
}

// probeHealth probes under probeCtx; a monitor ending (ctx done) discards the
// result. A Health error is one of the client's constant-text sentinels (see
// call), so it goes on the edge as it is.
func (m *Monitor) probeHealth(probeCtx, ctx context.Context) {
	err := m.prober.Health(probeCtx)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err == nil:
		m.streak = 0
	case errors.Is(err, state.ErrIncompatible):
		m.transition(state.Incompatible, now, err)
	default:
		since := now
		if m.streak > 0 {
			since = m.streakSince
		}
		m.transitionFromAvailable(since, err)
	}
}

func (m *Monitor) probeHello(probeCtx, ctx context.Context) {
	_, err := m.prober.Hello(probeCtx)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err == nil:
		m.streak = 0
		m.transition(state.Available, now, nil)
	case errors.Is(err, state.ErrIncompatible):
		m.transition(state.Incompatible, now, helloRejection(err))
	}
}

// helloRejection reduces a rejecting Hello error to a constant-text sentinel
// for the edge log: helloError adds the Connect code and the transport cause's
// text, which is not constant.
func helloRejection(err error) error {
	for _, known := range []error{errHelloProtocol, errRemoteProtocol, errRemoteUnauthenticated} {
		if errors.Is(err, known) {
			return known
		}
	}

	return state.ErrIncompatible
}

// announcePending announces the queued edges in order.
func (m *Monitor) announcePending() {
	m.mu.Lock()
	edges := m.edges
	m.edges = nil
	m.mu.Unlock()

	for _, e := range edges {
		m.announce(e)
	}
}

// announce logs one State change and calls OnChange. It runs on the probe
// goroutine and holds no lock.
func (m *Monitor) announce(e monitorEdge) {
	m.changes.Add(1)
	level := slog.LevelInfo
	if e.next.State != state.Available {
		level = slog.LevelWarn
	}
	args := []any{"state", e.next.State.String(), "previous_state", e.prev.State.String(), "since", e.next.Since}
	if e.cause != nil {
		args = append(args, "error", e.cause)
	}
	m.logger.Log(context.Background(), level, "historyd availability changed", args...)
	if m.onChange != nil {
		m.onChange(e.prev, e.next)
	}
}
