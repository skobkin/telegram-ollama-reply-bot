package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthZeroValueIsStarting(t *testing.T) {
	var h Health
	if got := h.State(); got != StateStarting {
		t.Fatalf("zero value state = %q, want %q", got, StateStarting)
	}
	h.SetReady()
	if got := h.State(); got != StateOK {
		t.Fatalf("state after SetReady = %q, want %q", got, StateOK)
	}
}

func TestHealthPausedSource(t *testing.T) {
	var h Health
	paused := true
	h.SetPausedSource(func() bool { return paused })
	if got := h.State(); got != StateStarting {
		t.Fatalf("paused before SetReady = %q, want %q", got, StateStarting)
	}
	h.SetReady()
	if got := h.State(); got != StatePaused {
		t.Fatalf("paused after SetReady = %q, want %q", got, StatePaused)
	}
	paused = false
	if got := h.State(); got != StateOK {
		t.Fatalf("resumed = %q, want %q", got, StateOK)
	}
	paused = true
	h.SetPausedSource(nil)
	if got := h.State(); got != StateOK {
		t.Fatalf("without a source = %q, want %q", got, StateOK)
	}
}

func TestHealthHandler(t *testing.T) {
	ready := &Health{}
	ready.SetReady()
	paused := &Health{}
	paused.SetPausedSource(func() bool { return true })
	paused.SetReady()

	tests := []struct {
		name       string
		health     *Health
		method     string
		wantStatus int
		wantBody   string
	}{
		{"starting", &Health{}, http.MethodGet, http.StatusServiceUnavailable, "starting"},
		{"ok", ready, http.MethodGet, http.StatusOK, "ok"},
		{"paused", paused, http.MethodGet, http.StatusOK, "paused"},
		{"post", ready, http.MethodPost, http.StatusMethodNotAllowed, ""},
		{"head", ready, http.MethodHead, http.StatusMethodNotAllowed, ""},
		{"delete", ready, http.MethodDelete, http.StatusMethodNotAllowed, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.health.handler().ServeHTTP(rec, httptest.NewRequest(tc.method, "/healthz", nil))

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusMethodNotAllowed {
				if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
					t.Errorf("Allow = %q, want GET", allow)
				}

				return
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Errorf("body = %q, want exactly %q", got, tc.wantBody)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
				t.Errorf("Content-Type = %q, want text/plain", ct)
			}
		})
	}
}
