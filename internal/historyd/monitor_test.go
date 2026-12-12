package historyd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// fakeProber answers the monitor's probes from the functions it is given and
// records when they ran. A nil function means success.
type fakeProber struct {
	mu          sync.Mutex
	helloFn     func(ctx context.Context, n int) error
	healthFn    func(ctx context.Context, n int) error
	helloTimes  []time.Time
	healthTimes []time.Time
}

func (f *fakeProber) Hello(ctx context.Context) (HelloInfo, error) {
	f.mu.Lock()
	f.helloTimes = append(f.helloTimes, time.Now())
	n, fn := len(f.helloTimes), f.helloFn
	f.mu.Unlock()
	if fn == nil {
		return HelloInfo{}, nil
	}

	return HelloInfo{}, fn(ctx, n)
}

func (f *fakeProber) Health(ctx context.Context) error {
	f.mu.Lock()
	f.healthTimes = append(f.healthTimes, time.Now())
	n, fn := len(f.healthTimes), f.healthFn
	f.mu.Unlock()
	if fn == nil {
		return nil
	}

	return fn(ctx, n)
}

func (f *fakeProber) hellos() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.helloTimes)
}

func (f *fakeProber) healths() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.healthTimes)
}

// failWith returns a probe function that always fails with err.
func failWith(err error) func(context.Context, int) error {
	return func(context.Context, int) error { return err }
}

// blockUntilDone returns a probe function that holds the probe until the
// monitor stops.
func blockUntilDone(ctx context.Context, _ int) error {
	<-ctx.Done()

	return ctx.Err()
}

// edgeRecorder collects the OnChange calls.
type edgeRecorder struct {
	mu    sync.Mutex
	edges []monitorEdge
}

func (r *edgeRecorder) onChange(prev, next state.AvailabilityStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.edges = append(r.edges, monitorEdge{prev: prev, next: next})
}

func (r *edgeRecorder) snapshot() []monitorEdge {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.edges)
}

// logRecorder is a slog handler that keeps the records.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, r.Clone())

	return nil
}

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *logRecorder) WithGroup(string) slog.Handler { return l }

func (l *logRecorder) byMessage(msg string) []slog.Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []slog.Record
	for _, r := range l.records {
		if r.Message == msg {
			out = append(out, r)
		}
	}

	return out
}

func recordAttr(r slog.Record, key string) slog.Value {
	var found slog.Value
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			found = a.Value

			return false
		}

		return true
	})

	return found
}

// monitorFixture is a Monitor over a fakeProber with its recorders.
type monitorFixture struct {
	*Monitor
	prober *fakeProber
	edges  *edgeRecorder
	logs   *logRecorder
}

func newMonitorFixture(initial state.AvailabilityStatus, p *fakeProber) *monitorFixture {
	f := &monitorFixture{prober: p, edges: &edgeRecorder{}, logs: &logRecorder{}}
	f.Monitor = newMonitor(MonitorConfig{
		Initial:  initial,
		Logger:   slog.New(f.logs),
		OnChange: f.edges.onChange,
	}, p)

	return f
}

// start starts the monitor and arranges for it to be stopped when the bubble
// ends, which synctest requires.
func (f *monitorFixture) start(t *testing.T) {
	t.Helper()
	f.Start(t.Context())
	t.Cleanup(f.Stop)
}

func availableAt(at time.Time) state.AvailabilityStatus {
	return state.AvailabilityStatus{State: state.Available, Since: at}
}

