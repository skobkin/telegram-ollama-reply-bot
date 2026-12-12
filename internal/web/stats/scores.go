package stats

import (
	"slices"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/statistics"
)

// Marker classes (app.css).
const (
	markReact = "m1"
	markReply = "m2"
	markVeto  = "m3"
)

func fmtScore(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// baseMarkers are the gates of a profile on its base-score histogram. A
// gate of a disabled action is not drawn.
func baseMarkers(t Thresholds) []MarkerInput {
	var m []MarkerInput

	if t.AllowReact {
		m = append(m, MarkerInput{Label: "React from " + fmtScore(t.React), Value: t.React, Class: markReact})
	}

	if t.AllowReply {
		m = append(m, MarkerInput{Label: "Reply from " + fmtScore(t.Reply), Value: t.Reply, Class: markReply})
	}

	return m
}

// Scores answers "where do the thresholds sit against what the model
// scores?". The base score is drawn once per profile, each with its own
// thresholds: the gates of different profiles are never marked on one
// histogram. With a profile selected, the component scores carry that
// profile's veto and suitability minimums; across profiles they carry none.
func Scores(snap statistics.InteractionSnapshot, q Query, thresholds ThresholdFunc) Page {
	p := Page{
		Key:     "scores",
		Title:   "Scores",
		Heading: "Where do the thresholds sit against what the model scores?",
		Notices: SnapshotNotices(snap),
	}

	if !HasData(snap) {
		p.Empty = emptyMessage(q)

		return p
	}

	if thresholds == nil {
		thresholds = func(string) (Thresholds, bool) { return Thresholds{}, false }
	}

	const baseNote = "Scores are recorded only for decisions where the model answered. Markers show the profile's current thresholds; earlier presets are not reconstructible."

	sc := snap.Decision.Totals.ScoreHistograms

	if q.Profile != "" {
		t, known := thresholds(q.Profile)

		var markers []MarkerInput
		if known {
			markers = baseMarkers(t)
		}

		p.Figures = append(p.Figures, Figure{
			ID: "base", Title: "Base score: " + profileLabel(q.Profile), Note: baseNote,
			Hists: []Hist{NewScoreHist("Base score", sc.Base, markers)},
		}.Seal())
		p.Figures = append(p.Figures, componentsFigure(sc, t, known,
			"Markers: the profile's veto and suitability minimums."))

		return p
	}

	for _, g := range baseByProfile(snap) {
		var markers []MarkerInput
		if t, ok := thresholds(g.profile); ok && !g.overflow {
			markers = baseMarkers(t)
		}

		id, title := "base-"+g.profile, "Base score: "+profileLabel(g.profile)
		if g.overflow {
			id, title = "base-overflow", "Base score: other profiles (overflow)"
		}

		p.Figures = append(p.Figures, Figure{
			ID: id, Title: title, Hists: []Hist{NewScoreHist("Base score", g.base, markers)},
			Note: baseNote,
		}.Seal())
	}

	p.Notices = append(p.Notices, "Select a profile to see its thresholds on the component scores; across profiles they differ, so none are drawn.")
	p.Figures = append(p.Figures, componentsFigure(sc, Thresholds{}, false, "All profiles together."))

	return p
}

// profileLabel names a profile for the statistics pages. A custom profile the
// catalog no longer knows reads "Deleted profile (<8 hex>)": statistics outlive
// profiles, and several deleted ones must stay tell-apart in a select, a
// compare table and a chart title. The shared adminconfig label stays without
// the suffix for the settings screens.
func profileLabel(profile string) string {
	id := adminconfig.InteractionProfile(profile)

	if adminconfig.IsCustomProfileID(id) && !knownProfile(profile) {
		return adminconfig.DeletedProfileLabel + " (" + strings.TrimPrefix(profile, adminconfig.CustomProfileIDPrefix) + ")"
	}

	return adminconfig.InteractionProfileLabel(id)
}

// knownProfile reports whether the catalog holds the profile: decided by the
// lookup, not by its label (a live profile may be named "Deleted profile").
func knownProfile(profile string) bool {
	for _, option := range adminconfig.ProfileEnumOptions() {
		if option.Value == profile {
			return true
		}
	}

	return false
}

// componentsFigure draws the five component scores as small multiples.
func componentsFigure(sc statistics.ScoreHistograms, t Thresholds, known bool, note string) Figure {
	var intrusion, react, reply []MarkerInput

	if known {
		intrusion = []MarkerInput{{Label: "Veto from " + fmtScore(t.MaxIntrusion), Value: t.MaxIntrusion, Class: markVeto}}

		if t.AllowReact {
			react = []MarkerInput{{Label: "Minimum " + fmtScore(t.ReactSuitability), Value: t.ReactSuitability, Class: markReact}}
		}

		if t.AllowReply {
			reply = []MarkerInput{{Label: "Minimum " + fmtScore(t.ReplySuitability), Value: t.ReplySuitability, Class: markReply}}
		}
	}

	return Figure{
		ID: "components", Title: "Component scores", Note: note, Grid: true,
		Hists: []Hist{
			NewScoreHist("Relevance", sc.Relevance, nil),
			NewScoreHist("Contribution", sc.Contribution, nil),
			NewScoreHist("Intrusion", sc.Intrusion, intrusion),
			NewScoreHist("React suitability", sc.ReactSuitability, react),
			NewScoreHist("Reply suitability", sc.ReplySuitability, reply),
		},
	}.Seal()
}

type profileBase struct {
	profile  string
	overflow bool
	base     statistics.HistogramSnapshot
}

// baseByProfile sums the base-score histograms of the decision buckets per
// profile, in the profile enum's order; unknown profiles follow by name and
// the overflow profile comes last (one group, never given a profile's gates).
func baseByProfile(snap statistics.InteractionSnapshot) []profileBase {
	sums := map[string]*profileBase{}
	overflow := &profileBase{overflow: true}

	for _, b := range snap.Decision.Buckets {
		target := overflow
		if !b.ProfileOverflow {
			g, ok := sums[b.Profile]
			if !ok {
				g = &profileBase{profile: b.Profile}
				sums[b.Profile] = g
			}

			target = g
		}

		target.base = addHist(target.base, b.Histograms.Base)
	}

	var out []profileBase

	seen := map[string]bool{}

	for _, pr := range adminconfig.InteractionProfiles() {
		if g, ok := sums[string(pr)]; ok {
			out = append(out, *g)
			seen[string(pr)] = true
		}
	}

	var rest []string

	for name := range sums {
		if !seen[name] {
			rest = append(rest, name)
		}
	}

	slices.Sort(rest)

	for _, name := range rest {
		out = append(out, *sums[name])
	}

	if len(overflow.base.Counts) > 0 {
		out = append(out, *overflow)
	}

	return out
}

// addHist adds two histograms bin by bin (same edges by construction); the
// zero value is the identity.
func addHist(a, b statistics.HistogramSnapshot) statistics.HistogramSnapshot {
	if len(a.Counts) == 0 {
		return statistics.HistogramSnapshot{
			Edges: append([]float64(nil), b.Edges...), OpenEnded: b.OpenEnded, Counts: append([]uint64(nil), b.Counts...),
		}
	}

	for i := range a.Counts {
		if i < len(b.Counts) {
			a.Counts[i] += b.Counts[i]
		}
	}

	return a
}
