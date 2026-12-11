package interactivity

import (
	"math"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// scores builds a DecisionScores with all-invalid fields replaced.
func scores(relevance, intrusion, contribution, react, reply float64) DecisionScores {
	return DecisionScores{
		Relevance:     relevance,
		Intrusion:     intrusion,
		Contribution:  contribution,
		ReactSuitable: react,
		ReplySuitable: reply,
	}
}

// TestEvaluatePolicySpecExamples pins the worked examples from spec §5
// (Talk-Low: react .35 / reply .45 / penalty .50, suitability .50 / .40).
func TestEvaluatePolicySpecExamples(t *testing.T) {
	profile, ok := ProfileByID(adminconfig.ProfileTalkLow)
	if !ok {
		t.Fatalf("talk-low profile missing")
	}

	cases := []struct {
		name   string
		scores DecisionScores
		want   InteractionAction
		reason DecisionReason
	}{
		{
			// base .94, reply .80, react .20 -> Reply
			name:   "high base with suitable reply",
			scores: scores(1, 0.12, 1, 0.20, 0.80),
			want:   ActionReply,
			reason: ReasonReply,
		},
		{
			// base .94, reply .20, react .80 -> React
			name:   "high base, reply unsuitable, react suitable",
			scores: scores(1, 0.12, 1, 0.80, 0.20),
			want:   ActionReact,
			reason: ReasonReact,
		},
		{
			// base .40, reply .95, react .20 -> Ignore
			name:   "below reply threshold and react unsuitable",
			scores: scores(0.5, 0.2, 0.5, 0.20, 0.95),
			want:   ActionIgnore,
			reason: ReasonBelowThresholds,
		},
		{
			// base .40, reply .95, react .80 -> React
			name:   "reaction window below the reply threshold",
			scores: scores(0.5, 0.2, 0.5, 0.80, 0.95),
			want:   ActionReact,
			reason: ReasonReact,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := EvaluatePolicy(profile, testCase.scores)
			if got.Action != testCase.want || got.Reason != testCase.reason {
				t.Fatalf("got %s/%s, want %s/%s (scores %+v)", got.Action, got.Reason, testCase.want, testCase.reason, testCase.scores)
			}
		})
	}
}

// TestEvaluatePolicyBoundaries pins the inclusive gates and the exclusive
// veto at exact values.
func TestEvaluatePolicyBoundaries(t *testing.T) {
	profile, _ := ProfileByID(adminconfig.ProfileTalkHigh) // react .25 / reply .40 / veto .80
	maxed := scores(1, 0, 1, 1, 1)                         // base 1.0

	t.Run("suitability minimums are inclusive", func(t *testing.T) {
		atMin := maxed
		atMin.ReactSuitable = profile.ReactionSuitabilityMin
		if got := EvaluatePolicy(profile, atMin); got.Action != ActionReply {
			// base 1.0 >= .40 and replySuitable 1.0: reply fires first
			t.Fatalf("expected reply at maximum base, got %s", got.Action)
		}

		noReply := maxed
		noReply.ReplySuitable = math.Nextafter(profile.ReplySuitabilityMin, 0) // just below the minimum
		noReply.ReactSuitable = profile.ReactionSuitabilityMin                 // == the minimum: inclusive
		if got := EvaluatePolicy(profile, noReply); got.Action != ActionReact {
			t.Fatalf("react must pass at the exact suitability minimum, got %s", got.Action)
		}
	})

	t.Run("intrusion veto is exclusive", func(t *testing.T) {
		atVeto := maxed
		atVeto.Intrusion = 0.80 // == maxIntrusion: vetoes despite a perfect base
		got := EvaluatePolicy(profile, atVeto)
		if got.Action != ActionIgnore || got.Reason != ReasonIntrusionVeto {
			t.Fatalf("intrusion == veto value must ignore, got %s/%s", got.Action, got.Reason)
		}

		below := maxed
		below.Intrusion = 0.7999
		below.ReplySuitable = 0 // force the react gate to be the decider
		if got := EvaluatePolicy(profile, below); got.Action != ActionReact {
			t.Fatalf("intrusion just below the veto must not ignore, got %s", got.Action)
		}
	})

	t.Run("reaction window reaches the reply threshold from below", func(t *testing.T) {
		// base = .45 - .30*.30 = .36: below the .40 reply gate but above
		// the .25 reaction gate, so the reaction still fires.
		below := scores(1, 0.30, 0, 1, 1)
		got := EvaluatePolicy(profile, below)
		if got.Action != ActionReact {
			t.Fatalf("base below reply threshold but above react threshold must react, got %s", got.Action)
		}
	})
}

