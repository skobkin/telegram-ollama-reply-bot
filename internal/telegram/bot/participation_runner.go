package bot

import (
	"context"
	"log/slog"
	"sync"
)

// participationRunner executes proactive decision tasks with per-chat
// serialization and a tracked lifecycle. At most one decision/action is in
// flight per chat — waiting tasks park on a buffered token channel, which
// keeps the wait genuinely cancellable (a plain mutex lock is not) — while
// tasks for different chats run concurrently and nothing is ever dropped.
// No ordering guarantee is claimed between queued tasks of one chat.
//
// The runner owns cancellation only: the task sets its own deadline once it
// has read the operation's settings, so the processing timeout comes from
// the same snapshot as everything else the operation does.
type participationRunner struct {
	ctx    context.Context
	cancel context.CancelFunc
	logger *slog.Logger

	wg     sync.WaitGroup
	mu     sync.Mutex
	slots  map[int64]chan struct{}
	closed bool
}

func newParticipationRunner(parent context.Context, logger *slog.Logger) *participationRunner {
	ctx, cancel := context.WithCancel(parent)

	return &participationRunner{
		ctx:    ctx,
		cancel: cancel,
		logger: logger,
		slots:  make(map[int64]chan struct{}),
	}
}

// Submit schedules one proactive task for the chat. It returns false when
// the runner is already shutting down — no new tasks exist after Close.
// Exactly one of task and onDiscard runs: an accepted task whose goroutine
// exits before the callback starts (cancelled while parked on the chat
// slot, or at the post-acquisition re-check) invokes onDiscard instead, so
// callers can account for accepted-but-never-executed work. A nil onDiscard
// is allowed.
func (r *participationRunner) Submit(chatID int64, task func(ctx context.Context), onDiscard func()) bool {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()

		return false
	}
	slot := r.slots[chatID]
	if slot == nil {
		slot = make(chan struct{}, 1)
		r.slots[chatID] = slot
	}
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()

		select {
		case slot <- struct{}{}:
		case <-r.ctx.Done():
			// Shutdown while waiting: the task ends without evaluating
			// anything, and the update was already recorded in history by
			// the middleware — nothing is dropped mid-flight.
			r.discard(onDiscard)

			return
		}
		defer func() { <-slot }()

		// Cancellation re-check: with both select branches ready Go may
		// pick either, so shutdown can win the race — bail before any
		// settings read or inference starts, so a cancellation racing slot
		// acquisition can never initiate a proactive action.
		if r.ctx.Err() != nil {
			r.discard(onDiscard)

			return
		}

		// The task sets its deadline after its settings read: slot waiting
		// time never consumes the inference budget.
		task(r.ctx)
	}()

	return true
}

// discard runs the caller's discard hook, tolerating nil.
func (r *participationRunner) discard(onDiscard func()) {
	if onDiscard != nil {
		onDiscard()
	}
}

// Close cancels the lifecycle: waiting tasks exit through their select,
// executing tasks observe cancellation through their task contexts
// (in-flight HTTP aborts) and finish, and Close blocks until every task has
// exited. Submissions are rejected afterwards.
func (r *participationRunner) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()

		return
	}
	r.closed = true
	r.mu.Unlock()

	r.cancel()
	r.wg.Wait()
}
