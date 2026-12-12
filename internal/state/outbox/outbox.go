// Package outbox queues the history appends that cannot reach the history
// daemon and stores them, in order, once it answers again
// (docs/specs/history_service_integration.md §6). The queue lives in RAM, is
// bounded, and is never read: it is not a second store.
package outbox

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

const (
	defaultMaxEntries = 1000
	defaultMaxBytes   = 4 << 20
	// entryOverhead is added to the string bytes of every entry.
	entryOverhead = 256
	// flushRetryPause is the first pause after a failed flush; it doubles up
	// to maxFlushRetryPause and is reset by any stored or dropped entry.
	flushRetryPause    = time.Second
	maxFlushRetryPause = 30 * time.Second
	// maxFlushAttempts is how many times the head entry may fail within one
	// period in which the source reports available before it is dropped as
	// lost: a message the daemon never stores must not pause the bot forever.
	// The count starts over when the source leaves available.
	maxFlushAttempts = 5
)

// CommitFunc runs after a queued entry is stored, on the flushing goroutine.
type CommitFunc func(ctx context.Context, scope state.ConversationScope, msg state.Message)

// Config configures an Outbox.
type Config struct {
	// Store is the remote store the outbox wraps. Required.
	Store state.ConversationStore
	// Source reports whether Store can serve (the availability monitor).
	// Required.
	Source state.AvailabilitySource
	// NotApplied reports that a failed append certainly did not reach the
	// daemon (historyd.NotSent); nil means never.
	NotApplied func(error) bool
	// Logger receives the outbox logs; nil means slog.Default().
	Logger *slog.Logger
	// MaxEntries bounds the queue length; 0 means 1000.
	MaxEntries int
	// MaxBytes bounds the queue size; 0 means 4 MiB.
	MaxBytes int64
}

// Stats are the outbox's current depth and its counters since New.
type Stats struct {
	// Depth and Bytes describe the queue now, the entry being flushed
	// included.
	Depth int
	Bytes int64
	// Queued counts every entry ever queued, Flushed the queued entries
	// stored, Dropped those dropped for overflow, and Lost the messages given
	// up otherwise (rejected, never stored, left at Close, or an unqueued
	// append without a message ID that may have been stored).
	Queued, Flushed, Dropped, Lost int64
}

type entry struct {
	scope state.ConversationScope
	msg   state.Message
	size  int64
	// seq identifies the entry for the attempt count of the flusher.
	seq uint64
}

// Outbox is a state.ConversationStore that queues appends while its store
// cannot take them and flushes them in order. Every other operation goes to
// the store. It is also a state.AvailabilitySource: Available only while the
// source is available, the queue is empty and no flush runs.
type Outbox struct {
	state.ConversationStore

	source     state.AvailabilitySource
	notApplied func(error) bool
	logger     *slog.Logger
	maxEntries int
	maxBytes   int64

	cell        *state.AvailabilityCell
	onCommitted atomic.Pointer[CommitFunc]

	// wake tells the worker that an entry was queued; capacity 1 keeps at
	// most one signal pending.
	wake chan struct{}
	// stop is closed by Close; done is closed when the worker ends.
	stop chan struct{}
	done chan struct{}

	mu sync.Mutex
	// queue holds the waiting entries, oldest first; inflight is the entry
	// being flushed, taken off the queue's head and still counted in bytes.
	queue    []entry
	inflight *entry
	bytes    int64
	nextSeq  uint64
	counters Stats
	// overflowDrops counts the drops of the overflow episode in progress,
	// reported when the queue drains or at Close.
	overflowDrops int64
	started       bool
	// closing is set when Close begins; closed when it has finished and
	// appends pass straight through.
	closing bool
	closed  bool
	cancel  context.CancelFunc

	// headSeq and headAttempts belong to the flusher (the worker, then
	// Close): the failed attempts of the current head entry.
	headSeq      uint64
	headAttempts int
}

// New returns an outbox over cfg.Store in direct mode. It does nothing in
// the background until Start.
func New(cfg Config) *Outbox {
	notApplied := cfg.NotApplied
	if notApplied == nil {
		notApplied = func(error) bool { return false }
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultMaxEntries
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}

	return &Outbox{
		ConversationStore: cfg.Store,
		source:            cfg.Source,
		notApplied:        notApplied,
		logger:            logger,
		maxEntries:        maxEntries,
		maxBytes:          maxBytes,
		cell:              state.NewAvailabilityCell(cfg.Source.Status()),
		wake:              make(chan struct{}, 1),
		stop:              make(chan struct{}),
		done:              make(chan struct{}),
	}
}

// Status returns the outbox's own availability.
func (o *Outbox) Status() state.AvailabilityStatus { return o.cell.Status() }

// Changed returns a channel closed at the next State change of Status.
func (o *Outbox) Changed() <-chan struct{} { return o.cell.Changed() }

// OperationTimeout forwards the store's budget of one call for
// state.RecordBudget; 0 when the store has none.
func (o *Outbox) OperationTimeout() time.Duration {
	bounded, ok := o.ConversationStore.(interface{ OperationTimeout() time.Duration })
	if !ok {
		return 0
	}

	return bounded.OperationTimeout()
}

