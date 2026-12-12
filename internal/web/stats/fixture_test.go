package stats

import (
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

var fixtureNow = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)

// fixtureCollector records a small, hand-countable interaction history:
//
//	chat -100 (talk_low, m-a):        10 submissions, 10 evaluations
//	    decisions: 4 below, 1 veto, 3 react, 2 reply
//	    turns: 3 react (3 reactions), 2 reply (1 text, 1 generation failure)
//	chat -200 (reactions_high, m-b):   6 submissions, 5 evaluations
//	    decisions: 2 below, 2 react, 1 backend timeout (1 still in flight)
//	    turns: 2 react (1 reaction, 1 without effect)
//	private chat 555 (talk_low, m-a):  1 submission, 1 evaluation, 1 react,
//	    1 turn (1 reaction)
func fixtureCollector(t *testing.T) *statistics.Collector {
	t.Helper()

	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }, RubricVersion: 3})

	scores := &statistics.ScoreSet{Base: 0.5, Relevance: 0.6, Contribution: 0.4, Intrusion: 0.1, ReactSuitability: 0.7, ReplySuitability: 0.3}
	low := &statistics.ScoreSet{Base: 0.1, Relevance: 0.2, Contribution: 0.1, Intrusion: 0.9, ReactSuitability: 0.1, ReplySuitability: 0.1}

	decide := func(chat int64, profile, model string, outcome statistics.InteractionOutcome, s *statistics.ScoreSet) {
		epoch := c.BeginSubmission(chat)
		keys := statistics.InteractionKeys{ChatID: chat, Profile: profile, DecisionModel: model}

		if outcome != statistics.OutcomeBackendTimeout {
			c.RecordInference(statistics.InferenceAttempt{Epoch: epoch, Keys: keys, Model: model, Latency: 800 * time.Millisecond})
		} else {
			c.RecordInference(statistics.InferenceAttempt{Epoch: epoch, Keys: keys, Model: model, Latency: 30 * time.Second, ErrClass: statistics.InferenceTimeout})
		}

		c.RecordDecision(statistics.DecisionObservation{
			Epoch: epoch, Keys: keys, Outcome: outcome, Scores: s, DecisionLatency: 900 * time.Millisecond,
		})
	}

	exec := func(chat int64, profile, model string, action statistics.InteractionAction, obs statistics.ExecutionObservation) {
		epoch := uint64(0) // no reset has happened: the first generation
		keys := statistics.InteractionKeys{ChatID: chat, Profile: profile, DecisionModel: model}
		obs.Epoch, obs.Keys, obs.GenerationModel, obs.Action = epoch, keys, "g-1", action
		c.RecordExecutionDispatch(statistics.ExecutionDispatch{Epoch: epoch, Keys: keys, GenerationModel: "g-1", Action: action})
		c.RecordExecution(obs)
	}

	for range 4 {
		decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedIgnoreBelow, low)
	}

	decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedIgnoreVeto, low)

	for range 3 {
		decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedReact, scores)
	}

	for range 2 {
		decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedReply, scores)
	}

	for range 2 {
		decide(-200, "reactions_high", "m-b", statistics.OutcomeSelectedIgnoreBelow, low)
	}

	for range 2 {
		decide(-200, "reactions_high", "m-b", statistics.OutcomeSelectedReact, scores)
	}

	decide(-200, "reactions_high", "m-b", statistics.OutcomeBackendTimeout, nil)
	decide(555, "talk_low", "m-a", statistics.OutcomeSelectedReact, scores)

	for range 3 {
		exec(-100, "talk_low", "m-a", statistics.ActionReact, statistics.ExecutionObservation{ReactionConfirmed: true, Duration: 2 * time.Second})
	}

	exec(-100, "talk_low", "m-a", statistics.ActionReply, statistics.ExecutionObservation{TextConfirmed: true, Duration: 4 * time.Second})
	exec(-100, "talk_low", "m-a", statistics.ActionReply, statistics.ExecutionObservation{Failure: statistics.ExecFailureGeneration, Duration: 7 * time.Second})
	exec(-200, "reactions_high", "m-b", statistics.ActionReact, statistics.ExecutionObservation{ReactionConfirmed: true, Duration: time.Second})
	exec(-200, "reactions_high", "m-b", statistics.ActionReact, statistics.ExecutionObservation{Duration: time.Second})
	exec(555, "talk_low", "m-a", statistics.ActionReact, statistics.ExecutionObservation{ReactionConfirmed: true, Duration: time.Second})

	// One more submission still in flight in chat -200.
	c.BeginSubmission(-200)

	return c
}

func fixtureSnapshot(t *testing.T) statistics.InteractionSnapshot {
	t.Helper()

	return fixtureCollector(t).InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{})
}

func emptySnapshot() statistics.InteractionSnapshot {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})

	return c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{})
}

// rowOf returns the table row whose first cell is label; it looks in the
// folded rows too, which the page collapses but the table still holds.
func rowOf(t *testing.T, tb *Table, label string) []string {
	t.Helper()

	if tb == nil {
		t.Fatalf("no table to look up %q in", label)
	}

	for _, r := range append(append([][]string(nil), tb.Rows...), tb.Folded...) {
		if r[0] == label {
			return r
		}
	}

	t.Fatalf("no row %q in %v (folded %v)", label, tb.Rows, tb.Folded)

	return nil
}

func figureByID(t *testing.T, p Page, id string) Figure {
	t.Helper()

	for _, f := range p.Figures {
		if f.ID == id {
			return f
		}
	}

	t.Fatalf("no figure %q in page (have %v)", id, figureIDs(p))

	return Figure{}
}

func figureIDs(p Page) []string {
	var ids []string
	for _, f := range p.Figures {
		ids = append(ids, f.ID)
	}

	return ids
}