func TestMonitorHealthFailureMakesUnavailable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		f := newMonitorFixture(availableAt(start), &fakeProber{healthFn: failWith(state.ErrUnavailable)})
		f.start(t)

		time.Sleep(healthInterval - time.Second)
		synctest.Wait()
		if got := f.Status().State; got != state.Available {
			t.Fatalf("State = %v before the first Health, want available", got)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		want := state.AvailabilityStatus{State: state.Unavailable, Since: start.Add(healthInterval)}
		if got := f.Status(); got != want {
			t.Fatalf("Status() = %+v, want %+v", got, want)
		}
		edges := f.edges.snapshot()
		if len(edges) != 1 || edges[0].prev != availableAt(start) || edges[0].next != want {
			t.Fatalf("OnChange calls = %+v, want one Available -> Unavailable", edges)
		}
		if got := f.Stats().Changes; got != 1 {
			t.Fatalf("Changes = %d, want 1", got)
		}
		logged := f.logs.byMessage("historyd availability changed")
		if len(logged) != 1 || logged[0].Level != slog.LevelWarn {
			t.Fatalf("change logs = %v, want one WARN", logged)
		}
		if v := recordAttr(logged[0], "state"); v.String() != "unavailable" {
			t.Fatalf("logged state = %v", v)
		}
		if v := recordAttr(logged[0], "previous_state"); v.String() != "available" {
			t.Fatalf("logged previous_state = %v", v)
		}
	})
}

// The edge WARN names the probe error that made the change: a failed Health
// says why. Health errors are the client's constant-text sentinels.
func TestMonitorEdgeLogsHealthError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{healthFn: failWith(errRemoteTimeout)})
		f.start(t)

		time.Sleep(healthInterval)
		synctest.Wait()
		logged := f.logs.byMessage("historyd availability changed")
		if len(logged) != 1 {
			t.Fatalf("change logs = %v, want one", logged)
		}
		if v := recordAttr(logged[0], "error"); v.String() != errRemoteTimeout.Error() {
			t.Fatalf("logged error = %q, want %q", v, errRemoteTimeout.Error())
		}
	})
}

// A Hello error carries the transport cause's text, which is not constant: the
// edge WARN logs only the sentinel it wraps. The return to available logs no
// error.
func TestMonitorEdgeLogsHelloSentinelOnly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const cause = "dial tcp 192.0.2.1:9000: some transport text"
		p := &fakeProber{helloFn: func(_ context.Context, n int) error {
			if n == 1 {
				return fmt.Errorf("historyd: hello failed (unauthenticated: %s): %w", cause, errRemoteUnauthenticated)
			}

			return nil
		}}
		f := newMonitorFixture(state.AvailabilityStatus{State: state.Unavailable, Since: time.Now()}, p)
		f.start(t)

		time.Sleep(recoveryInterval)
		synctest.Wait()
		if got := f.Status().State; got != state.Incompatible {
			t.Fatalf("State = %v, want incompatible", got)
		}
		time.Sleep(incompatibleInterval)
		synctest.Wait()

		logged := f.logs.byMessage("historyd availability changed")
		if len(logged) != 3 {
			t.Fatalf("change logs = %v, want initial, incompatible, available", logged)
		}
		if v := recordAttr(logged[1], "error"); v.String() != errRemoteUnauthenticated.Error() {
			t.Fatalf("logged error = %q, want %q", v, errRemoteUnauthenticated.Error())
		}
		for i, r := range logged {
			if v := recordAttr(r, "error"); strings.Contains(v.String(), cause) {
				t.Fatalf("log %d carries the transport cause: %q", i, v)
			}
		}
		if v := recordAttr(logged[2], "error"); v.Kind() != slog.KindAny || v.Any() != nil {
			t.Fatalf("the return to available logged error %q", v)
		}
	})
}

func TestMonitorHealthIncompatibleMakesIncompatible(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{healthFn: failWith(state.ErrIncompatible)})
		f.start(t)

		time.Sleep(healthInterval)
		synctest.Wait()
		if got := f.Status().State; got != state.Incompatible {
			t.Fatalf("State = %v, want incompatible", got)
		}
	})
}

