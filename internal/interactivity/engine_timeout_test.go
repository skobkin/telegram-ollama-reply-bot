package interactivity

import (
	"context"
	"testing"
	"time"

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
