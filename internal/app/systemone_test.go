package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/config"
)

func systemOneTestConfig(mainURL, ownURL string) *config.Config {
	cfg := &config.Config{}
	cfg.LLM.Backends.OpenAICompat = config.OpenAICompatBackendConfig{BaseURL: mainURL, APIToken: "main-token"}
	cfg.SystemOne = config.SystemOneConfig{
		BaseURL:          ownURL,
		Timeout:          time.Second,
		MaxResponseBytes: 1 << 20,
		InputBudgetBytes: 1 << 20,
	}

	if ownURL != "" {
		cfg.SystemOne.APIKey = "own-key"
	}

	return cfg
}

func TestNewSystemOneClientEndpointSelection(t *testing.T) {
	t.Parallel()

	var requests []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"data":[{"id":"d1"}]}`))
	}))
	t.Cleanup(server.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for name, tc := range map[string]struct {
		cfg  *config.Config
		want string
	}{
		"inherits the main connector": {systemOneTestConfig(server.URL+"/main/v1", ""), "/main/v1/models Bearer main-token"},
		"own endpoint wins":           {systemOneTestConfig(server.URL+"/main/v1", server.URL+"/own/v1"), "/own/v1/models Bearer own-key"},
	} {
		client, err := newSystemOneClient(tc.cfg, logger)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		requests = nil

		if _, err := client.ListModels(context.Background()); err != nil {
			t.Fatalf("%s: list models: %v", name, err)
		}

		if len(requests) != 1 || requests[0] != tc.want {
			t.Fatalf("%s: requests = %q, want %q", name, requests, tc.want)
		}
	}
}

// An inherited endpoint the decision client cannot use turns the feature off;
// the operator asked for no decision backend, so it must not refuse the boot.
func TestNewSystemOneClientUnusableMainConnector(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, mainURL := range []string{"", "unix:///run/llm.sock"} {
		client, err := newSystemOneClient(systemOneTestConfig(mainURL, ""), logger)
		if err != nil {
			t.Fatalf("%q: %v", mainURL, err)
		}

		if client.Configured() {
			t.Fatalf("%q: expected an unconfigured client", mainURL)
		}
	}
}

// A broken dedicated endpoint still refuses the boot.
func TestNewSystemOneClientRejectsBrokenOwnEndpoint(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	if _, err := newSystemOneClient(systemOneTestConfig("http://main.test/v1", "ftp://decide.test"), logger); err == nil {
		t.Fatal("expected an error")
	}
}