func TestMonitorThreeObservedFailures(t *testing.T) {
	t.Parallel()

	failed := state.ErrUnavailable

	t.Run("two failures and a success", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			f.start(t)

			f.observe("Overview", failed)
			f.observe("Overview", failed)
			f.observe("Overview", nil)
			f.observe("Overview", failed)
			f.observe("Overview", failed)
			synctest.Wait()
			if got := f.Status().State; got != state.Available {
				t.Fatalf("State = %v, want available", got)
			}
			if got := f.Stats().ObservedFailures; got != 4 {
				t.Fatalf("ObservedFailures = %d, want 4", got)
			}
		})
	})

	t.Run("an answered error ends the streak", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			f.start(t)

			for _, answered := range []error{state.ErrInvalid, state.ErrStale, state.ErrNotFound, state.ErrEpochChanged} {
				f.observe("Overview", failed)
				f.observe("Overview", failed)
				f.observe("Overview", answered)
				f.observe("Overview", failed)
				synctest.Wait()
				if got := f.Status().State; got != state.Available {
					t.Fatalf("State = %v after %v, want available", got, answered)
				}
			}
		})
	})

	t.Run("three in a row", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			// The early Health the first failure asks for stays in flight, so
			// that the streak is not ended by its success.
			f := newMonitorFixture(availableAt(start), &fakeProber{healthFn: blockUntilDone})
			f.start(t)

			f.observe("Overview", failed)
			synctest.Wait()
			time.Sleep(time.Second)
			f.observe("Overview", failed)
			time.Sleep(time.Second)
			if got := f.Status().State; got != state.Available {
				t.Fatalf("State = %v after two failures, want available", got)
			}
			f.observe("Overview", failed)

			want := state.AvailabilityStatus{State: state.Unavailable, Since: start}
			if got := f.Status(); got != want {
				t.Fatalf("Status() = %+v, want %+v", got, want)
			}
			synctest.Wait()
			edges := f.edges.snapshot()
			if len(edges) != 1 || edges[0].next != want {
				t.Fatalf("OnChange calls = %+v, want one change to %+v", edges, want)
			}
		})
	})
}

func TestMonitorInitialEdgeFromGoroutine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		since := time.Now().Add(-time.Minute)
		initial := state.AvailabilityStatus{State: state.Unavailable, Since: since}
		f := newMonitorFixture(initial, &fakeProber{})

		f.Start(t.Context())
		defer f.Stop()
		synctest.Wait()
		if edges := f.edges.snapshot(); len(edges) != 1 || edges[0] != (monitorEdge{next: initial}) {
			t.Fatalf("OnChange calls = %+v, want only the initial edge", edges)
		}
		if got := f.Status(); got != initial {
			t.Fatalf("Status() = %+v, want the initial status kept", got)
		}

		time.Sleep(recoveryInterval)
		synctest.Wait()
		edges := f.edges.snapshot()
		if len(edges) != 2 {
			t.Fatalf("OnChange calls = %+v, want 2", edges)
		}
		if edges[0] != (monitorEdge{next: initial}) {
			t.Fatalf("first edge = %+v, want zero -> Unavailable", edges[0])
		}
		if edges[1].prev != initial || edges[1].next.State != state.Available {
			t.Fatalf("second edge = %+v, want Unavailable -> Available", edges[1])
		}
		if got := f.Stats().Changes; got != 2 {
			t.Fatalf("Changes = %d, want 2", got)
		}
		infos := f.logs.byMessage("historyd availability changed")
		if len(infos) != 2 || infos[0].Level != slog.LevelWarn || infos[1].Level != slog.LevelInfo {
			t.Fatalf("change logs = %v, want WARN then INFO", infos)
		}
	})
}

func TestMonitorAvailableInitialHasNoEdge(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
		f.start(t)
		synctest.Wait()
		if edges := f.edges.snapshot(); len(edges) != 0 {
			t.Fatalf("OnChange calls = %+v, want none", edges)
		}
		if got := f.Stats().Changes; got != 0 {
			t.Fatalf("Changes = %d, want 0", got)
		}
	})
}