// TestEvaluatePolicyActionFlags pins that disabled actions are disabled by
// flags, not by unreachable thresholds: reaction-only profiles never reply
// even at maximum scores.
func TestEvaluatePolicyActionFlags(t *testing.T) {
	maxed := scores(1, 0, 1, 1, 1)

	for _, id := range []adminconfig.InteractionProfile{
		adminconfig.ProfileReactionsLow,
		adminconfig.ProfileReactionsHigh,
	} {
		profile, _ := ProfileByID(id)
		got := EvaluatePolicy(profile, maxed)
		if got.Action != ActionReact {
			t.Fatalf("%s must react at maximum scores, got %s", id, got.Action)
		}
	}

	// The disabled profile ignores before any gate.
	nonInteractive, _ := ProfileByID(adminconfig.ProfileNonInteractive)
	got := EvaluatePolicy(nonInteractive, maxed)
	if got.Action != ActionIgnore || got.Reason != ReasonProfileDisabled {
		t.Fatalf("disabled profile must ignore, got %s/%s", got.Action, got.Reason)
	}
}

// TestEvaluatePolicyInvalidEvidence pins that unusable evidence yields
// Ignore, never a best-effort guess or a zero-treatment.
func TestEvaluatePolicyInvalidEvidence(t *testing.T) {
	profile, _ := ProfileByID(adminconfig.ProfileTalkHigh)

	for name, bad := range map[string]DecisionScores{
		"NaN relevance":         scores(math.NaN(), 0, 1, 1, 1),
		"inf intrusion":         scores(1, math.Inf(1), 1, 1, 1),
		"negative contribution": scores(1, 0, -0.1, 1, 1),
		"react above 1":         scores(1, 0, 1, 1.1, 1),
	} {
		got := EvaluatePolicy(profile, bad)
		if got.Action != ActionIgnore || got.Reason != ReasonEvidenceInvalid {
			t.Fatalf("%s must ignore as invalid evidence, got %s/%s", name, got.Action, got.Reason)
		}
	}
}

// TestEvaluatePolicyFractionalRelevance pins the unrounded normalization:
// the raw score is a probability-weighted mean, so relevance is fractional.
// With Talk-Low (.45 reply threshold) and zero contribution and intrusion,
// raw relevance 2.9 gives base .435 — short of the reply gate but above the
// .35 reaction gate, so the outcome is React. An implementation that
// quantizes relevance to the top level (1.0) would compute base .45 and
// produce Reply; this test fails there.
func TestEvaluatePolicyFractionalRelevance(t *testing.T) {
	profile, _ := ProfileByID(adminconfig.ProfileTalkLow)

	raw := 2.9
	relevance := raw / relevanceMaxLevel

	got := EvaluatePolicy(profile, scores(relevance, 0, 0, 1, 1))
	if got.Action != ActionReact {
		t.Fatalf("unrounded fractional relevance must fall through to react, got %s with scores %+v", got.Action, got.Scores)
	}
	if got.Scores.Relevance != relevance {
		t.Fatalf("scores must pass through unrounded, got %v want %v", got.Scores.Relevance, relevance)
	}
}

// TestEvaluatePolicyIsDeterministic pins the no-randomness rule: identical
// inputs produce identical outcomes.
func TestEvaluatePolicyIsDeterministic(t *testing.T) {
	profile, _ := ProfileByID(adminconfig.ProfileTalkLow)
	in := scores(0.7, 0.3, 0.8, 0.5, 0.75)

	first := EvaluatePolicy(profile, in)
	for range 20 {
		if got := EvaluatePolicy(profile, in); got != first {
			t.Fatalf("policy must be deterministic: %v != %v", got, first)
		}
	}
}

