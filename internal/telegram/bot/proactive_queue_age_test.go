package bot

import (
	"context"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/statistics"
)

// A proactive task that waited behind its chat's slot until its message became
// old is skipped like an old message at ingress: no decision, counted as an
// old message and as lost eligibility.
func TestProactiveTaskSkipsAMessageThatBecameOldInTheQueue(t *testing.T) {
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.StaleMessageAge = "off"
	})

	release := make(chan struct{})
	engine := p.wireFakeEngine(t)
	engine.script = func(_ context.Context, _ interactivity.DecisionInput) (interactivity.ActionDecision, error) {
		<-release

		return interactivity.ActionDecision{Action: interactivity.ActionIgnore, Reason: interactivity.ReasonBelowThresholds}, nil
	}

	p.deliver(t, proactiveGroupUpdate("holder"))
	waitFor(t, func() bool { return engine.calls() == 1 })
	// Fresh at ingress while the rule is off; old by the time its task runs.
	p.deliver(t, dated(proactiveGroupUpdate("waits until old"), 3*time.Minute))
	time.Sleep(150 * time.Millisecond)

	p.store.StaleMessageAge = "2m"
	close(release)

	snap := waitForInteraction(t, p.bot.stats, func(s statistics.InteractionSnapshot) bool {
		return s.Preflight.Totals.EligibilityLost == 1
	})
	assertLedgerInvariants(t, snap)
	if got := engine.calls(); got != 1 {
		t.Fatalf("the old message must not reach the decision, got %d decisions", got)
	}
	if got := p.bot.OldMessagesSkipped(); got != 1 {
		t.Fatalf("old messages skipped = %d, want 1", got)
	}
}

// The decision's history read bound covers the remote backend's operation
// budget and never drops below the preflight bound.
func TestDecisionReadTimeoutCoversTheRemoteBudget(t *testing.T) {
	if got := decisionReadTimeout(nil); got != participationPreflightTimeout {
		t.Fatalf("memory backend: %v, want %v", got, participationPreflightTimeout)
	}
	if got := decisionReadTimeout(boundedHistory{timeout: 2 * time.Second}); got != participationPreflightTimeout {
		t.Fatalf("short remote timeout: %v, want %v", got, participationPreflightTimeout)
	}
	if got := decisionReadTimeout(boundedHistory{timeout: 10 * time.Second}); got != 21*time.Second {
		t.Fatalf("remote timeout 10s: %v, want 21s", got)
	}
}