func TestMonitorFailureSummaryWarn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
		f.start(t)
		const msg = "historyd calls failed"

		// Pairs of failures separated by a success never reach the threshold.
		observeFailures := func(pairs int) {
			for range pairs {
				f.observe("Overview", state.ErrUnavailable)
				f.observe("Overview", state.ErrUnavailable)
				f.observe("Overview", nil)
			}
			synctest.Wait()
		}
		observeFailures(4)
		time.Sleep(failureSummaryInterval - time.Second)
		synctest.Wait()
		if got := f.logs.byMessage(msg); len(got) != 0 {
			t.Fatalf("%d summaries before the interval ended, want 0", len(got))
		}

		observeFailures(1)
		time.Sleep(time.Second)
		synctest.Wait()
		got := f.logs.byMessage(msg)
		if len(got) != 1 || got[0].Level != slog.LevelWarn {
			t.Fatalf("summaries = %v, want one WARN", got)
		}
		if v := recordAttr(got[0], "failures"); v.Int64() != 10 {
			t.Fatalf("summary failures = %v, want 10", v)
		}
		if got := f.Status().State; got != state.Available {
			t.Fatalf("State = %v, want available", got)
		}

		observeFailures(1)
		time.Sleep(failureSummaryInterval)
		synctest.Wait()
		got = f.logs.byMessage(msg)
		if len(got) != 2 {
			t.Fatalf("summaries = %d, want 2", len(got))
		}
		if v := recordAttr(got[1], "failures"); v.Int64() != 2 {
			t.Fatalf("second summary failures = %v, want only the 2 since the first", v)
		}
		if got := f.Stats().ObservedFailures; got != 12 {
			t.Fatalf("ObservedFailures = %d, want 12", got)
		}
	})
}

func TestMonitorSingleObservedFailureProbesEarly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		f := newMonitorFixture(availableAt(start), &fakeProber{})
		f.start(t)

		time.Sleep(time.Second)
		f.observe("Overview", state.ErrUnavailable)
		synctest.Wait()
		healths := f.prober.healths()
		if len(healths) != 1 || !healths[0].Equal(start.Add(time.Second)) {
			t.Fatalf("Health probes at %v, want one at +1s", healths)
		}
		if got := f.Status().State; got != state.Available {
			t.Fatalf("State = %v after a healthy Health, want available", got)
		}

		// The success reset the streak: two more failures stay below it.
		f.observe("Overview", state.ErrUnavailable)
		f.observe("Overview", state.ErrUnavailable)
		synctest.Wait()
		if got := f.Status().State; got != state.Available {
			t.Fatalf("State = %v, want available", got)
		}
	})
}

func TestMonitorWakeCoalescesAndProbesOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var inflight, peak atomic.Int32
		p := &fakeProber{healthFn: func(context.Context, int) error {
			peak.Store(max(peak.Load(), inflight.Add(1)))
			time.Sleep(time.Second)
			inflight.Add(-1)

			return nil
		}}
		f := newMonitorFixture(availableAt(time.Now()), p)
		f.start(t)

		for range 50 {
			f.observe("Overview", state.ErrUnavailable)
			f.observe("Overview", nil)
		}
		synctest.Wait()
		// One probe was running while the rest asked; they fold into one more.
		if got := len(p.healths()); got < 1 || got > 2 {
			t.Fatalf("Health probes = %d, want the 100 outcomes folded into at most 2", got)
		}
		if got := peak.Load(); got != 1 {
			t.Fatalf("probes in flight at once = %d, want 1", got)
		}
	})
}

func TestMonitorRecoversOnHello(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		p := &fakeProber{
			healthFn: failWith(state.ErrUnavailable),
			helloFn: func(_ context.Context, n int) error {
				if n < 3 {
					return state.ErrUnavailable
				}

				return nil
			},
		}
		f := newMonitorFixture(availableAt(start), p)
		f.start(t)

		time.Sleep(healthInterval)
		synctest.Wait()
		if got := f.Status().State; got != state.Unavailable {
			t.Fatalf("State = %v, want unavailable", got)
		}
		time.Sleep(3 * recoveryInterval)
		synctest.Wait()

		down := start.Add(healthInterval)
		wantHellos := []time.Time{down.Add(recoveryInterval), down.Add(2 * recoveryInterval), down.Add(3 * recoveryInterval)}
		if got := p.hellos(); !slices.EqualFunc(got, wantHellos, time.Time.Equal) {
			t.Fatalf("Hello probes at %v, want %v", got, wantHellos)
		}
		want := state.AvailabilityStatus{State: state.Available, Since: down.Add(3 * recoveryInterval)}
		if got := f.Status(); got != want {
			t.Fatalf("Status() = %+v, want %+v", got, want)
		}
		edges := f.edges.snapshot()
		if len(edges) != 2 || edges[1].next != want {
			t.Fatalf("OnChange calls = %+v, want Available -> Unavailable -> Available", edges)
		}
		infos := f.logs.byMessage("historyd availability changed")
		if len(infos) != 2 || infos[1].Level != slog.LevelInfo {
			t.Fatalf("change logs = %v, want the return logged at INFO", infos)
		}
	})
}