// TestBaseMatchesPolicyFormula pins the exported Base helper to the exact
// base-score formula the policy gates on: external aggregation must never
// reimplement it.
func TestBaseMatchesPolicyFormula(t *testing.T) {
	profiles := Profiles()
	if len(profiles) == 0 {
		t.Fatalf("built-in profiles must exist")
	}

	vectors := []DecisionScores{
		{Relevance: 1, Intrusion: 0, Contribution: 1, ReactSuitable: 1, ReplySuitable: 1},
		{Relevance: 0.5, Intrusion: 0.2, Contribution: 0.4, ReactSuitable: 0.7, ReplySuitable: 0.3},
		{Relevance: 0, Intrusion: 0, Contribution: 0, ReactSuitable: 0, ReplySuitable: 0},
		{Relevance: 1, Intrusion: 1, Contribution: 0, ReactSuitable: 0, ReplySuitable: 0},
	}

	for _, profile := range profiles {
		for _, in := range vectors {
			want := profile.RelevanceWeight*in.Relevance +
				profile.ContributionWeight*in.Contribution -
				profile.IntrusionPenalty*in.Intrusion
			if want < 0 {
				want = 0
			}
			if want > 1 {
				want = 1
			}
			if got := Base(profile, in); got != want {
				t.Fatalf("Base(%s, %+v) = %v, want %v", profile.ID, in, got, want)
			}
		}
	}

	// Correspondence with the policy: below the veto, the selected action
	// tracks the Base value against the profile thresholds on a grid.
	profile, _ := ProfileByID(adminconfig.ProfileTalkLow)
	for b := 0.0; b <= 1.0; b += 0.05 {
		in := DecisionScores{
			Relevance:     b,
			Intrusion:     0.01,
			Contribution:  b,
			ReactSuitable: 1,
			ReplySuitable: 1,
		}
		// The weights make the true base a fixed affine function of b here;
		// derive it from Base itself so the grid stays meaningful if the
		// coefficients change.
		base := Base(profile, in)
		got := EvaluatePolicy(profile, in)
		switch {
		case base >= profile.ReplyThreshold:
			if got.Action != ActionReply {
				t.Fatalf("base %.3f >= reply threshold must reply, got %s", base, got.Action)
			}
		case base >= profile.ReactionThreshold:
			if got.Action != ActionReact {
				t.Fatalf("base %.3f >= react threshold must react, got %s", base, got.Action)
			}
		default:
			if got.Action != ActionIgnore || got.Reason != ReasonBelowThresholds {
				t.Fatalf("base %.3f below thresholds must ignore-below, got %s/%s", base, got.Action, got.Reason)
			}
		}
	}
}

// enabledBuiltin fetches one built-in profile or fails the test.
func enabledBuiltin(t *testing.T, id adminconfig.InteractionProfile) Profile {
	t.Helper()

	profile, ok := ProfileByID(id)
	if !ok {
		t.Fatalf("built-in profile %q missing", id)
	}

	return profile
}

