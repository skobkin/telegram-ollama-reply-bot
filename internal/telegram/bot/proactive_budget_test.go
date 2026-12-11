package bot

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/vision"

	tg "github.com/mymmrac/telego"
)

// budgetBot is a proactive harness over the real engine whose time budgets
// are set per test.
func budgetBot(t *testing.T, tune func(*adminconfig.RuntimeSettings), client interactivity.DecisionClient) *proactiveTestBot {
	t.Helper()

	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.ChatModel = "generation-model"
		s.Runtime = runtimeWith(tune)
	})
	stop := p.bot.SetProactiveDecisions(client, &fakePersonaSource{})
	t.Cleanup(stop)

	return p
}

// The decision no longer runs inside the processing deadline, and the action
// that follows gets the whole processing timeout of the snapshot.
func TestProactiveActionGetsItsOwnProcessingDeadline(t *testing.T) {
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.ChatModel = "generation-model"
		s.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) { r.ProcessingTimeout = 3 * time.Minute })
	})
	engine := p.wireFakeEngine(t)
	decisionLeft := make(chan time.Duration, 1)
	engine.script = func(ctx context.Context, _ interactivity.DecisionInput) (interactivity.ActionDecision, error) {
		decisionLeft <- deadlineLeft(ctx)

		return interactivity.ActionDecision{Action: interactivity.ActionReply, Reason: interactivity.ReasonReply}, nil
	}

	p.deliver(t, proactiveGroupUpdate("chatter"))
	awaitParticipation(t, p)

	if left := <-decisionLeft; left != -1 {
		t.Fatalf("the engine bounds the decision itself; the caller's context carries no deadline, got %v", left)
	}
	p.llm.mu.Lock()
	defer p.llm.mu.Unlock()
	if len(p.llm.deadlines) == 0 {
		t.Fatal("the reply decision must run the action turn")
	}
	if left := p.llm.deadlines[0].Sub(p.llm.calledAt[0]); left < 2*time.Minute+30*time.Second || left > 3*time.Minute {
		t.Fatalf("the action must run under the 3m snapshot timeout, %v left at the first generation", left)
	}
}

// A decision slower than the processing timeout but within the decision
// timeout still acts, and the action gets a full processing timeout counted
// from its own start, not the remainder of one shared deadline.
func TestSlowDecisionWithinTheDecisionTimeoutStillActsWithAFullBudget(t *testing.T) {
	const processing = 600 * time.Millisecond

	gate := make(chan struct{})
	client := &fakeDecisionClient{answers: decisionAnswers(0.0, 0.0, 1.0), gate: gate}
	p := budgetBot(t, func(r *adminconfig.RuntimeSettings) {
		r.ProcessingTimeout = processing
		r.DecisionTimeout = time.Minute
	}, client)

	p.deliver(t, proactiveGroupUpdate("chatter"))
	waitFor(t, func() bool { return client.calls() >= 1 })

	// The decision outlives the whole processing timeout.
	time.Sleep(processing + 200*time.Millisecond)
	releasedAt := time.Now()
	close(gate)
	awaitParticipation(t, p)

	client.mu.Lock()
	ctxErr := client.ctxErrs[0]
	client.mu.Unlock()
	if ctxErr != nil {
		t.Fatalf("the decision request must not be cancelled, got %v", ctxErr)
	}
	if got := p.deliveredCount(); got != 1 {
		t.Fatalf("the slow decision must still lead to a reply, got %d messages", got)
	}

	p.llm.mu.Lock()
	defer p.llm.mu.Unlock()
	if len(p.llm.deadlines) == 0 {
		t.Fatal("the action turn must generate")
	}
	// A deadline inherited from the operation's start would already lie in
	// the past when the decision returned.
	if left := p.llm.deadlines[0].Sub(releasedAt); left < processing/2 {
		t.Fatalf("the action must get a fresh processing timeout, only %v left after the decision", left)
	}
}

// The decision timeout binds the decision on its own: a decision that takes
// longer than it ends silently, and no action runs.
func TestDecisionTimeoutBindsTheDecision(t *testing.T) {
	gate := make(chan struct{}) // never released: the backend hangs
	t.Cleanup(func() { close(gate) })
	client := &fakeDecisionClient{answers: decisionAnswers(0.0, 0.0, 1.0), gate: gate}
	p := budgetBot(t, func(r *adminconfig.RuntimeSettings) {
		r.ProcessingTimeout = time.Minute
		r.DecisionTimeout = 150 * time.Millisecond
	}, client)

	p.deliver(t, proactiveGroupUpdate("chatter"))
	awaitParticipation(t, p)

	if client.calls() != 1 {
		t.Fatalf("the decision must have been requested once, got %d", client.calls())
	}
	if got := p.llm.buildCount(); got != 0 {
		t.Fatalf("a timed-out decision must not run an action, got %d builds", got)
	}
	if got := p.deliveredCount(); got != 0 {
		t.Fatalf("a timed-out decision must deliver nothing, got %d messages", got)
	}
}

// Raising the decision timeout alone now has effect: it is no longer clipped
// by the (shorter) processing timeout.
func TestRaisingOnlyTheDecisionTimeoutLengthensTheDecision(t *testing.T) {
	client := &limitsDecisionClient{fakeDecisionClient: fakeDecisionClient{answers: decisionAnswers(0.9, 0.0, 0.0)}}
	p := budgetBot(t, func(r *adminconfig.RuntimeSettings) {
		r.ProcessingTimeout = 30 * time.Second
		r.DecisionTimeout = 3 * time.Minute
	}, client)

	p.deliver(t, proactiveGroupUpdate("chatter"))
	awaitParticipation(t, p)

	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.remaining) != 1 {
		t.Fatalf("one decision request expected, got %d", len(client.remaining))
	}
	if left := client.remaining[0]; left < 2*time.Minute+50*time.Second || left > 3*time.Minute {
		t.Fatalf("the request must run under the 3m decision timeout, %v left", left)
	}
}

