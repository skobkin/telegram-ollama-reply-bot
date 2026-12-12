package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

type fakePruner struct {
	mu     sync.Mutex
	days   []int
	err    error
	called chan struct{}
}

func newFakePruner() *fakePruner { return &fakePruner{called: make(chan struct{}, 64)} }

func (f *fakePruner) Prune(_ context.Context, _ time.Time, retentionDays int) (int64, error) {
	f.mu.Lock()
	f.days = append(f.days, retentionDays)
	f.mu.Unlock()
	f.called <- struct{}{}

	return 1, f.err
}

func (f *fakePruner) retentions() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]int(nil), f.days...)
}

type fakeRetention struct {
	mu   sync.Mutex
	days int
	err  error
}

func (f *fakeRetention) ResolveRuntime(context.Context) (adminconfig.RuntimeSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	settings := adminconfig.DefaultRuntimeSettings()
	settings.AuditRetentionDays = f.days

	return settings, f.err
}

func (f *fakeRetention) set(days int) {
	f.mu.Lock()
	f.days = days
	f.mu.Unlock()
}

func waitForPrune(t *testing.T, p *fakePruner) {
	t.Helper()

	select {
	case <-p.called:
	case <-time.After(5 * time.Second):
		t.Fatal("the pruner did not run")
	}
}

// The pruner runs at start, then on every tick, reading the retention setting
// each time, and stops when the context ends.
func TestAuditPrunerRunsAtStartAndEveryInterval(t *testing.T) {
	pruner := newFakePruner()
	retention := &fakeRetention{days: 30}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAuditPruner(ctx, pruner, retention, 10*time.Millisecond, discardLogger())
	}()

	waitForPrune(t, pruner) // at start
	retention.set(7)
	for range 3 {
		waitForPrune(t, pruner)
	}
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pruner did not stop on context cancellation")
	}

	days := pruner.retentions()
	if len(days) < 4 || days[0] != 30 || days[len(days)-1] != 7 {
		t.Fatalf("retentions = %v, want the first read 30 and a later one 7", days)
	}
}

func TestAuditPrunerDoesNotRunOnACancelledContext(t *testing.T) {
	pruner := newFakePruner()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runAuditPruner(ctx, pruner, &fakeRetention{days: 30}, time.Hour, discardLogger())
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pruner did not return on a cancelled context")
	}
	if len(pruner.retentions()) != 0 {
		t.Fatal("a cancelled context must not start a prune")
	}
}

// A failure of either step is logged and retried at the next tick; it never
// ends the loop.
func TestAuditPrunerSurvivesFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		pruneErr, settingsErr error
	}{
		"prune fails":    {pruneErr: errors.New("locked")},
		"settings fails": {settingsErr: errors.New("locked")},
	} {
		t.Run(name, func(t *testing.T) {
			pruner := newFakePruner()
			pruner.err = tc.pruneErr
			retention := &fakeRetention{days: 30, err: tc.settingsErr}

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				runAuditPruner(ctx, pruner, retention, 5*time.Millisecond, discardLogger())
			}()

			if tc.settingsErr == nil {
				waitForPrune(t, pruner)
				waitForPrune(t, pruner) // still running after the failure
			} else {
				time.Sleep(50 * time.Millisecond)
				if len(pruner.retentions()) != 0 {
					t.Fatal("without a readable setting nothing may be pruned")
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the pruner did not stop")
			}
		})
	}
}

type blockingPruner struct{}

func (blockingPruner) Prune(ctx context.Context, _ time.Time, _ int) (int64, error) {
	<-ctx.Done()

	return 0, ctx.Err()
}

// A pass that hits its own timeout is logged; only the loop's context ending
// (a shutdown) silences the failure.
func TestPruneAuditLogsItsOwnTimeoutButNotAShutdown(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	pruneAudit(context.Background(), 10*time.Millisecond, blockingPruner{}, &fakeRetention{days: 30}, logger)

	if !strings.Contains(logs.String(), "audit log pruning failed") {
		t.Errorf("a prune that timed out was not logged: %q", logs.String())
	}

	logs.Reset()
	parent, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	pruneAudit(parent, time.Minute, blockingPruner{}, &fakeRetention{days: 30}, logger)

	if logs.Len() != 0 {
		t.Errorf("a prune cut short by shutdown was logged: %q", logs.String())
	}
}
