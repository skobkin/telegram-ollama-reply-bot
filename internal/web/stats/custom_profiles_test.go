package stats

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/statistics"
)

const (
	livelyID  = "custom:aaaaaaaa"
	deletedID = "custom:bbbbbbbb"
	// deletedLabel is what the statistics pages call a deleted custom profile:
	// the shared label plus the ID's hex part, to tell several apart.
	deletedLabel = "Deleted profile (bbbbbbbb)"
)

type labelCatalog []adminconfig.EnumOption

func (c labelCatalog) CustomProfileOptions() []adminconfig.EnumOption { return c }

// withLabelCatalog registers the process-wide label source for one test; the
// tests using it are not parallel.
func withLabelCatalog(t *testing.T, options ...adminconfig.EnumOption) {
	t.Helper()

	adminconfig.RegisterProfileCatalog(labelCatalog(options))
	t.Cleanup(func() { adminconfig.RegisterProfileCatalog(nil) })
}

func lookupOf(profiles ...interactivity.Profile) ProfileLookup {
	return func(id adminconfig.InteractionProfile) (interactivity.Profile, bool) {
		for _, profile := range profiles {
			if profile.ID == id {
				return profile, true
			}
		}

		return interactivity.ProfileByID(id)
	}
}

func TestParseQueryAcceptsCustomProfileIDsOfTheRightShapeOnly(t *testing.T) {
	for in, want := range map[string]string{
		livelyID:           livelyID,
		deletedID:          deletedID, // statistics outlive the profile
		"custom:ABCDEFGH":  "",
		"custom:aaaaaaa":   "",
		"custom:aaaaaaaaa": "",
		"custom:":          "",
		"talk_low":         "talk_low",
	} {
		if got := ParseQuery(url.Values{"profile": {in}}).Profile; got != want {
			t.Errorf("profile=%q parsed as %q, want %q", in, got, want)
		}
	}
}

func TestThresholdsFromResolvesCustomProfiles(t *testing.T) {
	lively := interactivity.Profile{
		ID: livelyID, Enabled: true, AllowReact: true, ReactionThreshold: 0.21,
		MaxIntrusion: 0.77, ReactionSuitabilityMin: 0.31,
	}
	inert := interactivity.Profile{ID: deletedID}
	thresholds := ThresholdsFrom(lookupOf(lively, inert))

	got, ok := thresholds(livelyID)
	if !ok || got.React != 0.21 || got.MaxIntrusion != 0.77 || got.ReactSuitability != 0.31 || !got.AllowReact || got.AllowReply {
		t.Fatalf("custom thresholds = %+v, %v", got, ok)
	}
	if _, ok := thresholds(deletedID); ok {
		t.Error("a disabled custom profile has no markers")
	}
	if _, ok := thresholds("custom:cccccccc"); ok {
		t.Error("an unknown custom profile has no markers")
	}
	if _, ok := thresholds("talk_low"); !ok {
		t.Error("built-ins still resolve")
	}

	if _, ok := ThresholdsFrom(nil)(livelyID); ok {
		t.Error("without a lookup only the built-ins resolve")
	}
	if _, ok := BuiltinThresholds("talk_low"); !ok {
		t.Error("BuiltinThresholds lost the built-ins")
	}
}

// customSnapshot holds decisions of a built-in profile, a live custom one and
// a deleted one.
func customSnapshot() statistics.InteractionSnapshot {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }, RubricVersion: 3})
	scores := &statistics.ScoreSet{Base: 0.5, Relevance: 0.6, Contribution: 0.4, Intrusion: 0.1, ReactSuitability: 0.7, ReplySuitability: 0.3}

	for _, profile := range []string{"talk_low", livelyID, deletedID} {
		keys := statistics.InteractionKeys{ChatID: -100, Profile: profile, DecisionModel: "m-a"}
		epoch := c.BeginSubmission(-100)
		c.RecordDecision(statistics.DecisionObservation{
			Epoch: epoch, Keys: keys, Outcome: statistics.OutcomeSelectedReact, Scores: scores, DecisionLatency: time.Second,
		})
	}

	return c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{})
}

