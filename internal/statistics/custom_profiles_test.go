package statistics

import (
	"fmt"
	"testing"
	"time"
)

// Custom interaction profiles (#163) are keyed like the built-in ones: by ID,
// under the same cap. A deployment with more profiles than the cap keeps
// counting every decision; the profiles that did not fit fold into the
// overflow bucket, disclosed in the export, and the tracked ones stay
// filterable.
func TestCustomProfileIDsFlowThroughAndOverflowPastTheCap(t *testing.T) {
	c := NewCollector(Config{RubricVersion: 1})

	builtins := []string{"non_interactive", "reactions_high", "reactions_low", "talk_low", "talk_high"}
	var custom []string
	for i := range MaxTrackedProfiles { // more custom profiles than there is room for
		custom = append(custom, fmt.Sprintf("custom:%08x", 0xa0000000+i))
	}

	decisions := 0
	for _, profile := range append(append([]string{}, builtins...), custom...) {
		epoch := c.BeginSubmission(-1)
		c.RecordDecision(DecisionObservation{
			Epoch: epoch, Keys: ik(-1, profile, "m1"),
			Outcome: OutcomeSelectedIgnoreBelow, Scores: scores(0.2), DecisionLatency: time.Second,
		})
		decisions++
	}

	_, decoded := mustInteractionJSON(t, c, GlobalScope(), InteractionFilters{})
	if got := decoded.Decision.Totals.Outcomes.SelectedIgnoreBelow; got != uint64(decisions) {
		t.Fatalf("totals = %d, want %d: overflow must not drop decisions", got, decisions)
	}
	if decoded.Notes.ProfileOverflowCounts == 0 || !decoded.Notes.AttributionIncomplete {
		t.Fatalf("the profiles beyond the cap must be disclosed as overflow: %+v", decoded.Notes)
	}

	// The custom profiles that fit stay filterable by ID.
	room := MaxTrackedProfiles - len(builtins)
	for i, id := range custom {
		_, filtered := mustInteractionJSON(t, c, GlobalScope(), InteractionFilters{Profile: id})
		got := filtered.Decision.Totals.Outcomes.SelectedIgnoreBelow
		switch {
		case i < room && got != 1:
			t.Errorf("%s is tracked but its filter shows %d decisions", id, got)
		case i >= room && filtered.Notes.UntrackedSelection == nil:
			t.Errorf("%s folded into overflow but its filter does not say so", id)
		}
	}
}

// The profile cap is 8 (#163): the five built-ins and custom profiles share
// it, the tracked ones survive a persist round trip, and the next one folds
// into the overflow bucket.
func TestProfileCapOverflowsCustomProfilesAcrossARoundTrip(t *testing.T) {
	if MaxTrackedProfiles != 8 {
		t.Fatalf("MaxTrackedProfiles = %d, want 8", MaxTrackedProfiles)
	}

	src := newPersistTestCollector()
	for i := range MaxTrackedProfiles + 1 { // one more than fits
		completeOperation(src, 1, fmt.Sprintf("custom:%08x", 0xc0000000+i), "dm", "gm", ActionReact)
	}

	pair, payload := capturePayload(t, src)
	dst := restoreInto(t, pair, payload)
	if len(dst.interaction.profiles) != MaxTrackedProfiles {
		t.Fatalf("tracked profiles after restore = %d, want %d", len(dst.interaction.profiles), MaxTrackedProfiles)
	}

	snap := dst.InteractionSnapshot(GlobalScope(), InteractionFilters{})
	var tracked, overflow int
	for _, b := range snap.Decision.Buckets {
		if b.ProfileOverflow {
			overflow++
		} else {
			tracked++
		}
	}
	if tracked != MaxTrackedProfiles || overflow != 1 {
		t.Fatalf("tracked=%d overflow=%d, want %d and 1", tracked, overflow, MaxTrackedProfiles)
	}
}