// SetOnCommitted sets the callback run after each queued entry is stored;
// nil removes it. It may be called at any time.
func (o *Outbox) SetOnCommitted(fn CommitFunc) {
	if fn == nil {
		o.onCommitted.Store(nil)

		return
	}
	o.onCommitted.Store(&fn)
}

// QueueStats returns the current depth and the counters. (Stats is the
// store's content-free aggregates, forwarded from the store.)
func (o *Outbox) QueueStats() Stats {
	o.mu.Lock()
	defer o.mu.Unlock()

	s := o.counters
	s.Depth = o.depthLocked()
	s.Bytes = o.bytes

	return s
}

// AppendMessage queues msg, returning AppendQueued, while the queue holds
// anything, a flush runs or the source is not available. Otherwise it calls
// the store and queues the message when the store is unavailable, unless the
// message has no ID and may have been stored. After Close it calls the store
// only.
func (o *Outbox) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	if err := ctx.Err(); err != nil {
		return state.AppendResult{}, err
	}

	o.mu.Lock()
	closed := o.closed
	if !closed && o.queueModeLocked() {
		o.enqueueLocked(scope, msg)
		o.mu.Unlock()
		o.signal()

		return state.AppendResult{Status: state.AppendQueued}, nil
	}
	o.mu.Unlock()

	// The call is made outside the mutex: a stalled store must not serialize
	// every append. Appends in flight when an outage starts are queued in the
	// order they fail.
	result, err := o.ConversationStore.AppendMessage(ctx, scope, msg)
	if closed || !errors.Is(err, state.ErrUnavailable) {
		return result, err
	}
	if msg.MessageID == 0 && !o.notApplied(err) {
		// At most once: the daemon may have stored it, and without an ID it
		// cannot dedupe a second copy.
		o.mu.Lock()
		o.counters.Lost++
		o.mu.Unlock()
		o.logger.Warn("history append without a message ID lost: the daemon may have stored it",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID, "error", err)

		return result, err
	}

	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()

		return result, err
	}
	o.enqueueLocked(scope, msg)
	o.mu.Unlock()
	o.signal()

	return state.AppendResult{Status: state.AppendQueued}, nil
}

func (o *Outbox) queueModeLocked() bool {
	return len(o.queue) > 0 || o.inflight != nil || o.source.Status().State != state.Available
}

func (o *Outbox) depthLocked() int {
	if o.inflight != nil {
		return len(o.queue) + 1
	}

	return len(o.queue)
}

// enqueueLocked queues a copy of msg, drops the oldest waiting entries while
// a limit is exceeded, and makes the outbox status unavailable.
func (o *Outbox) enqueueLocked(scope state.ConversationScope, msg state.Message) {
	o.nextSeq++
	e := entry{scope: scope, msg: cloneMessage(msg), size: entrySize(msg), seq: o.nextSeq}
	o.queue = append(o.queue, e)
	o.bytes += e.size
	o.counters.Queued++
	for len(o.queue) > 0 && (o.depthLocked() > o.maxEntries || o.bytes > o.maxBytes) {
		o.bytes -= o.queue[0].size
		o.queue[0] = entry{}
		o.queue = o.queue[1:]
		o.counters.Dropped++
		o.overflowDrops++
	}

	src := o.source.Status()
	if src.State == state.Available {
		o.cell.Set(state.AvailabilityStatus{State: state.Unavailable, Since: time.Now()})
	} else {
		o.cell.Set(src)
	}
}

// signal wakes the worker without blocking.
func (o *Outbox) signal() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// takeOverflowLocked ends the overflow episode and returns its drop count.
func (o *Outbox) takeOverflowLocked() int64 {
	n := o.overflowDrops
	o.overflowDrops = 0

	return n
}

func (o *Outbox) logOverflow(dropped int64) {
	if dropped == 0 {
		return
	}
	o.logger.Warn("history outbox dropped its oldest entries",
		"dropped", dropped, "max_entries", o.maxEntries, "max_bytes", o.maxBytes)
}

// entrySize is the string bytes of msg and its quoted chain plus
// entryOverhead.
func entrySize(msg state.Message) int64 {
	return entryOverhead + stringBytes(msg)
}

func stringBytes(msg state.Message) int64 {
	n := len(msg.Name) + len(msg.Username) + len(msg.Text) + len(msg.Image)
	if msg.ImageMeta != nil {
		n += len(msg.ImageMeta.FileID) + len(msg.ImageMeta.FileUniqueID)
	}
	if msg.Attachment != nil {
		n += len(msg.Attachment.Kind) + len(msg.Attachment.Label)
	}
	for _, r := range msg.Reactions {
		n += len(r.Name) + len(r.Username) + len(r.Emoji)
	}
	size := int64(n)
	if msg.ReplyTo != nil {
		size += stringBytes(*msg.ReplyTo)
	}

	return size
}

// cloneMessage copies msg deeply, so a queued entry does not share memory
// with the caller.
func cloneMessage(msg state.Message) state.Message {
	c := msg
	if msg.ReplyTo != nil {
		reply := cloneMessage(*msg.ReplyTo)
		c.ReplyTo = &reply
	}
	if msg.ImageMeta != nil {
		meta := *msg.ImageMeta
		c.ImageMeta = &meta
	}
	if msg.Attachment != nil {
		attachment := *msg.Attachment
		c.Attachment = &attachment
	}
	c.Reactions = slices.Clone(msg.Reactions)

	return c
}
