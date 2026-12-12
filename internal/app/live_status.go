package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
	"telegram-ollama-reply-bot/internal/telegram/bot"
)

// liveStatusTimeout bounds the store and daemon calls of one live block: they
// run concurrently under it, so a block costs at most about this long.
const liveStatusTimeout = 2 * time.Second

// liveEpochLen is how many leading characters of the daemon epoch are shown.
const liveEpochLen = 8

// The error kinds of the live block, a fixed set: no error text is shown.
const (
	liveErrTimeout      = "timeout"
	liveErrIncompatible = "incompatible"
	liveErrEpochChanged = "epoch_changed"
	liveErrUnavailable  = "unavailable"
	liveErrOther        = "error"
)

// liveStatusSources are what the live block is read from. All funcs are
// required; gate is read for the remote backend only.
type liveStatusSources struct {
	backend    stateBackend
	gate       func() bot.GateStats
	oldSkipped func() int64
	alerts     func() adminalert.Snapshot
}

// newLiveStatus returns the provider of the /stats live block
// (docs/specs/history_service_integration.md §8). Each call computes the
// block afresh; nothing is cached or persisted.
func newLiveStatus(src liveStatusSources) func(context.Context) statistics.LiveStatus {
	return func(ctx context.Context) statistics.LiveStatus {
		return statistics.LiveStatus{
			History: src.history(ctx),
			Alerts:  liveAlerts(src.alerts()),
		}
	}
}

// history builds the history block. The memory backend reads its local
// stores. The remote one makes no call while the monitor says the daemon is
// not available: the store and daemon errors then take that state's kind.
func (src liveStatusSources) history(ctx context.Context) *statistics.HistoryStatus {
	b := src.backend
	availability := b.availability.Status()
	h := &statistics.HistoryStatus{
		Backend: b.backend,
		Availability: statistics.AvailabilityStatus{
			State: availability.State.String(),
			Since: statistics.LiveTime(availability.Since),
		},
		OldMessagesSkipped: src.oldSkipped(),
	}
	if b.monitor == nil {
		readLiveStores(ctx, b, nil).apply(h)

		return h
	}

	daemon := &statistics.DaemonStatus{}
	if monitored := b.monitor.Status().State; monitored != state.Available {
		kind := availabilityErrorKind(monitored)
		h.ConversationsError, h.ImageCacheError, daemon.Error = kind, kind, kind
	} else {
		reads := readLiveStores(ctx, b, b.client.Hello)
		reads.apply(h)
		if reads.helloErr != nil {
			// The Hello error carries transport text: only its kind is shown.
			daemon.Error = stateErrorKind(reads.helloErr)
		} else {
			daemon.BuildVersion = reads.hello.BuildVersion
			daemon.Uptime = statistics.LiveDuration(reads.hello.Uptime)
		}
	}
	// Read after the calls: a Hello or a store call may have seen a restart.
	daemon.Epoch = epochPrefix(b.client.Epoch())
	daemon.EpochChanges = b.epochChanges.Load()
	daemon.ObservedFailures = b.monitor.Stats().ObservedFailures
	h.Daemon = daemon

	gate := src.gate()
	h.Gate = &statistics.GateTotals{
		Closures:       gate.Closures,
		ClosedTotal:    statistics.LiveDuration(gate.ClosedFor),
		ClosedSince:    statistics.LiveTime(gate.ClosedSince),
		CatchUpUpdates: gate.CatchUpUpdates,
	}
	queue := b.outbox.QueueStats()
	h.Outbox = &statistics.OutboxTotals{
		Depth:   queue.Depth,
		Bytes:   queue.Bytes,
		Queued:  queue.Queued,
		Flushed: queue.Flushed,
		Dropped: queue.Dropped,
		Lost:    queue.Lost,
	}

	return h
}

// liveStoreReads are the outcomes of the bounded store and daemon calls.
type liveStoreReads struct {
	conversations    state.ConversationStats
	conversationsErr error
	images           state.ImageStats
	imagesErr        error
	hello            historyd.HelloInfo
	helloErr         error
}

// readLiveStores runs the store Stats calls and, when hello is not nil, the
// daemon Hello concurrently under one liveStatusTimeout deadline.
func readLiveStores(ctx context.Context, b stateBackend, hello func(context.Context) (historyd.HelloInfo, error)) liveStoreReads {
	ctx, cancel := context.WithTimeout(ctx, liveStatusTimeout)
	defer cancel()

	var r liveStoreReads
	var wg sync.WaitGroup
	wg.Go(func() { r.conversations, r.conversationsErr = b.conversations.Stats(ctx) })
	wg.Go(func() { r.images, r.imagesErr = b.images.Stats(ctx) })
	if hello != nil {
		wg.Go(func() { r.hello, r.helloErr = hello(ctx) })
	}
	wg.Wait()

	return r
}

// apply sets the store totals of h, or their error kinds.
func (r liveStoreReads) apply(h *statistics.HistoryStatus) {
	if r.conversationsErr != nil {
		h.ConversationsError = stateErrorKind(r.conversationsErr)
	} else {
		c := r.conversations
		h.Conversations = &statistics.ConversationTotals{
			Streams:           c.Streams,
			Messages:          c.Messages,
			ApproxBytes:       c.ApproxBytes,
			StreamEvictions:   c.StreamEvictions,
			TrimmedMessages:   c.TrimmedMessages,
			SummaryCommits:    c.SummaryCommits,
			SummaryRejections: c.SummaryRejections,
		}
	}
	if r.imagesErr != nil {
		h.ImageCacheError = stateErrorKind(r.imagesErr)
	} else {
		i := r.images
		h.ImageCache = &statistics.ImageCacheTotals{
			Entries:     i.Entries,
			ApproxBytes: i.ApproxBytes,
			Hits:        i.Hits,
			Misses:      i.Misses,
			Evictions:   i.Evictions,
		}
	}
}

// stateErrorKind maps a store or daemon error to its live-block kind; "" for
// nil. Incompatible is checked before unavailable.
func stateErrorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return liveErrTimeout
	case errors.Is(err, state.ErrIncompatible):
		return liveErrIncompatible
	case errors.Is(err, state.ErrEpochChanged):
		return liveErrEpochChanged
	case errors.Is(err, state.ErrUnavailable):
		return liveErrUnavailable
	default:
		return liveErrOther
	}
}

// availabilityErrorKind is the error kind shown while the monitor reports a
// not-available state.
func availabilityErrorKind(a state.Availability) string {
	if a == state.Incompatible {
		return liveErrIncompatible
	}

	return liveErrUnavailable
}

// epochPrefix is the shown part of a daemon epoch.
func epochPrefix(epoch string) string {
	if len(epoch) > liveEpochLen {
		return epoch[:liveEpochLen]
	}

	return epoch
}

// liveAlerts maps the alerter snapshot; Open is never nil.
func liveAlerts(s adminalert.Snapshot) *statistics.AlertsStatus {
	open := make([]statistics.OpenAlert, 0, len(s.Open))
	for _, info := range s.Open {
		open = append(open, statistics.OpenAlert{
			Key:       string(info.Key),
			Since:     statistics.LiveTime(info.Since),
			Notified:  info.Notified,
			Resolving: info.Resolving,
		})
	}

	return &statistics.AlertsStatus{
		Open:         open,
		Raised:       s.Counters.Raised,
		Resolved:     s.Counters.Resolved,
		Events:       s.Counters.Events,
		Sent:         s.Counters.Sent,
		SendFailures: s.Counters.SendFailures,
		Undelivered:  s.Counters.Undelivered,
	}
}
