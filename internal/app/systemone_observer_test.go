package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/systemone"
)

type scriptedEvaluator struct {
	delay   time.Duration
	answers map[string]systemone.Answer
	err     error
}

func (s scriptedEvaluator) Evaluate(context.Context, systemone.Request) (map[string]systemone.Answer, error) {
	time.Sleep(s.delay)

	return s.answers, s.err
}

func routerRows(t *testing.T, c *statistics.Collector) []statistics.LLMRowView {
	t.Helper()

	return c.LLMSnapshot(statistics.LLMFilter{}).Rows
}

func TestObservedSystemOneRecordsRouterRequestsWithOutcomeAndDuration(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err  error
		want statistics.LLMOutcome
	}{
		"ok":       {nil, statistics.LLMOutcomeOK},
		"timeout":  {fmt.Errorf("%w: %w", systemone.ErrUnavailable, context.DeadlineExceeded), statistics.LLMOutcomeTimeout},
		"canceled": {context.Canceled, statistics.LLMOutcomeCanceled},
		"failed":   {errors.New("SECRET-ERROR-TEXT"), statistics.LLMOutcomeFailed},
		"malform":  {systemone.ErrMalformed, statistics.LLMOutcomeFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			collector := statistics.NewCollector(statistics.Config{})
			client := observedSystemOne{inner: scriptedEvaluator{delay: 150 * time.Millisecond, err: tc.err}, observer: collector}
			_, err := client.Evaluate(context.Background(), systemone.Request{Model: "decision-model", State: "SECRET-STATE"})
			if !errors.Is(err, tc.err) && tc.err != nil {
				t.Fatalf("the inner error must pass through: %v", err)
			}

			rows := routerRows(t, collector)
			if len(rows) != 1 {
				t.Fatalf("rows = %+v", rows)
			}
			row := rows[0]
			if row.Kind != "router" || row.Origin != "proactive" || row.Model == nil || *row.Model != "decision-model" || row.Requests != 1 {
				t.Fatalf("row = %+v", row)
			}
			outcomes := map[statistics.LLMOutcome]uint64{
				statistics.LLMOutcomeOK: row.Outcomes.OK, statistics.LLMOutcomeTimeout: row.Outcomes.Timeout,
				statistics.LLMOutcomeCanceled: row.Outcomes.Canceled, statistics.LLMOutcomeFailed: row.Outcomes.Failed,
			}
			if outcomes[tc.want] != 1 {
				t.Fatalf("outcomes = %+v, want %s", row.Outcomes, tc.want)
			}
			if row.Tokens.UsageRequests != 0 {
				t.Fatalf("decisions report no tokens: %+v", row.Tokens)
			}
			// The 150 ms call must land above the first (under 100 ms) bin.
			if len(row.Latency.Counts) == 0 || row.Latency.Counts[0] != 0 {
				t.Fatalf("the duration must be recorded: %+v", row.Latency)
			}
			if blob := fmt.Sprintf("%+v", rows); strings.Contains(blob, "SECRET") {
				t.Fatalf("content leaked into the dataset: %s", blob)
			}
		})
	}
}

func TestObservedSystemOneOriginFollowsTheContext(t *testing.T) {
	t.Parallel()

	collector := statistics.NewCollector(statistics.Config{})
	client := observedSystemOne{inner: scriptedEvaluator{}, observer: collector}
	req := systemone.Request{Model: "m"}
	for _, ctx := range []context.Context{
		context.Background(),
		llm.ContextWithOrigin(context.Background(), llm.OriginExplicit),
		llm.ContextWithOrigin(context.Background(), llm.OriginProactive),
	} {
		if _, err := client.Evaluate(ctx, req); err != nil {
			t.Fatal(err)
		}
	}

	byOrigin := map[string]uint64{}
	for _, row := range routerRows(t, collector) {
		byOrigin[row.Origin] += row.Requests
	}
	if byOrigin["proactive"] != 2 || byOrigin["explicit"] != 1 || len(byOrigin) != 2 {
		t.Fatalf("by origin = %v", byOrigin)
	}
}

func TestObservedSystemOneSkipsRequestsNeverSent(t *testing.T) {
	t.Parallel()

	for _, err := range []error{systemone.ErrNotConfigured, fmt.Errorf("%w: model is required", systemone.ErrInvalidRequest)} {
		collector := statistics.NewCollector(statistics.Config{})
		client := observedSystemOne{inner: scriptedEvaluator{err: err}, observer: collector}
		if _, got := client.Evaluate(context.Background(), systemone.Request{}); !errors.Is(got, err) {
			t.Fatalf("got %v", got)
		}
		if rows := routerRows(t, collector); len(rows) != 0 {
			t.Fatalf("nothing was sent for %v, got %+v", err, rows)
		}
	}
}

func TestConnectLLMMetricsSkipsAbsentServices(t *testing.T) {
	t.Parallel()

	connectLLMMetrics(statistics.NewCollector(statistics.Config{}), nil, nil)
}

// A decorator wired without an observer still passes the call through.
func TestObservedSystemOneWithoutAnObserverPassesThrough(t *testing.T) {
	t.Parallel()

	want := map[string]systemone.Answer{"a": {}}
	client := observedSystemOne{inner: scriptedEvaluator{answers: want}}

	got, err := client.Evaluate(context.Background(), systemone.Request{Model: "decision-model"})
	if err != nil || len(got) != 1 {
		t.Fatalf("answers = %v, err = %v", got, err)
	}
}