func TestMonitorObservedSuccessWhileUnavailableProbesEarly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		f := newMonitorFixture(state.AvailabilityStatus{State: state.Unavailable, Since: start},
			&fakeProber{helloFn: failWith(state.ErrUnavailable)})
		f.start(t)

		time.Sleep(recoveryInterval - time.Second)
		synctest.Wait()
		if got := len(f.prober.hellos()); got != 0 {
			t.Fatalf("Hello probes = %d before the interval, want 0", got)
		}
		// Another path to the daemon works (an image cache call, say).
		f.observe("Get", nil)
		synctest.Wait()
		if got := len(f.prober.hellos()); got != 1 {
			t.Fatalf("Hello probes after an observed success = %d, want 1", got)
		}

		// An answered error is as good as a success, a failure is not.
		f.observe("Overview", state.ErrInvalid)
		synctest.Wait()
		if got := len(f.prober.hellos()); got != 2 {
			t.Fatalf("Hello probes after an answered error = %d, want 2", got)
		}
		f.observe("Overview", state.ErrUnavailable)
		synctest.Wait()
		if got := len(f.prober.hellos()); got != 2 {
			t.Fatalf("Hello probes after an observed failure = %d, want 2", got)
		}
	})
}

func TestMonitorIncompatible(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := &fakeProber{helloFn: func(_ context.Context, n int) error {
			if n < 3 {
				return state.ErrIncompatible
			}

			return nil
		}}
		f := newMonitorFixture(availableAt(time.Now()), p)
		f.start(t)

		time.Sleep(time.Second)
		rejected := time.Now()
		f.observe("Overview", state.ErrIncompatible)
		synctest.Wait()
		want := state.AvailabilityStatus{State: state.Incompatible, Since: rejected}
		if got := f.Status(); got != want {
			t.Fatalf("Status() = %+v, want %+v", got, want)
		}

		// Observed failures do not turn it into Unavailable, and neither does a
		// second rejection move Since.
		for range failureThreshold + 1 {
			f.observe("Overview", state.ErrUnavailable)
		}
		time.Sleep(time.Second)
		f.observe("Overview", state.ErrIncompatible)
		synctest.Wait()
		if got := f.Status(); got != want {
			t.Fatalf("Status() = %+v, want %+v unchanged", got, want)
		}

		time.Sleep(2 * incompatibleInterval)
		synctest.Wait()
		wantHellos := []time.Time{rejected.Add(incompatibleInterval), rejected.Add(2 * incompatibleInterval)}
		if got := p.hellos(); !slices.EqualFunc(got, wantHellos, time.Time.Equal) {
			t.Fatalf("Hello probes at %v, want %v", got, wantHellos)
		}
		if got := f.Status(); got != want {
			t.Fatalf("Status() = %+v, want %+v after rejected Hellos", got, want)
		}
	})
}

