package httpserver

import (
	"io"
	"net/http"
	"sync/atomic"
)

// Health states reported by GET /healthz.
//
// REBASE(#231): the history daemon's `paused` state joins these. It is
// served with status 200 (restarting a paused bot does not fix a history
// outage) and `app health bot` already exits 0 for it.
const (
	StateStarting = "starting"
	StateOK       = "ok"
)

// Health holds the bot's liveness state. The zero value reports "starting";
// the bot flips it once startup is complete. Safe for concurrent use.
type Health struct {
	ready atomic.Bool
}

// SetReady marks startup as complete: /healthz answers "ok" from now on.
func (h *Health) SetReady() { h.ready.Store(true) }

// State returns the current state word.
func (h *Health) State() string {
	if h.ready.Load() {
		return StateOK
	}

	return StateStarting
}

// handler serves GET /healthz: no authentication, one state word and nothing
// else, 200 for ok and 503 for every other state.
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
		if state != StateOK {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = io.WriteString(w, state)
	})
}