func TestScopeBarListsCustomProfilesByNameThenDeletedOnes(t *testing.T) {
	withLabelCatalog(t, adminconfig.EnumOption{Value: livelyID, Label: "Lively"})
	snap := customSnapshot()

	bar := NewScopeBar(snap, snap, Query{Profile: deletedID}, "/statistics/scores", nil)

	var got []string
	for _, choice := range bar.Profiles {
		got = append(got, choice.Value+"="+choice.Label)
	}

	want := "=All profiles,non_interactive=Non-interactive,reactions_low=Reactions (low),reactions_high=Reactions (high),talk_low=Talk (low),talk_high=Talk (high)," +
		livelyID + "=Lively," + deletedID + "=" + deletedLabel
	if strings.Join(got, ",") != want {
		t.Fatalf("profile choices:\n got %s\nwant %s", strings.Join(got, ","), want)
	}

	last := bar.Profiles[len(bar.Profiles)-1]
	if !last.Selected || bar.Label != "All chats, profile "+deletedLabel {
		t.Errorf("selected = %v, label = %q", last.Selected, bar.Label)
	}
}

func TestScopeBarKeepsASelectedCustomProfileNobodyObserved(t *testing.T) {
	withLabelCatalog(t)
	snap := emptySnapshot()

	bar := NewScopeBar(snap, snap, Query{Profile: deletedID}, "/statistics/scores", nil)
	last := bar.Profiles[len(bar.Profiles)-1]
	if last.Value != deletedID || !last.Selected || last.Label != deletedLabel {
		t.Fatalf("the selection vanished from the choices: %+v", bar.Profiles)
	}

	// Nothing but the built-ins (and All) when no custom profile exists.
	bar = NewScopeBar(snap, snap, Query{}, "/statistics/scores", nil)
	if len(bar.Profiles) != 1+len(adminconfig.InteractionProfiles()) {
		t.Fatalf("choices = %+v", bar.Profiles)
	}
}

func TestScoresMarksTheCustomProfilesThresholds(t *testing.T) {
	withLabelCatalog(t, adminconfig.EnumOption{Value: livelyID, Label: "Lively"})
	lively := interactivity.Profile{ID: livelyID, Enabled: true, AllowReact: true, ReactionThreshold: 0.21, MaxIntrusion: 0.77, ReactionSuitabilityMin: 0.31}
	snap := customSnapshot()

	page := Scores(snap, Query{Profile: livelyID}, ThresholdsFrom(lookupOf(lively)))
	base := figureByID(t, page, "base")
	if base.Title != "Base score: Lively" {
		t.Fatalf("title = %q", base.Title)
	}
	if len(base.Hists) != 1 || len(base.Hists[0].Markers) == 0 {
		t.Fatalf("no threshold marker for the custom profile: %+v", base.Hists)
	}

	// Without a lookup the same profile has no markers.
	page = Scores(snap, Query{Profile: livelyID}, ThresholdsFrom(nil))
	if got := figureByID(t, page, "base").Hists[0].Markers; len(got) != 0 {
		t.Fatalf("markers without a lookup: %+v", got)
	}

	// Across profiles the deleted one is labelled as such.
	page = Scores(snap, Query{}, ThresholdsFrom(lookupOf(lively)))
	titles := ""
	for _, fig := range page.Figures {
		titles += fig.Title + "\n"
	}
	for _, want := range []string{"Base score: Lively", "Base score: " + deletedLabel} {
		if !strings.Contains(titles, want) {
			t.Errorf("no figure %q in:\n%s", want, titles)
		}
	}
}

func TestCompareByProfileLabelsCustomAndDeletedProfiles(t *testing.T) {
	withLabelCatalog(t, adminconfig.EnumOption{Value: livelyID, Label: "Lively"})

	table := Compare(customSnapshot(), Query{}, ByProfile).Figures[0].Table
	if table == nil || len(table.Rows) != 3 {
		t.Fatalf("table = %+v", table)
	}

	rowOf(t, table, "Lively")
	rowOf(t, table, deletedLabel)
	rowOf(t, table, "Talk (low)")
}

// A live profile may be named like the deleted-profile label; only a profile
// the catalog does not know gets the suffix.
func TestProfileLabelDecidesDeletionByLookupNotByText(t *testing.T) {
	withLabelCatalog(t, adminconfig.EnumOption{Value: livelyID, Label: adminconfig.DeletedProfileLabel})

	if got := profileLabel(livelyID); got != adminconfig.DeletedProfileLabel {
		t.Errorf("a live profile named %q reads %q", adminconfig.DeletedProfileLabel, got)
	}
	if got := profileLabel(deletedID); got != deletedLabel {
		t.Errorf("a deleted profile reads %q, want %q", got, deletedLabel)
	}
}