func TestMonitorIncompatibleRecoversOnHello(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := &fakeProber{helloFn: func(_ context.Context, n int) error {
			if n < 2 {
				return state.ErrIncompatible
			}

			return nil
		}}
		f := newMonitorFixture(availableAt(time.Now()), p)
		f.start(t)

		f.observe("Overview", state.ErrIncompatible)
		rejected := time.Now()
		time.Sleep(incompatibleInterval - time.Second)
		synctest.Wait()
		if got := len(p.hellos()); got != 0 {
			t.Fatalf("Hello probes = %d before %v, want 0", got, incompatibleInterval)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := f.Status().State; got != state.Incompatible {
			t.Fatalf("State = %v after a rejected Hello, want incompatible", got)
		}
		time.Sleep(incompatibleInterval)
		synctest.Wait()

		hellos := p.hellos()
		wantHellos := []time.Time{rejected.Add(incompatibleInterval), rejected.Add(2 * incompatibleInterval)}
		if !slices.EqualFunc(hellos, wantHellos, time.Time.Equal) {
			t.Fatalf("Hello probes at %v, want %v", hellos, wantHellos)
		}
		if got := f.Status(); got.State != state.Available || !got.Since.Equal(wantHellos[1]) {
			t.Fatalf("Status() = %+v, want available since %v", got, wantHellos[1])
		}
	})
}

func TestMonitorIncompatibleStaysWhenHelloIsUnavailable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(state.AvailabilityStatus{State: state.Incompatible, Since: time.Now()},
			&fakeProber{helloFn: failWith(state.ErrUnavailable)})
		f.start(t)

		time.Sleep(3 * incompatibleInterval)
		synctest.Wait()
		if got := f.Status().State; got != state.Incompatible {
			t.Fatalf("State = %v, want incompatible", got)
		}
		if got := len(f.prober.hellos()); got != 3 {
			t.Fatalf("Hello probes = %d, want 3", got)
		}
	})
}

func TestMonitorStartsFromInitial(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		since := time.Now().Add(-time.Hour)
		initial := state.AvailabilityStatus{State: state.Unavailable, Since: since}
		f := newMonitorFixture(initial, &fakeProber{helloFn: failWith(state.ErrUnavailable)})
		if got := f.Status(); got != initial {
			t.Fatalf("Status() before Start = %+v, want %+v", got, initial)
		}
		f.start(t)

		time.Sleep(3 * recoveryInterval)
		synctest.Wait()
		if got := f.Status(); got != initial {
			t.Fatalf("Status() = %+v, want %+v: failed Hellos keep Since", got, initial)
		}
		if edges := f.edges.snapshot(); len(edges) != 1 {
			t.Fatalf("OnChange calls = %+v, want only the initial edge", edges)
		}
	})
}

func TestMonitorChangedClosesOnEdge(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
		f.start(t)

		changed := f.Changed()
		f.observe("Overview", state.ErrIncompatible)
		select {
		case <-changed:
		default:
			t.Fatal("Changed() not closed by the change")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := state.WaitAvailable(ctx, f); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitAvailable = %v, want the context deadline while incompatible", err)
		}
	})
}

func TestMonitorStopIsPromptAndIdempotent(t *testing.T) {
	t.Parallel()

	t.Run("while idle", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			f.Start(t.Context())
			f.Stop()
			f.Stop()
		})
	})

	t.Run("with a probe in flight", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			f := newMonitorFixture(availableAt(start), &fakeProber{healthFn: blockUntilDone})
			f.Start(t.Context())
			time.Sleep(healthInterval)
			synctest.Wait()
			if got := len(f.prober.healths()); got != 1 {
				t.Fatalf("Health probes = %d, want one in flight", got)
			}
			f.Stop()
			f.Stop()
			if got := time.Since(start); got != healthInterval {
				t.Fatalf("Stop took %v, want it prompt", got-healthInterval)
			}
			if got := f.Status().State; got != state.Available {
				t.Fatalf("State = %v: an ended probe must not count as a failure", got)
			}
		})
	})

	t.Run("before Start", func(t *testing.T) {
		t.Parallel()
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
		f.Stop()
		f.Start(t.Context())
		f.Stop()
		if got := len(f.prober.healths()) + len(f.prober.hellos()); got != 0 {
			t.Fatalf("%d probes ran after Stop", got)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			ctx, cancel := context.WithCancel(t.Context())
			f.Start(ctx)
			cancel()
			synctest.Wait()
			f.Stop()
		})
	})
}