// The persona capture belongs to the preflight: it runs under the short
// preflight deadline, not under the processing timeout.
func TestPreflightBoundsThePersonaCapture(t *testing.T) {
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) { r.ProcessingTimeout = 5 * time.Minute })
	})
	p.wireFakeEngine(t)
	persona := p.bot.decisions.persona.(*fakePersonaSource)

	started := time.Now()
	p.deliver(t, proactiveGroupUpdate("chatter"))
	awaitParticipation(t, p)

	deadline := persona.captureDeadline.Load()
	if deadline == nil || deadline.IsZero() {
		t.Fatal("the persona capture must run under a deadline")
	}
	if limit := started.Add(participationPreflightTimeout + time.Second); deadline.After(limit) {
		t.Fatalf("the capture deadline %v lies beyond the preflight bound", deadline.Sub(started))
	}
}

// blockingDescriber is a recognizer that never answers until its context is
// cancelled.
type blockingDescriber struct{ calls atomic.Int32 }

func (d *blockingDescriber) Describe(ctx context.Context, _ string, _ []byte) (vision.Recognition, error) {
	d.calls.Add(1)
	<-ctx.Done()

	return vision.Recognition{}, ctx.Err()
}

func (d *blockingDescriber) Analyze(context.Context, string, []byte, string) (vision.Recognition, error) {
	return vision.Recognition{}, context.Canceled
}

// With "Describe images before deciding" on, the recognition before the
// decision has one deadline for the whole operation (the processing
// timeout), shared by the target preparation and the history read: a
// recognizer that hangs costs that deadline once, not once per image or per
// call site, and the decision still gets its own full budget afterwards.
func TestRecognitionBeforeTheDecisionHasOneSharedDeadline(t *testing.T) {
	const processing = 400 * time.Millisecond

	h := newImageParticipation(t, true, decisionAnswers(0.0, 0.0, 0.0))
	h.p.store.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) { r.ProcessingTimeout = processing })
	blocked := &blockingDescriber{}
	h.p.bot.vision = blocked

	started := time.Now()
	h.deliverTargetPhoto(t)

	if got := blocked.calls.Load(); got != 1 {
		t.Fatalf("the shared deadline must spare the later images once it expired, got %d recognizer calls", got)
	}
	h.client.mu.Lock()
	defer h.client.mu.Unlock()
	if len(h.client.at) != 1 {
		t.Fatalf("the decision must still be requested once, got %d", len(h.client.at))
	}
	if waited := h.client.at[0].Sub(started); waited < processing {
		t.Fatalf("the decision went out after %v, before the recognition deadline of %v", waited, processing)
	}
	if err := h.client.inner.ctxErrs[0]; err != nil {
		t.Fatalf("the recognition deadline must not touch the decision's own budget, got %v", err)
	}
}

// Explicit turns keep one processing timeout for the whole turn.
func TestExplicitTurnKeepsOneProcessingTimeout(t *testing.T) {
	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.ChatModel = "generation-model"
		s.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) { r.ProcessingTimeout = 3 * time.Minute })
	})

	p.deliver(t, tg.Update{UpdateID: 92, Message: proactiveMentionUpdate().Message})

	p.llm.mu.Lock()
	defer p.llm.mu.Unlock()
	if len(p.llm.deadlines) == 0 {
		t.Fatal("the mention must generate")
	}
	if left := p.llm.deadlines[0].Sub(p.llm.calledAt[0]); left < 2*time.Minute+30*time.Second || left > 3*time.Minute {
		t.Fatalf("an explicit turn runs under the 3m processing timeout, %v left at the first generation", left)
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

// The recognition budget starts its clock at the first use, shares one
// deadline between its users, leaves cache-only and disabled hydrations out
// of it, and a release without any use starts nothing.
func TestRecognitionBudgetStartsAtFirstUse(t *testing.T) {
	b := &Bot{ctx: context.Background()}
	enabled := llmcontext.ImageRecognition{Enabled: true}
	fallback := context.Background()

	budget := b.newRecognitionBudget(context.Background(), time.Minute)
	defer budget.release()
	if got := budget.contextFor(fallback, llmcontext.ImageRecognition{Enabled: true, CachedOnly: true}); got != fallback {
		t.Fatal("a cache-only hydration needs no recognition clock")
	}
	if got := budget.contextFor(fallback, llmcontext.ImageRecognition{}); got != fallback {
		t.Fatal("a disabled recognition needs no recognition clock")
	}
	if budget.ctx != nil {
		t.Fatal("nothing started the clock yet")
	}

	first := budget.contextFor(fallback, enabled)
	if left := deadlineLeft(first); left <= 50*time.Second || left > time.Minute {
		t.Fatalf("the shared deadline is the processing timeout, got %v", left)
	}
	if budget.contextFor(fallback, enabled) != first {
		t.Fatal("every user shares the one context")
	}

	var unused *recognitionBudget
	if unused.contextFor(fallback, enabled) != fallback {
		t.Fatal("no budget means the fallback context")
	}

	idle := b.newRecognitionBudget(context.Background(), time.Minute)
	idle.release()
	if idle.context().Err() == nil {
		t.Fatal("a released budget never starts a clock")
	}
}
