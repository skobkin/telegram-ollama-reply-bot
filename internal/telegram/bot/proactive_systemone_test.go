package bot

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/systemone"
)

// syntheticD1Response is a synthetic D1-style rubric reply whose relevance
// reports the median level (3) while its expected level is 2.73.
const syntheticD1Response = `{"model":"/synthetic/models/d1-2B-Q8_0.gguf","answers":{
  "relevance":{"type":"score","score":3,"probabilities":{"0":0.02,"1":0.03,"2":0.15,"3":0.80},"confidence":0.8},
  "intrusion":{"type":"noul","noul":0.1},
  "contribution":{"type":"noul","noul":0.98},
  "react_suitable":{"type":"noul","noul":0.9},
  "reply_suitable":{"type":"noul","noul":0.1}
}}`

// syntheticMalformedD1Response is the same reply with one answer broken: the
// reaction suitability is out of range.
const syntheticMalformedD1Response = `{"model":"/synthetic/models/d1-2B-Q8_0.gguf","answers":{
  "relevance":{"type":"score","score":3,"probabilities":{"0":0.02,"1":0.03,"2":0.15,"3":0.80}},
  "intrusion":{"type":"noul","noul":0.1},
  "contribution":{"type":"noul","noul":0.98},
  "react_suitable":{"type":"noul","noul":1.9},
  "reply_suitable":{"type":"noul","noul":0.1}
}}`

// newRealSystemOneProactiveBot wires the proactive pipeline to the production
// System One client against a backend that answers with response.
func newRealSystemOneProactiveBot(t *testing.T, response string) (*proactiveTestBot, *atomic.Int32) {
	t.Helper()

	hits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(server.Close)

	client, err := systemone.New(systemone.Config{
		BaseURL:          server.URL,
		Timeout:          5 * time.Second,
		MaxResponseBytes: 1 << 20,
		InputBudgetBytes: 96 << 10,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileReactionsHigh
		s.SystemOneModel = "d1-2b"
		s.ChatModel = "generation-model"
	})
	stop := p.bot.SetProactiveDecisions(client, &fakePersonaSource{}, 96*1024, "route-model")
	t.Cleanup(stop)
	p.llm.mu.Lock()
	p.llm.responses = []llm.Response{
		{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "call-1", Name: "set_reaction", Arguments: []byte(`{"emoji":"🎉"}`)},
		}}},
	}
	p.llm.mu.Unlock()

	return p, hits
}

// awaitParticipation blocks until every submitted proactive task has returned,
// including any action turn it ran. It cancels nothing: cancelling could
// suppress the very side effect a test asserts to be absent. Submit registers
// the task before deliver returns, so there is nothing left to race with.
func awaitParticipation(t *testing.T, p *proactiveTestBot) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		p.bot.participation.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("proactive task did not finish")
	}
}

func TestProactiveD1ResponseReacts(t *testing.T) {
	p, _ := newRealSystemOneProactiveBot(t, syntheticD1Response)

	p.deliver(t, proactiveGroupUpdate("great news everyone"))

	awaitParticipation(t, p)

	if requests := p.apiRequests(); len(requests) != 1 || requests[0] != "setMessageReaction" {
		t.Fatalf("react decision must issue exactly one setMessageReaction, got %v", requests)
	}
}

func TestProactiveMalformedD1ResponseHasNoSideEffect(t *testing.T) {
	p, hits := newRealSystemOneProactiveBot(t, syntheticMalformedD1Response)

	p.deliver(t, proactiveGroupUpdate("great news everyone"))

	awaitParticipation(t, p)

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected one decision request, got %d", got)
	}
	if requests := p.apiRequests(); len(requests) != 0 {
		t.Fatalf("malformed answer must make no Telegram calls, got %v", requests)
	}
	if got := p.llm.buildCount(); got != 0 {
		t.Fatalf("malformed answer must not run a turn, got %d builds", got)
	}
	outcomes := p.bot.stats.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Decision.Totals.Outcomes
	if !outcomeCounted(outcomes, statistics.OutcomeInvalidResponse) {
		t.Fatalf("expected one invalid-response outcome, got %+v", outcomes)
	}
}