func TestMonitorStopsTheSummaryTimer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
		f.Start(t.Context())
		f.observe("Overview", state.ErrUnavailable)
		synctest.Wait()
		f.Stop()
		// Stop flushes the one failure. A call in flight at Stop that fails
		// afterwards starts no new summary timer.
		f.observe("Overview", state.ErrUnavailable)
		time.Sleep(2 * failureSummaryInterval)
		synctest.Wait()
		if got := f.logs.byMessage("historyd calls failed"); len(got) != 1 {
			t.Fatalf("%d summaries, want the one flushed by Stop", len(got))
		}
	})
}

// A call in flight at Stop reaches observe after Stop returned: it changes
// nothing, neither the counters nor the state, whatever the outcome.
func TestMonitorIgnoresOutcomesAfterStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
		f.Start(t.Context())
		f.observe("Overview", state.ErrUnavailable)
		f.observe("Overview", state.ErrUnavailable)
		synctest.Wait()
		f.Stop()

		for _, err := range []error{state.ErrUnavailable, state.ErrUnavailable, state.ErrUnavailable, state.ErrIncompatible, nil} {
			f.observe("Overview", err)
		}
		synctest.Wait()
		if got := f.Status().State; got != state.Available {
			t.Fatalf("State = %v, want available: outcomes after Stop must not change it", got)
		}
		if got := f.Stats(); got.ObservedFailures != 2 || got.Changes != 0 {
			t.Fatalf("Stats() = %+v, want the 2 failures before Stop and no change", got)
		}
		if got := f.edges.snapshot(); len(got) != 0 {
			t.Fatalf("edges = %v, want none", got)
		}
	})
}

func TestMonitorStopUnregistersObserver(t *testing.T) {
	t.Parallel()

	t.Run("later calls are not counted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			c := &Client{}
			// Never started: the zero Client cannot be probed.
			m := NewMonitor(MonitorConfig{Client: c, Initial: availableAt(time.Now()), Logger: discardLogger()})

			c.observe("Overview", state.ErrUnavailable)
			if got := m.Stats().ObservedFailures; got != 1 {
				t.Fatalf("ObservedFailures = %d before Stop, want 1", got)
			}
			m.Stop()
			c.observe("Overview", state.ErrUnavailable)
			c.observe("Overview", state.ErrUnavailable)
			c.observe("Overview", state.ErrUnavailable)
			if got := m.Stats().ObservedFailures; got != 1 {
				t.Fatalf("ObservedFailures = %d after Stop, want 1", got)
			}
			if got := m.Status().State; got != state.Available {
				t.Fatalf("State = %v: calls after Stop must not change it", got)
			}
		})
	})

	t.Run("a newer observer stays", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			c := &Client{}
			old := NewMonitor(MonitorConfig{Client: c, Initial: availableAt(time.Now()), Logger: discardLogger()})
			newer := NewMonitor(MonitorConfig{Client: c, Initial: availableAt(time.Now()), Logger: discardLogger()})
			old.Stop()
			c.observe("Overview", state.ErrUnavailable)
			if got := newer.Stats().ObservedFailures; got != 1 {
				t.Fatalf("newer monitor ObservedFailures = %d, want 1: Stop of the old one removed its observer", got)
			}
			newer.Stop()
			c.observe("Overview", state.ErrUnavailable)
			if got := newer.Stats().ObservedFailures; got != 1 {
				t.Fatalf("ObservedFailures = %d after its own Stop, want 1", got)
			}
		})
	})
}

