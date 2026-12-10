package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
)

func runtimeWith(change func(*adminconfig.RuntimeSettings)) *adminconfig.RuntimeSettings {
	runtime := adminconfig.DefaultRuntimeSettings()
	change(&runtime)

	return &runtime
}

// The decision request carries only the newest messages of the decision
// history limit, however long the reply window is.
func TestDecisionHistoryFollowsTheSettingsSnapshot(t *testing.T) {
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) {
			r.HistoryWindow = 15
			r.DecisionHistoryLimit = 2
		})
	})
	scope := state.ConversationScope{ChatID: -100999}
	for i := 1; i <= 6; i++ {
		p.history.AppendMessage(scope, state.Message{
			MessageID: 100 + i,
			Name:      "Dana",
			Text:      fmt.Sprintf("seeded-note-%d", i),
			ChatID:    -100999,
			CreatedAt: time.Now().Add(time.Duration(i-10) * time.Minute),
		})
	}
	client := &fakeDecisionClient{answers: decisionAnswers(0.9, 0.0, 0.0)}
	stop := p.bot.SetProactiveDecisions(client, &fakePersonaSource{}, 96*1024, "route-model")
	t.Cleanup(stop)

	p.deliver(t, proactiveGroupUpdate("fresh chatter for evaluation"))
	waitFor(t, func() bool { return client.calls() >= 1 })

	client.mu.Lock()
	encoded, err := json.Marshal(client.requests[0])
	client.mu.Unlock()
	if err != nil {
		t.Fatalf("marshal decision request: %v", err)
	}
	body := string(encoded)
	// The trigger is recorded into history before the decision, so the two
	// newest history entries are the last seeded note and the trigger.
	if strings.Contains(body, "seeded-note-4") || !strings.Contains(body, "seeded-note-6") {
		t.Fatalf("the decision must see only the newest messages: %s", body)
	}
}

// One snapshot timeout covers the whole explicit turn.
func TestProcessingTimeoutComesFromTheSettingsSnapshot(t *testing.T) {
	b := &Bot{ctx: context.Background(), stats: statistics.NewCollector(statistics.Config{})}

	ctx, cancel := b.withProcessingDeadline(context.Background(), 2*time.Minute)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 110*time.Second || time.Until(deadline) > 2*time.Minute {
		t.Fatalf("deadline %v (%v)", deadline, ok)
	}

	err := b.withinProcessingDeadline(ctx, func(context.Context) error { return context.DeadlineExceeded }, nil)
	if !errors.Is(err, ErrRequestTimeout) {
		t.Fatalf("a deadline error maps to ErrRequestTimeout, got %v", err)
	}
}

// The participation deadline starts after the operation snapshot is taken,
// from that snapshot's processing timeout.
func TestParticipationDeadlineUsesTheSnapshotTimeout(t *testing.T) {
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) { r.ProcessingTimeout = 3 * time.Minute })
	})
	engine := p.wireFakeEngine(t)
	remaining := make(chan time.Duration, 1)
	engine.script = func(ctx context.Context, _ interactivity.DecisionInput) (interactivity.ActionDecision, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			remaining <- 0
		} else {
			remaining <- time.Until(deadline)
		}

		return interactivity.ActionDecision{Action: interactivity.ActionIgnore, Reason: interactivity.ReasonBelowThresholds}, nil
	}

	p.deliver(t, proactiveGroupUpdate("chatter"))
	select {
	case left := <-remaining:
		if left < 2*time.Minute || left > 3*time.Minute {
			t.Fatalf("the decision must run under the snapshot timeout, %v left", left)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the decision never ran")
	}
}