// TestRecalibratedProfilesOnRepresentativeEvidence documents the intended
// behaviour of the four enabled built-ins (#238) on representative evidence
// vectors. The expectations are derived by hand from the formula
// base = .45*relevance + .55*contribution - penalty*intrusion, not from the
// engine output; the base per profile is noted next to each vector. The
// "means" vector is the first D1 2B observation (Talk Low evaluations): the
// Low profiles stay quiet on it while the High profiles react.
func TestRecalibratedProfilesOnRepresentativeEvidence(t *testing.T) {
	type outcomes struct{ reactionsLow, reactionsHigh, talkLow, talkHigh InteractionAction }

	cases := []struct {
		name   string
		scores DecisionScores
		want   outcomes
	}{
		{
			// base: RL .015, RH .115, TL .055, TH .135, all below the
			// reaction thresholds.
			name:   "clearly low scores are ignored by every profile",
			scores: scores(0.2, 0.4, 0.3, 0.3, 0.2),
			want:   outcomes{ActionIgnore, ActionIgnore, ActionIgnore, ActionIgnore},
		},
		{
			// base: RL .282, RH .362, TL .314, TH .378 (below the .40 reply
			// gate, so Talk High reacts rather than replies).
			name:   "observed D1 2B means: Low profiles ignore, High profiles react",
			scores: scores(0.43, 0.32, 0.51, 0.49, 0.35),
			want:   outcomes{ActionIgnore, ActionReact, ActionIgnore, ActionReact},
		},
		{
			// base: RL .23, RH .28, TL .25, TH .29.
			name:   "weak evidence: only the High profiles react",
			scores: scores(0.35, 0.2, 0.35, 0.6, 0.6),
			want:   outcomes{ActionIgnore, ActionReact, ActionIgnore, ActionReact},
		},
		{
			// base: RL .36, RH .385, TL .37, TH .39 (< .40 reply gate).
			name:   "moderate scores react in every profile",
			scores: scores(0.42, 0.1, 0.42, 0.6, 0.6),
			want:   outcomes{ActionReact, ActionReact, ActionReact, ActionReact},
		},
		{
			// base: RL .38, RH .43, TL .40 (< .45 reply gate), TH .44 (>= .40).
			name:   "Talk High replies where Talk Low only reacts",
			scores: scores(0.5, 0.2, 0.5, 0.6, 0.6),
			want:   outcomes{ActionReact, ActionReact, ActionReact, ActionReply},
		},
		{
			// base: RL .74, RH .765, TL .75, TH .77. Reaction-only profiles
			// never reply, however strong the evidence.
			name:   "strong scores reply in Talk profiles and react in Reactions profiles",
			scores: scores(0.8, 0.1, 0.8, 0.6, 0.6),
			want:   outcomes{ActionReact, ActionReact, ActionReply, ActionReply},
		},
		{
			// Maximum evidence: reaction-only profiles still never reply.
			name:   "maximum scores",
			scores: scores(1, 0, 1, 1, 1),
			want:   outcomes{ActionReact, ActionReact, ActionReply, ActionReply},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			for _, check := range []struct {
				id   adminconfig.InteractionProfile
				want InteractionAction
			}{
				{adminconfig.ProfileReactionsLow, testCase.want.reactionsLow},
				{adminconfig.ProfileReactionsHigh, testCase.want.reactionsHigh},
				{adminconfig.ProfileTalkLow, testCase.want.talkLow},
				{adminconfig.ProfileTalkHigh, testCase.want.talkHigh},
			} {
				profile := enabledBuiltin(t, check.id)
				if got := EvaluatePolicy(profile, testCase.scores); got.Action != check.want {
					t.Errorf("%s: got %s (base %.4f), want %s", check.id, got.Action, Base(profile, testCase.scores), check.want)
				}
			}
		})
	}
}

// TestRecalibratedTalkLowReplyBoundaryIsExact pins the inclusive Talk Low
// reply gate with inputs that are exact in floating point: relevance 1 with
// zero contribution and intrusion gives base 0.45*1 == the .45 threshold.
func TestRecalibratedTalkLowReplyBoundaryIsExact(t *testing.T) {
	profile := enabledBuiltin(t, adminconfig.ProfileTalkLow)

	atGate := scores(1, 0, 0, 1, 1)
	if got := Base(profile, atGate); got != profile.ReplyThreshold {
		t.Fatalf("precondition: base %v must equal the reply threshold %v exactly", got, profile.ReplyThreshold)
	}
	if got := EvaluatePolicy(profile, atGate); got.Action != ActionReply {
		t.Fatalf("base == reply threshold must reply (inclusive), got %s", got.Action)
	}

	below := scores(0.99, 0, 0, 1, 1) // base .4455 < .45
	if got := EvaluatePolicy(profile, below); got.Action != ActionReact {
		t.Fatalf("base just below the reply threshold must react, got %s", got.Action)
	}
}

