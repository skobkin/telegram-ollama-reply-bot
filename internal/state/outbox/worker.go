package outbox

import (
	"context"
	"errors"
	"slices"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// flushResult is why a flush round ended.
type flushResult int

const (
	// flushDrained: the queue is empty.
	flushDrained flushResult = iota + 1
	// flushSourceLeft: the source is no longer available.
	flushSourceLeft
	// flushRetry: the store is unavailable; retry after a pause or a source
	// change.
	flushRetry
	// flushBlocked: the store is incompatible; retry after a source change.
	flushBlocked
	// flushCanceled: the flushing context is done; the queue is intact.
	flushCanceled
)

type flushReport struct {
	result        flushResult
	flushed, lost int
}

// Start starts the worker: it follows the source into the outbox status and
// flushes the queue while the source is available. It ends with ctx or
// Close. Start after Close or a second Start does nothing.
func (o *Outbox) Start(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.started || o.closing {
		return
	}
	o.started = true
	ctx, o.cancel = context.WithCancel(ctx)
	go o.run(ctx)
}

// Close stops the worker, flushes the queue on ctx when the source is
// available, and counts what is left as lost. It returns the entries it
// stored and those it lost; the caller passes a live, bounded ctx. After
// Close, appends go straight to the store. A second Close returns (0, 0).
func (o *Outbox) Close(ctx context.Context) (flushed, lost int) {
	o.mu.Lock()
	if o.closing {
		o.mu.Unlock()

		return 0, 0
	}
	o.closing = true
	started, cancel := o.started, o.cancel
	o.mu.Unlock()

	close(o.stop)
	if started {
		select {
		case <-o.done:
		case <-ctx.Done():
			// The worker's call outlives the bound: cancel it; the entry
			// goes back to the queue.
			cancel()
			<-o.done
		}
		cancel()
	}

	var rep flushReport
	if ctx.Err() == nil && o.source.Status().State == state.Available {
		rep = o.flush(ctx)
	}

	o.mu.Lock()
	left := len(o.queue)
	o.counters.Lost += int64(left)
	o.queue = nil
	o.bytes = 0
	o.closed = true
	overflow := o.takeOverflowLocked()
	o.mu.Unlock()

	o.logOverflow(overflow)
	if left > 0 {
		o.logger.Warn("history outbox closed with entries left", "lost", left)
	}

	return rep.flushed, rep.lost + left
}

func (o *Outbox) run(ctx context.Context) {
	defer close(o.done)

	pause := flushRetryPause
	var (
		// waiting holds the flush back until the retry timer fires or the
		// source changes.
		waiting bool
		timer   *time.Timer
		retry   <-chan time.Time
	)
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
		}
		timer, retry, waiting = nil, nil, false
	}
	defer stopTimer()

	for {
		// Changed before Status, so a change before Start or during the
		// flush is not missed.
		changed := o.source.Changed()
		src := o.source.Status()
		o.follow(src)
		if src.State != state.Available {
			// Only failures made while the source is available count toward
			// maxFlushAttempts, within one availability period: the ones at
			// the onset of an outage must not add up across outages.
			o.headAttempts = 0
		}
		if src.State == state.Available && !waiting {
			rep := o.flush(ctx)
			if rep.flushed > 0 || rep.lost > 0 {
				// A new head entry, stored or dropped, starts from the
				// first pause.
				pause = flushRetryPause
			}
			switch rep.result {
			case flushCanceled:
				return
			case flushRetry:
				waiting = true
				timer = time.NewTimer(pause)
				retry = timer.C
				pause = min(2*pause, maxFlushRetryPause)
			case flushBlocked:
				waiting = true
			case flushDrained, flushSourceLeft:
			}
		}

		select {
		case <-changed:
			stopTimer()
		case <-retry:
			timer, retry, waiting = nil, nil, false
		case <-o.wake:
		case <-o.stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// follow sets the outbox status from the source's: the source's own status
// unless it is available with entries waiting, which keeps the outbox
// unavailable.
func (o *Outbox) follow(src state.AvailabilityStatus) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if src.State != state.Available || o.depthLocked() == 0 {
		o.cell.Set(src)

		return
	}
	o.cell.Set(state.AvailabilityStatus{State: state.Unavailable, Since: time.Now()})
}

// flush stores the queued entries in order on ctx until the queue is empty,
// the source leaves available, or the store fails in a way that ends the
// round. Only one flusher runs at a time: the worker, then Close.
func (o *Outbox) flush(ctx context.Context) flushReport {
	var rep flushReport
	for {
		src := o.source.Status()
		o.mu.Lock()
		if len(o.queue) == 0 {
			if src.State == state.Available {
				o.cell.Set(state.AvailabilityStatus{State: state.Available, Since: time.Now()})
			}
			overflow := o.takeOverflowLocked()
			o.mu.Unlock()
			o.logOverflow(overflow)
			rep.result = flushDrained

			return rep
		}
		if src.State != state.Available {
			o.mu.Unlock()
			rep.result = flushSourceLeft

			return rep
		}
		e := o.queue[0]
		o.queue[0] = entry{}
		o.queue = o.queue[1:]
		o.inflight = &e
		o.mu.Unlock()

		_, err := o.ConversationStore.AppendMessage(ctx, e.scope, e.msg)
		if err == nil {
			o.settle(e, &o.counters.Flushed)
			rep.flushed++
			if fn := o.onCommitted.Load(); fn != nil {
				(*fn)(ctx, e.scope, e.msg)
			}

			continue
		}
		if result, done := o.failed(ctx, e, err, &rep); done {
			rep.result = result

			return rep
		}
	}
}

// failed handles a failed flush of e: it drops e as lost or puts it back at
// the head of the queue. It reports whether the round ends, and why.
func (o *Outbox) failed(ctx context.Context, e entry, err error, rep *flushReport) (flushResult, bool) {
	ctxErr := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	switch {
	case ctxErr && ctx.Err() != nil:
		o.requeue(e)

		return flushCanceled, true
	case ctxErr || errors.Is(err, state.ErrUnavailable) || errors.Is(err, state.ErrEpochChanged):
		// A context error that is not the flusher's own (the store's call
		// bound ran out) is a failed flush like an unavailable store: it
		// counts toward maxFlushAttempts, and the call may have reached the
		// daemon. An epoch change (the daemon restarted twice inside one call)
		// is retried like an unavailable store: the next call carries the new
		// epoch.
		if e.msg.MessageID == 0 && !o.notApplied(err) {
			// At most once: without an ID the daemon cannot dedupe a second
			// copy.
			o.lose(e, rep)
			msg := "history outbox dropped an entry without a message ID: the daemon may have stored it"
			if errors.Is(err, state.ErrEpochChanged) {
				msg = "history outbox dropped an entry without a message ID: the daemon restarted and rejected it"
			}
			o.logger.Warn(msg, "chat_id", e.scope.ChatID, "topic_id", e.scope.TopicID, "error", err)

			return 0, false
		}
		if e.seq != o.headSeq {
			o.headSeq, o.headAttempts = e.seq, 0
		}
		o.headAttempts++
		if o.headAttempts >= maxFlushAttempts {
			o.lose(e, rep)
			o.logger.Error("history outbox dropped an entry the store never took",
				"chat_id", e.scope.ChatID, "topic_id", e.scope.TopicID, "message_id", e.msg.MessageID,
				"attempts", o.headAttempts, "error", err)

			return 0, false
		}
		o.requeue(e)

		return flushRetry, true
	case errors.Is(err, state.ErrIncompatible):
		o.requeue(e)

		return flushBlocked, true
	default:
		o.lose(e, rep)
		o.logger.Error("history outbox dropped an entry the store rejected",
			"chat_id", e.scope.ChatID, "topic_id", e.scope.TopicID, "message_id", e.msg.MessageID, "error", err)

		return 0, false
	}
}

// settle removes the in-flight entry e and counts it in counter.
func (o *Outbox) settle(e entry, counter *int64) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.inflight = nil
	o.bytes -= e.size
	*counter++
}

func (o *Outbox) lose(e entry, rep *flushReport) {
	o.settle(e, &o.counters.Lost)
	rep.lost++
}

// requeue puts the in-flight entry e back at the head of the queue.
func (o *Outbox) requeue(e entry) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.inflight = nil
	o.queue = slices.Insert(o.queue, 0, e)
}
