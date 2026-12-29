package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
)

type observerCatcher struct{ observer search.Observer }

func (c *observerCatcher) SetObserver(observer search.Observer) { c.observer = observer }

func newWiringAlerter(t *testing.T) *adminalert.Alerter {
	t.Helper()

	alerter, err := adminalert.New(adminalert.Config{
		Sender: &fakeAlertSender{},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("adminalert.New: %v", err)
	}
	t.Cleanup(alerter.Close)

	return alerter
}

// registered reports whether a key is taken: registering it again fails.
func registered(a *adminalert.Alerter, key adminalert.Key) bool {
	return a.Register(adminalert.Spec{Key: key, Kind: adminalert.KindIncident, Title: "probe"}) != nil
}

func TestSetUpAlerts(t *testing.T) {
	t.Parallel()

	operational := []adminalert.Key{
		alertLLMChatFailing, alertDatabaseFailing, alertReminderRejected,
		alertSchedulerStopped, alertSearchRejected, alertSearchRejectedAtBoot,
	}
	for backend, history := range map[string]bool{config.StateBackendMemory: false, config.StateBackendRemote: true} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()

			alerter := newWiringAlerter(t)
			router := &observerCatcher{}
			if _, err := setUpAlerts(alerter, backend, router, map[string]string{"kagi": "rejected"}, time.Now); err != nil {
				t.Fatalf("setUpAlerts: %v", err)
			}

			// What the boot probe found is raised now that there is an alerter.
			requireRaised(t, alerter.Snapshot(), alertSearchRejectedAtBoot)
			if router.observer == nil {
				t.Fatal("the search router is not observed")
			}
			router.observer([]string{"tavily"}, "tavily", provider.NewError("tavily", provider.ErrorKindAuthFailed))
			requireRaised(t, alerter.Snapshot(), alertSearchRejected)

			for _, key := range operational {
				if !registered(alerter, key) {
					t.Errorf("%s is not registered", key)
				}
			}
			if got := registered(alerter, alertHistorydUnavailable); got != history {
				t.Errorf("history keys registered = %v, want %v", got, history)
			}
		})
	}
}

type failingDoer struct{}

func (failingDoer) Do(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("{}")),
	}, nil
}

// The main service's one observer slot feeds both the statistics and the alert.
func TestConnectLLMObservers(t *testing.T) {
	t.Parallel()

	cfg := config.LLMConfig{}
	cfg.Backends.OpenAICompat.BaseURL = "http://llm.invalid/v1"
	service := func() *llm.Service {
		s, err := llm.NewService(cfg, nil, nil, failingDoer{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("llm.NewService: %v", err)
		}

		return s
	}
	main, image := service(), service()

	clock := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	alerter := newWiringAlerter(t)
	ops, err := newOperationalAlerts(alerter, func() time.Time { return clock })
	if err != nil {
		t.Fatalf("newOperationalAlerts: %v", err)
	}
	collector := statistics.NewCollector(statistics.Config{})
	connectLLMObservers(collector, ops, main, image)

	for range 3 {
		_, _ = main.Generate(context.Background(), llm.Request{Feature: llm.FeatureChat, Model: "m"})
		clock = clock.Add(llmFailureSpan / 2)
	}
	_, _ = image.Generate(context.Background(), llm.Request{Feature: llm.FeatureImageRecognition, Model: "m"})

	requireRaised(t, alerter.Snapshot(), alertLLMChatFailing)
	kinds := map[string]uint64{}
	for _, v := range collector.LLMSnapshot(statistics.LLMFilter{}).ByKind {
		kinds[v.Kind] = v.Requests
	}
	if kinds["chat"] != 3 || kinds["image"] != 1 {
		t.Fatalf("collected by kind = %v", kinds)
	}
}