// TestRecalibratedThresholdsAreInclusive pins the inclusive base gates of
// every enabled built-in without depending on decimal rounding: each
// profile's threshold is set to the exact Base of the probe vector, so the
// comparison is equality by construction, and a strictly lower base must
// fall short.
func TestRecalibratedThresholdsAreInclusive(t *testing.T) {
	probe := scores(0.6, 0.1, 0.5, 1, 1)
	lower := scores(0.6, 0.1, 0.4999, 1, 1)

	for _, id := range []adminconfig.InteractionProfile{
		adminconfig.ProfileReactionsLow,
		adminconfig.ProfileReactionsHigh,
		adminconfig.ProfileTalkLow,
		adminconfig.ProfileTalkHigh,
	} {
		t.Run(string(id)+"/react", func(t *testing.T) {
			profile := enabledBuiltin(t, id)
			profile.AllowReply = false // isolate the reaction gate
			profile.ReactionThreshold = Base(profile, probe)

			if got := EvaluatePolicy(profile, probe); got.Action != ActionReact {
				t.Fatalf("base == reaction threshold must react, got %s", got.Action)
			}
			if Base(profile, lower) >= profile.ReactionThreshold {
				t.Fatalf("precondition: lower vector must have a lower base")
			}
			if got := EvaluatePolicy(profile, lower); got.Action != ActionIgnore {
				t.Fatalf("base below the reaction threshold must ignore, got %s", got.Action)
			}
		})

		profile := enabledBuiltin(t, id)
		if !profile.AllowReply {
			continue
		}
		t.Run(string(id)+"/reply", func(t *testing.T) {
			profile.ReplyThreshold = Base(profile, probe)

			if got := EvaluatePolicy(profile, probe); got.Action != ActionReply {
				t.Fatalf("base == reply threshold must reply, got %s", got.Action)
			}
			if got := EvaluatePolicy(profile, lower); got.Action == ActionReply {
				t.Fatalf("base below the reply threshold must not reply")
			}
		})
	}
}

// TestRecalibratedSuitabilityMinimumsBlockOnTheirOwn pins each suitability
// minimum directly (compared without arithmetic): it is inclusive, and a
// value just below it blocks its own action while the other gate is wide
// open.
func TestRecalibratedSuitabilityMinimumsBlockOnTheirOwn(t *testing.T) {
	strong := scores(1, 0, 1, 1, 1) // base 1.0 clears every threshold

	for _, id := range []adminconfig.InteractionProfile{
		adminconfig.ProfileReactionsLow,
		adminconfig.ProfileReactionsHigh,
		adminconfig.ProfileTalkLow,
		adminconfig.ProfileTalkHigh,
	} {
		profile := enabledBuiltin(t, id)

		t.Run(string(id)+"/react minimum", func(t *testing.T) {
			// A Talk profile is kept from replying so the reaction gate is
			// the only decider.
			in := strong
			in.ReplySuitable = 0

			in.ReactSuitable = profile.ReactionSuitabilityMin
			if got := EvaluatePolicy(profile, in); got.Action != ActionReact {
				t.Fatalf("react suitability at its minimum must react, got %s", got.Action)
			}

			in.ReactSuitable = math.Nextafter(profile.ReactionSuitabilityMin, 0)
			got := EvaluatePolicy(profile, in)
			if got.Action != ActionIgnore || got.Reason != ReasonBelowThresholds {
				t.Fatalf("react suitability just below its minimum must ignore, got %s/%s", got.Action, got.Reason)
			}
		})

		if !profile.AllowReply {
			continue
		}
		t.Run(string(id)+"/reply minimum", func(t *testing.T) {
			in := strong

			in.ReplySuitable = profile.ReplySuitabilityMin
			if got := EvaluatePolicy(profile, in); got.Action != ActionReply {
				t.Fatalf("reply suitability at its minimum must reply, got %s", got.Action)
			}

			// Just below the reply minimum the reply is blocked; the
			// independently suitable reaction takes over.
			in.ReplySuitable = math.Nextafter(profile.ReplySuitabilityMin, 0)
			if got := EvaluatePolicy(profile, in); got.Action != ActionReact {
				t.Fatalf("reply suitability just below its minimum must fall back to react, got %s", got.Action)
			}

			// With the reaction blocked as well, nothing remains.
			in.ReactSuitable = math.Nextafter(profile.ReactionSuitabilityMin, 0)
			if got := EvaluatePolicy(profile, in); got.Action != ActionIgnore {
				t.Fatalf("both suitabilities below their minimums must ignore, got %s", got.Action)
			}
		})
	}
}