func TestMonitorStopFlushesSummary(t *testing.T) {
	t.Parallel()
	const msg = "historyd calls failed"

	t.Run("failures since the last summary are logged once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			f.Start(t.Context())
			f.observe("Overview", state.ErrUnavailable)
			f.observe("Overview", nil)
			f.observe("Overview", state.ErrUnavailable)
			synctest.Wait()
			if got := f.logs.byMessage(msg); len(got) != 0 {
				t.Fatalf("%d summaries before Stop, want 0", len(got))
			}

			f.Stop()
			got := f.logs.byMessage(msg)
			if len(got) != 1 || got[0].Level != slog.LevelWarn {
				t.Fatalf("summaries = %v, want one WARN", got)
			}
			if v := recordAttr(got[0], "failures"); v.Int64() != 2 {
				t.Fatalf("failures = %v, want 2", v)
			}
			if v := recordAttr(got[0], "window"); v.Duration() != failureSummaryInterval {
				t.Fatalf("window = %v, want %v", v, failureSummaryInterval)
			}

			f.Stop()
			time.Sleep(2 * failureSummaryInterval)
			synctest.Wait()
			if got := f.logs.byMessage(msg); len(got) != 1 {
				t.Fatalf("%d summaries after a second Stop and the interval, want still 1", len(got))
			}
		})
	})

	t.Run("failures already summarized are not logged again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			f.Start(t.Context())
			f.observe("Overview", state.ErrUnavailable)
			time.Sleep(failureSummaryInterval)
			synctest.Wait()
			if got := f.logs.byMessage(msg); len(got) != 1 {
				t.Fatalf("%d summaries, want 1", len(got))
			}
			f.Stop()
			if got := f.logs.byMessage(msg); len(got) != 1 {
				t.Fatalf("%d summaries after Stop, want still 1", len(got))
			}
		})
	})

	t.Run("no failures, no record", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := newMonitorFixture(availableAt(time.Now()), &fakeProber{})
			f.Start(t.Context())
			f.observe("Overview", nil)
			f.Stop()
			if got := f.logs.byMessage(msg); len(got) != 0 {
				t.Fatalf("%d summaries, want 0", len(got))
			}
		})
	})
}

func TestMonitorAnnouncesAChangeLandingBetweenLoopSteps(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		f := newMonitorFixture(availableAt(start), &fakeProber{})
		var once sync.Once
		f.afterChangedTaken = func() {
			// An observed rejection from a client goroutine, in the gap of
			// the loop's first round.
			once.Do(func() { f.observe("Overview", state.ErrIncompatible) })
		}
		f.start(t)
		synctest.Wait()

		// No timer has fired: the edge must not wait for the next probe.
		if got := time.Since(start); got != 0 {
			t.Fatalf("%v passed", got)
		}
		edges := f.edges.snapshot()
		if len(edges) != 1 || edges[0].next.State != state.Incompatible {
			t.Fatalf("OnChange calls = %+v, want one change to incompatible", edges)
		}
		if got := f.logs.byMessage("historyd availability changed"); len(got) != 1 {
			t.Fatalf("change logs = %d, want 1", len(got))
		}
	})
}

func TestMonitorWatchesTheClient(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	c.retryPauses = []time.Duration{time.Millisecond, time.Millisecond}
	m := NewMonitor(MonitorConfig{
		Client:    c,
		Initial:   availableAt(time.Now()),
		Logger:    discardLogger(),
		Intervals: MonitorIntervals{Health: time.Hour, Recovery: 10 * time.Millisecond, Incompatible: time.Hour},
	})
	m.Start(t.Context())
	t.Cleanup(m.Stop)

	d.setHook(reject503)
	changed := m.Changed()
	if err := overview(t.Context(), c); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("Overview: %v", err)
	}
	// The failed call asks for a Health probe, which also fails.
	waitFor(t, changed)
	if got := m.Status().State; got != state.Unavailable {
		t.Fatalf("State = %v, want unavailable", got)
	}
	if got := m.Stats().ObservedFailures; got != 1 {
		t.Fatalf("ObservedFailures = %d, want 1 for one call of %d attempts", got, maxAttempts)
	}

	// The daemon answers again: the monitor probes with Hello and recovers.
	changed = m.Changed()
	d.setHook(nil)
	waitFor(t, changed)
	if got := m.Status().State; got != state.Available {
		t.Fatalf("State = %v, want available", got)
	}
}

func waitFor(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for an availability change")
	}
}
