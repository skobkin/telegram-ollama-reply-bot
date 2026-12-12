package httpserver

import (
	"io"
	"net/http"
	"sync/atomic"
)

// Health states reported by GET /healthz.
const (
	StateStarting = "starting"
	StateOK       = "ok"
	// StatePaused is a started bot that holds Telegram updates while its
	// history daemon cannot serve. It is served with status 200: restarting
	// a paused bot does not fix a history outage.
	StatePaused = "paused"
)

// Health holds the bot's liveness state. The zero value reports "starting";
// the bot flips it once startup is complete. Safe for concurrent use.
type Health struct {
	ready  atomic.Bool
	paused atomic.Pointer[func() bool]
}

// SetReady marks startup as complete: /healthz answers "ok" (or "paused")
// from now on.
func (h *Health) SetReady() { h.ready.Store(true) }

// SetPausedSource sets the function asked, on every request after startup,
// whether the bot is paused. It must be cheap and must not block. Nil
// removes it.
func (h *Health) SetPausedSource(paused func() bool) {
	if paused == nil {
		h.paused.Store(nil)

		return
	}
	h.paused.Store(&paused)
}

// State returns the current state word.
func (h *Health) State() string {
	if !h.ready.Load() {
		return StateStarting
	}
	if paused := h.paused.Load(); paused != nil && (*paused)() {
		return StatePaused
	}

	return StateOK
}

// healthy reports whether a state is served with status 200.
func healthy(state string) bool {
	return state == StateOK || state == StatePaused
}

// handler serves GET /healthz: no authentication, one state word and nothing
// else, 200 for ok and paused and 503 for every other state.
func (h *Health) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)

			return
		}

		state := h.State()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if !healthy(state) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = io.WriteString(w, state)
	})
}
