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

func TestHealthHandler(t *testing.T) {
	ready := &Health{}
	ready.SetReady()

	tests := []struct {
		name       string
		health     *Health
		method     string
		wantStatus int
		wantBody   string
	}{
		{"starting", &Health{}, http.MethodGet, http.StatusServiceUnavailable, "starting"},
		{"ok", ready, http.MethodGet, http.StatusOK, "ok"},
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
