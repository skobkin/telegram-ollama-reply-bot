package transport

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Why an outage was reported.
const (
	reasonPollTimeout    = "poll_timeout"
	reasonTransportError = "transport_error"
	reasonAPIError       = "api_error"
	reasonLostPing       = "http2_ping_timeout"
	reasonPollStalled    = "poll_stalled"
)

// lostPingErrorType is what net/http reports to HTTP2Config.CountError when
// the health check drops a connection.
const lostPingErrorType = "conn_close_lost_ping"

// PollingHealth tracks whether Telegram updates are still being received and
// tells the operator when that changes: one warning when an outage starts, one
// line when it is over. Idle chats are healthy: an empty poll is a success.
type PollingHealth struct {
	logger  *slog.Logger
	timeout time.Duration
	now     func() time.Time

	mu            sync.Mutex
	inFlightSince time.Time
	lastSuccessAt time.Time
	outageSince   time.Time // zero while healthy
	failures      int
}

// NewPollingHealth creates a tracker for polls bounded by pollTimeout.
func NewPollingHealth(logger *slog.Logger, pollTimeout time.Duration) *PollingHealth {
	return &PollingHealth{logger: logger, timeout: pollTimeout, now: time.Now}
}

// Monitor reports, every interval, a poll that outlived its deadline. It does
// not depend on the poll itself, so it still speaks if the deadline fails to
// release the request. It returns when ctx is done.
func (h *PollingHealth) Monitor(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.checkStalled()
		}
	}
}

func (h *PollingHealth) checkStalled() {
	h.mu.Lock()
	defer h.mu.Unlock()

	// The margin keeps a poll that is just being released from counting.
	if h.inFlightSince.IsZero() || h.now().Sub(h.inFlightSince) <= h.timeout+h.timeout/2 {
		return
	}
	h.startOutageLocked("telegram polling is stalled", reasonPollStalled)
}

func (h *PollingHealth) pollStarted() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.inFlightSince = h.now()
}

// pollAbandoned records a poll cut short by shutdown, which is not a failure.
func (h *PollingHealth) pollAbandoned() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.inFlightSince = time.Time{}
}

func (h *PollingHealth) pollSucceeded(updates int) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := h.now()
	h.logger.Debug("telegram poll completed", "duration", now.Sub(h.inFlightSince), "updates", updates)
	if !h.outageSince.IsZero() {
		// The first poll after an outage carries what was sent during it.
		h.logger.Info("telegram polling recovered",
			"outage_duration", now.Sub(h.outageSince),
			"consecutive_failures", h.failures,
			"backlog_updates", updates)
	}
	h.inFlightSince = time.Time{}
	h.outageSince = time.Time{}
	h.lastSuccessAt = now
	h.failures = 0
}

// pollFailed records a failed poll; errorCode is the Bot API one, or zero when
// Telegram sent none.
func (h *PollingHealth) pollFailed(reason string, errorCode int) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.failures++
	h.logger.Debug("telegram poll failed", "duration", h.now().Sub(h.inFlightSince), "reason", reason)
	h.inFlightSince = time.Time{}

	// The error itself is logged by telego, which retries the poll.
	if reason == reasonAPIError {
		var attrs []any
		if errorCode != 0 {
			attrs = append(attrs, "error_code", errorCode)
		}
		h.startOutageLocked("telegram polling is failing, retrying", reason, attrs...)

		return
	}
	h.startOutageLocked("telegram connection is dead, reconnecting", reason)
}

// http2Error receives the HTTP/2 transport's error counter events.
func (h *PollingHealth) http2Error(errorType string) {
	if errorType != lostPingErrorType {
		h.logger.Debug("telegram http2 error", "type", errorType)

		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.startOutageLocked("telegram connection is dead, reconnecting", reasonLostPing)
}

// startOutageLocked warns once per outage, whichever signal comes first.
func (h *PollingHealth) startOutageLocked(message, reason string, attrs ...any) {
	if !h.outageSince.IsZero() {
		return
	}

	// Updates stopped arriving at the last successful poll, not now.
	h.outageSince = h.lastSuccessAt
	if h.outageSince.IsZero() {
		h.outageSince = h.now()
	}
	h.logger.Warn(message, append([]any{"reason", reason}, attrs...)...)
}
