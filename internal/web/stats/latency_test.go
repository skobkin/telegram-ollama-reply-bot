package stats

import (
	"strings"
	"testing"
)

func TestLatencyFigures(t *testing.T) {
	p := Latency(fixtureSnapshot(t), Query{})

	if p.Heading != "How long does a decision take?" {
		t.Errorf("heading = %q", p.Heading)
	}

	dec := figureByID(t, p, "decision")
	if dec.Hists[0].Total != 16 {
		t.Errorf("decision histogram N = %d, want 16", dec.Hists[0].Total)
	}

	if r := rowOf(t, dec.Table, "p50"); !strings.HasPrefix(r[1], "≈") {
		t.Errorf("p50 = %q, want an approximation", r[1])
	}

	if exec := figureByID(t, p, "execution"); exec.Hists[0].Total != 8 {
		t.Errorf("execution histogram N = %d, want 8 turns", exec.Hists[0].Total)
	}

	if inf := figureByID(t, p, "inference"); inf.Hists[0].Total != 16 {
		t.Errorf("inference histogram N = %d, want 16 requests", inf.Hists[0].Total)
	}

	// The text block carries both the percentiles and the bins.
	if !strings.Contains(dec.Text, "p90") || !strings.Contains(dec.Text, "500ms–1s") {
		t.Errorf("text block incomplete:\n%s", dec.Text)
	}
}

func TestLatencyEmptySnapshot(t *testing.T) {
	p := Latency(emptySnapshot(), Query{})
	if p.Empty == "" || len(p.Figures) != 0 {
		t.Errorf("empty snapshot: %q, %d figures", p.Empty, len(p.Figures))
	}
}

func TestLatencyPercentilesOfAnEmptyHistogramAreDashes(t *testing.T) {
	snap := fixtureSnapshot(t)
	snap.Execution.Totals.Duration.Counts = make([]uint64, len(snap.Execution.Totals.Duration.Counts))
	snap.Execution.Totals.Percentiles.P50 = nil
	snap.Execution.Totals.Percentiles.P90 = nil
	snap.Execution.Totals.Percentiles.P99 = nil

	exec := figureByID(t, Latency(snap, Query{}), "execution")
	for _, r := range exec.Table.Rows {
		if r[1] != "—" {
			t.Errorf("empty percentile row = %v", r)
		}
	}

	if !exec.Hists[0].Empty {
		t.Error("an empty histogram must be flagged empty")
	}
}
