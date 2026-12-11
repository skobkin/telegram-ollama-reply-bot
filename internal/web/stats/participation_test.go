package stats

import (
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/statistics"
)

func TestParticipationFunnelFromRepresentativeSnapshot(t *testing.T) {
	p := Participation(fixtureSnapshot(t), Query{})

	if p.Heading != "How often does the bot join in, and does it follow through?" {
		t.Errorf("heading = %q", p.Heading)
	}

	if p.Empty != "" {
		t.Errorf("a snapshot with data must not be empty: %q", p.Empty)
	}

	funnel := figureByID(t, p, "funnel")

	want := map[string][2]string{
		"Eligible messages":            {"17", "—"},
		"Evaluated by the model":       {"16", "94.1% (16/17)"},
		"Selected Ignore":              {"7", "43.8% (7/16)"},
		"Selected React":               {"6", "37.5% (6/16)"},
		"Selected Reply":               {"2", "12.5% (2/16)"},
		"Executed turns":               {"8", "100.0% (8/8)"},
		"Reactions applied":            {"5", "62.5% (5/8)"},
		"Text replies sent":            {"1", "12.5% (1/8)"},
		"Turns with any effect":        {"6", "75.0% (6/8)"},
		"Turns without effect":         {"1", "12.5% (1/8)"},
		"Turns failed":                 {"1", "12.5% (1/8)"},
		"Turns interrupted by restart": {"0", "0.0% (0/8)"},
	}

	for label, w := range want {
		row := rowOf(t, funnel.Table, label)
		if row[1] != w[0] || row[3] != w[1] {
			t.Errorf("%s = count %q, rate %q; want %q, %q", label, row[1], row[3], w[0], w[1])
		}
	}

	// The chart draws the same counts the table prints.
	if funnel.Bars == nil || len(funnel.Bars.Rows) != len(funnel.Table.Rows) {
		t.Fatalf("chart rows = %v, table rows = %d", funnel.Bars, len(funnel.Table.Rows))
	}

	for i, r := range funnel.Bars.Rows {
		if r.Label != funnel.Table.Rows[i][0] || r.Value != funnel.Table.Rows[i][1] {
			t.Errorf("chart row %d = %q/%q, table row = %v", i, r.Label, r.Value, funnel.Table.Rows[i])
		}
	}

	if !strings.Contains(funnel.Text, "Evaluated by the model") || !strings.Contains(funnel.Text, "94.1% (16/17)") {
		t.Errorf("text block lost the funnel:\n%s", funnel.Text)
	}
}

func TestParticipationOutcomesAndLedger(t *testing.T) {
	p := Participation(fixtureSnapshot(t), Query{})

	out := figureByID(t, p, "outcomes")
	if r := rowOf(t, out.Table, "Backend timeout"); r[1] != "1" || r[3] != "6.2% (1/16)" {
		t.Errorf("backend timeout row = %v", r)
	}

	if r := rowOf(t, out.Table, "Ignore: below the thresholds"); r[1] != "6" {
		t.Errorf("below-threshold row = %v", r)
	}

	led := figureByID(t, p, "ledger")
	if r := rowOf(t, led.Table, "Still in progress"); r[1] != "1" || r[3] != "5.9% (1/17)" {
		t.Errorf("in-progress row = %v", r)
	}

	if r := rowOf(t, led.Table, "Decision phases ended"); r[1] != "16" {
		t.Errorf("ended row = %v", r)
	}

	fail := figureByID(t, p, "failures")
	if r := rowOf(t, fail.Table, "Generation failed"); r[1] != "1" || r[3] != "100.0% (1/1)" {
		t.Errorf("generation failure row = %v", r)
	}
}

func TestParticipationProfileFilterOmitsEligibility(t *testing.T) {
	c := fixtureCollector(t)
	q := Query{Profile: "talk_low"}
	snap := c.InteractionSnapshot(q.Scope(), q.Filters())

	p := Participation(snap, q)
	funnel := figureByID(t, p, "funnel")

	if r := rowOf(t, funnel.Table, "Eligible messages"); r[1] != "—" {
		t.Errorf("eligible under a filter = %q, want —", r[1])
	}

	// Without the eligibility denominator the evaluated rate is "—", not 0%.
	if r := rowOf(t, funnel.Table, "Evaluated by the model"); r[3] != "—" || r[1] != "11" {
		t.Errorf("evaluated row = %v", r)
	}

	if r := rowOf(t, funnel.Table, "Selected React"); r[3] != "36.4% (4/11)" {
		t.Errorf("react share = %q, want 4 of 11 evaluated", r[3])
	}

	for _, f := range p.Figures {
		if f.ID == "ledger" || f.ID == "preflight" {
			t.Errorf("figure %q needs the chat-keyed sections the filter omits", f.ID)
		}
	}

	if !strings.Contains(strings.Join(p.Notices, " "), "per chat") {
		t.Errorf("notices should explain the omitted sections: %v", p.Notices)
	}
}

func TestParticipationEmptySnapshot(t *testing.T) {
	p := Participation(emptySnapshot(), Query{})
	if p.Empty == "" || len(p.Figures) != 0 {
		t.Errorf("empty snapshot: empty = %q, figures = %d", p.Empty, len(p.Figures))
	}

	narrowed := Participation(emptySnapshot(), Query{Profile: "talk_low"})
	if !strings.Contains(narrowed.Empty, "selection") {
		t.Errorf("a narrowed empty view must say the data may be elsewhere: %q", narrowed.Empty)
	}
}

func TestParticipationZeroDenominatorShowsDashEverywhere(t *testing.T) {
	snap := emptySnapshot()
	snap.Decision.Totals.Outcomes.SelectedReact = 3 // selected, yet nothing evaluated and nothing eligible
	snap.Submission = &statistics.SubmissionTotals{Submitted: 1}

	p := Participation(snap, Query{})
	funnel := figureByID(t, p, "funnel")

	row := rowOf(t, funnel.Table, "Selected React")
	if row[3] != "—" {
		t.Fatalf("rate over zero evaluations = %q, want —", row[3])
	}

	for _, r := range funnel.Bars.Rows {
		if r.Label == "Selected React" && r.Detail != "—" {
			t.Errorf("chart label = %q, want —", r.Detail)
		}
	}

	var reactLine string

	for _, l := range strings.Split(funnel.Text, "\n") {
		if strings.HasPrefix(l, "Selected React") {
			reactLine = l
		}
	}

	if !strings.HasSuffix(reactLine, "—") || strings.Contains(funnel.Text, "NaN") {
		t.Errorf("text block shows a fake rate for a zero denominator: %q", reactLine)
	}
}

func TestParticipationNoticesCarryOverflowAndInexactTotals(t *testing.T) {
	snap := fixtureSnapshot(t)
	snap.FilteredTotalsExact = false
	snap.UntrackedSelection = "no tracked observations match this selection; activity may be folded into the overflow buckets"
	snap.Decision.Buckets = append(snap.Decision.Buckets, statistics.DecisionBucket{ChatOverflow: true})
	snap.Persistence.State = statistics.PersistWriteFailing

	notes := strings.Join(Participation(snap, Query{}).Notices, "\n")
	for _, want := range []string{"may be incomplete", "No tracked observations match", "overflow buckets", "Saving statistics is failing"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notices missing %q:\n%s", want, notes)
		}
	}
}
