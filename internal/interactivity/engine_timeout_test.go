package interactivity

import (
	"context"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/systemone"
)

// deadlineClient answers like the fake client and records the deadline the
// request ran under (-1 = none).
type deadlineClient struct {
	answers   map[string]systemone.Answer
	remaining time.Duration
}

func (c *deadlineClient) Evaluate(ctx context.Context, _ systemone.Request) (map[string]systemone.Answer, error) {
	c.remaining = -1
	if deadline, ok := ctx.Deadline(); ok {
		c.remaining = time.Until(deadline)
	}

	return c.answers, nil
}

// The decision request runs under the engine's timeout, from the
// operation's settings snapshot; without one the caller's context bounds it
// alone.
func TestEngineBoundsTheDecisionRequestByItsTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout time.Duration
		check   func(time.Duration) bool
	}{
		"snapshot timeout": {timeout: 2 * time.Minute, check: func(left time.Duration) bool { return left > 110*time.Second && left <= 2*time.Minute }},
		"no timeout":       {timeout: 0, check: func(left time.Duration) bool { return left == -1 }},
	} {
		t.Run(name, func(t *testing.T) {
			deps, _, _, _, _ := testEngineDeps(t)
			client := &deadlineClient{answers: allValidAnswers()}
			deps.Client = client
			deps.Timeout = tc.timeout
			engine, err := NewEngine(deps, discardLogger())
			if err != nil {
				t.Fatalf("new engine: %v", err)
			}

			if _, err := engine.Decide(context.Background(), testInput()); err != nil {
				t.Fatalf("decide: %v", err)
			}
			if !tc.check(client.remaining) {
				t.Fatalf("request deadline %v", client.remaining)
			}
		})
	}
}

// deadlineLeft reports the time left to a context's deadline (-1 = none).
func deadlineLeft(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return -1
	}

	return time.Until(deadline)
}

type deadlinePersona struct {
	*fakePersonaSource
	left time.Duration
}

func (p *deadlinePersona) DecisionPersona(ctx context.Context, chatID int64, model string, settings PersonaSettings) (string, error) {
	p.left = deadlineLeft(ctx)

	return p.fakePersonaSource.DecisionPersona(ctx, chatID, model, settings)
}

type deadlineHistory struct {
	*fakeHistorySource
	left time.Duration
}

func (h *deadlineHistory) DecisionHistory(ctx context.Context, scope state.ConversationScope) (HistorySnapshot, error) {
	h.left = deadlineLeft(ctx)

	return h.fakeHistorySource.DecisionHistory(ctx, scope)
}

// The decision phase runs on its own budgets, not on the caller's context:
// the persona and history reads are bounded by the read timeout, the request
// by the decision timeout, and a caller context without a deadline stays
// without one anywhere else (the target preparation included).
func TestEngineBoundsTheDecisionPhaseSeparately(t *testing.T) {
	deps, _, _, persona, history := testEngineDeps(t)
	client := &deadlineClient{answers: allValidAnswers()}
	personaProbe := &deadlinePersona{fakePersonaSource: persona}
	historyProbe := &deadlineHistory{fakeHistorySource: history}
	deps.Client = client
	deps.Persona = personaProbe
	deps.History = historyProbe
	deps.Timeout = 3 * time.Minute
	deps.ReadTimeout = 10 * time.Second
	engine, err := NewEngine(deps, discardLogger())
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}

	input := testInput()
	targetLeft := time.Duration(0)
	provider := input.HydrateTarget
	input.HydrateTarget = func(ctx context.Context) (state.Message, error) {
		targetLeft = deadlineLeft(ctx)

		return provider(ctx)
	}

	if _, err := engine.Decide(context.Background(), input); err != nil {
		t.Fatalf("decide: %v", err)
	}

	if targetLeft != -1 {
		t.Fatalf("the target preparation keeps the caller's context (its own recognition deadline), got %v", targetLeft)
	}
	for name, left := range map[string]time.Duration{"persona": personaProbe.left, "history": historyProbe.left} {
		if left <= 5*time.Second || left > 10*time.Second {
			t.Fatalf("the %s read must run under the 10s read timeout, got %v", name, left)
		}
	}
	if client.remaining <= 170*time.Second || client.remaining > 3*time.Minute {
		t.Fatalf("the request must run under the 3m decision timeout, got %v", client.remaining)
	}
}
