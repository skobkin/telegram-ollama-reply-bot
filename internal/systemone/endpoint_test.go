package systemone

import (
	"context"
	"net/http"
	"testing"
)

// The documented base URL form matches the other OpenAI-style sections and
// includes /v1; the server root, the only form accepted before, keeps working.
func TestClientResolvesEndpointsFromEitherBaseURLForm(t *testing.T) {
	cases := []struct {
		name   string
		suffix string
		prefix string
	}{
		{name: "server root", suffix: "", prefix: "/v1"},
		{name: "server root with slash", suffix: "/", prefix: "/v1"},
		{name: "versioned", suffix: "/v1", prefix: "/v1"},
		{name: "versioned with slash", suffix: "/v1/", prefix: "/v1"},
		{name: "mounted root", suffix: "/gateway", prefix: "/gateway/v1"},
		{name: "mounted versioned", suffix: "/gateway/v1", prefix: "/gateway/v1"},
		{name: "segment merely ending in v1", suffix: "/apiv1", prefix: "/apiv1/v1"},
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
