package systemone

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// A base URL with a path is used as given, like the LLM backend URL. Only a
// bare server address, the form documented before, gets /v1 added.
func TestClientResolvesEndpointsFromBaseURL(t *testing.T) {
	cases := []struct {
		name   string
		suffix string
		prefix string
	}{
		{name: "bare address", suffix: "", prefix: "/v1"},
		{name: "bare address with slash", suffix: "/", prefix: "/v1"},
		{name: "versioned", suffix: "/v1", prefix: "/v1"},
		{name: "versioned with slash", suffix: "/v1/", prefix: "/v1"},
		{name: "path without version", suffix: "/gateway", prefix: "/gateway"},
		{name: "mounted versioned", suffix: "/gateway/v1", prefix: "/gateway/v1"},
		{name: "other version segment", suffix: "/api/paas/v4", prefix: "/api/paas/v4"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths := make(chan string, 2)
			client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths <- r.URL.Path
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":[{"id":"laya"}]}`))

					return
				}
				_, _ = w.Write([]byte(referenceResponse))
			}), func(cfg *Config) {
				cfg.BaseURL += tc.suffix
			})

			if _, err := client.Evaluate(context.Background(), Request{Model: "laya", State: "s", Questions: referenceQuestions()}); err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got, want := <-paths, tc.prefix+"/systemone"; got != want {
				t.Errorf("evaluate path = %q, want %q", got, want)
			}

			if _, err := client.ListModels(context.Background()); err != nil {
				t.Fatalf("list models: %v", err)
			}
			if got, want := <-paths, tc.prefix+"/models"; got != want {
				t.Errorf("models path = %q, want %q", got, want)
			}
		})
	}
}

// A 404 stays an availability failure for statistics and is additionally
// marked as not found, so callers can tell it will not heal by retrying.
func TestEvaluateMarksNotFound(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}), nil)

		_, err := client.Evaluate(context.Background(), Request{Model: "laya", State: "s", Questions: referenceQuestions()})
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("status %d: expected ErrUnavailable, got %v", status, err)
		}
		if got, want := errors.Is(err, ErrNotFound), status == http.StatusNotFound; got != want {
			t.Errorf("status %d: errors.Is(err, ErrNotFound) = %t, want %t", status, got, want)
		}
	}
}