// TestRecalibratedVetoWinsOverFavourableScores pins that the hard intrusion
// veto (unchanged at .80) overrides maximum relevance, contribution and
// suitability in every enabled built-in, and only at or above the veto.
func TestRecalibratedVetoWinsOverFavourableScores(t *testing.T) {
	for _, id := range []adminconfig.InteractionProfile{
		adminconfig.ProfileReactionsLow,
		adminconfig.ProfileReactionsHigh,
		adminconfig.ProfileTalkLow,
		adminconfig.ProfileTalkHigh,
	} {
		profile := enabledBuiltin(t, id)

		atVeto := scores(1, profile.MaxIntrusion, 1, 1, 1)
		if got := EvaluatePolicy(profile, atVeto); got.Action != ActionIgnore || got.Reason != ReasonIntrusionVeto {
			t.Errorf("%s: intrusion at the veto must ignore with the veto reason, got %s/%s", id, got.Action, got.Reason)
		}

		justBelow := scores(1, math.Nextafter(profile.MaxIntrusion, 0), 1, 1, 1)
		if got := EvaluatePolicy(profile, justBelow); got.Action == ActionIgnore {
			t.Errorf("%s: intrusion just below the veto must not be vetoed, got %s/%s", id, got.Action, got.Reason)
		}
	}
}

// TestRecalibratedReactionOnlyProfilesNeverReply pins that the reaction-only
// built-ins cannot reply over a grid of valid evidence, however strong.
func TestRecalibratedReactionOnlyProfilesNeverReply(t *testing.T) {
	for _, id := range []adminconfig.InteractionProfile{
		adminconfig.ProfileReactionsLow,
		adminconfig.ProfileReactionsHigh,
	} {
		profile := enabledBuiltin(t, id)
		forEachEvidence(func(in DecisionScores) bool {
			if got := EvaluatePolicy(profile, in); got.Action == ActionReply {
				t.Fatalf("%s must never reply, got reply for %+v", id, in)
			}

			return true
		})
	}
}

// outcomeRank orders the actions by how much participation they represent.
func outcomeRank(action InteractionAction) int {
	switch action {
	case ActionReply:
		return 2
	case ActionReact:
		return 1
	default:
		return 0
	}
}

// forEachEvidence walks a grid of valid evidence: relevance, contribution
// and intrusion in steps of .05, and the suitabilities over values around
// every suitability minimum. The visitor returns false to stop.
func forEachEvidence(visit func(DecisionScores) bool) {
	const steps = 20
	suitabilities := []float64{0, 0.3, 0.34, 0.35, 0.4, 0.44, 0.45, 0.5, 0.54, 0.55, 0.6, 0.7, 1}

	for r := 0; r <= steps; r++ {
		for c := 0; c <= steps; c++ {
			for i := 0; i <= steps; i++ {
				for _, react := range suitabilities {
					for _, reply := range suitabilities {
						in := scores(float64(r)/steps, float64(i)/steps, float64(c)/steps, react, reply)
						if !visit(in) {
							return
						}
					}
				}
			}
		}
	}
}

// TestRecalibratedHighIsNeverMoreRestrictiveThanLow is a monotonicity
// property over the evidence grid: within a family, whatever the Low profile
// does the High profile does at least as much of (Ignore < React < Reply).
func TestRecalibratedHighIsNeverMoreRestrictiveThanLow(t *testing.T) {
	families := []struct {
		name      string
		low, high adminconfig.InteractionProfile
	}{
		{"reactions", adminconfig.ProfileReactionsLow, adminconfig.ProfileReactionsHigh},
		{"talk", adminconfig.ProfileTalkLow, adminconfig.ProfileTalkHigh},
	}

	for _, family := range families {
		low := enabledBuiltin(t, family.low)
		high := enabledBuiltin(t, family.high)

		t.Run(family.name, func(t *testing.T) {
			forEachEvidence(func(in DecisionScores) bool {
				lowAction := EvaluatePolicy(low, in).Action
				highAction := EvaluatePolicy(high, in).Action
				if outcomeRank(highAction) < outcomeRank(lowAction) {
					t.Errorf("%s is more restrictive than %s on %+v: %s < %s", high.ID, low.ID, in, highAction, lowAction)

					return false
				}

				return true
			})
		})
	}
}
