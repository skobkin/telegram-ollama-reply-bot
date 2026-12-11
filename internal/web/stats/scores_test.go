package stats

import (
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/statistics"
)

// testThresholds are the profile settings the tests mark on histograms.
func testThresholds(profile string) (Thresholds, bool) {
	switch profile {
	case "talk_low":
		return Thresholds{AllowReact: true, AllowReply: true, React: 0.35, Reply: 0.45, MaxIntrusion: 0.8, ReactSuitability: 0.5, ReplySuitability: 0.4}, true
	case "reactions_high":
		return Thresholds{AllowReact: true, React: 0.25, Reply: 1, MaxIntrusion: 0.8, ReactSuitability: 0.45, ReplySuitability: 0.7}, true
	default:
		return Thresholds{}, false
	}
}

func markerValues(h Hist) []string {
	var out []string
	for _, m := range h.Markers {
		out = append(out, m.Value)
	}

	return out
}

func TestScoresSeparatesProfilesAndNeverMixesThresholds(t *testing.T) {
	p := Scores(fixtureSnapshot(t), Query{}, testThresholds)

	talk := figureByID(t, p, "base-talk_low")
	high := figureByID(t, p, "base-reactions_high")

	if len(talk.Hists) != 1 || len(high.Hists) != 1 {
		t.Fatalf("each profile gets one base histogram, got %d and %d", len(talk.Hists), len(high.Hists))
	}

	if got := strings.Join(markerValues(talk.Hists[0]), ","); got != "0.35,0.45" {
		t.Errorf("talk_low markers = %q, want its own reaction and reply gates", got)
	}

	// reactions_high never replies: only its reaction gate is drawn, and none
	// of talk_low's thresholds leaks in.
	if got := strings.Join(markerValues(high.Hists[0]), ","); got != "0.25" {
		t.Errorf("reactions_high markers = %q, want only its reaction gate", got)
	}

	if talk.Hists[0].Total != 11 || high.Hists[0].Total != 4 {
		t.Errorf("histogram totals = %d and %d, want 11 and 4 (only decisions that produced scores)", talk.Hists[0].Total, high.Hists[0].Total)
	}

	// Without a profile filter the component histograms span profiles, so
	// they carry no thresholds at all.
	comp := figureByID(t, p, "components")
	if len(comp.Hists) != 5 || !comp.Grid {
		t.Fatalf("components = %d hists, grid = %v", len(comp.Hists), comp.Grid)
	}

	for _, h := range comp.Hists {
		if len(h.Markers) != 0 {
			t.Errorf("%s has markers %v across profiles", h.Title, markerValues(h))
		}
	}

	if !strings.Contains(strings.Join(p.Notices, " "), "Select a profile") {
		t.Errorf("notices should point to the profile filter: %v", p.Notices)
	}
}

func TestScoresOneProfileMarksComponentsToo(t *testing.T) {
	c := fixtureCollector(t)
	q := Query{Profile: "talk_low"}
	snap := c.InteractionSnapshot(q.Scope(), q.Filters())

	p := Scores(snap, q, testThresholds)

	base := figureByID(t, p, "base")
	if got := strings.Join(markerValues(base.Hists[0]), ","); got != "0.35,0.45" {
		t.Errorf("base markers = %q", got)
	}

	comp := figureByID(t, p, "components")
	byTitle := map[string]Hist{}

	for _, h := range comp.Hists {
		byTitle[h.Title] = h
	}

	if got := markerValues(byTitle["Intrusion"]); len(got) != 1 || got[0] != "0.8" {
		t.Errorf("intrusion markers = %v, want the veto at 0.8", got)
	}

	if got := markerValues(byTitle["React suitability"]); len(got) != 1 || got[0] != "0.5" {
		t.Errorf("react suitability markers = %v", got)
	}

	if got := markerValues(byTitle["Reply suitability"]); len(got) != 1 || got[0] != "0.4" {
		t.Errorf("reply suitability markers = %v", got)
	}

	if got := markerValues(byTitle["Relevance"]); len(got) != 0 {
		t.Errorf("relevance has no threshold, got %v", got)
	}
}

func TestScoresOverflowProfileHasNoMarkers(t *testing.T) {
	snap := fixtureSnapshot(t)
	hist := snap.Decision.Buckets[0].Histograms.Base
	snap.Decision.Buckets = append(snap.Decision.Buckets, statistics.DecisionBucket{
		ProfileOverflow: true, Histograms: statistics.ScoreHistograms{Base: hist},
	})

	p := Scores(snap, Query{}, testThresholds)
	over := figureByID(t, p, "base-overflow")

	if len(over.Hists[0].Markers) != 0 {
		t.Errorf("overflow profiles mix settings; no markers allowed, got %v", markerValues(over.Hists[0]))
	}
}

func TestScoresEmptySnapshot(t *testing.T) {
	p := Scores(emptySnapshot(), Query{}, testThresholds)
	if p.Empty == "" || len(p.Figures) != 0 {
		t.Errorf("empty snapshot: %q, %d figures", p.Empty, len(p.Figures))
	}
}

func TestScoresUnknownProfileDrawsNoMarkers(t *testing.T) {
	c := fixtureCollector(t)
	q := Query{Profile: "talk_low"}
	snap := c.InteractionSnapshot(q.Scope(), q.Filters())

	p := Scores(snap, q, func(string) (Thresholds, bool) { return Thresholds{}, false })
	if len(figureByID(t, p, "base").Hists[0].Markers) != 0 {
		t.Error("markers drawn for a profile without known thresholds")
	}
}
