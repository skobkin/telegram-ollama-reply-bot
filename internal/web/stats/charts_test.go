package stats

import (
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/statistics"
)

func TestNewBarsScalesToTheLargestCount(t *testing.T) {
	b := NewBars([]BarInput{
		{Label: "Ignore", Count: 50, Detail: "50.0% (50/100)", Class: "c1"},
		{Label: "React", Count: 25, Detail: "25.0% (25/100)", Class: "c2"},
		{Label: "Reply", Count: 0, Detail: "0.0% (0/100)", Class: "c3"},
	})

	if len(b.Rows) != 3 || b.Empty {
		t.Fatalf("rows = %d, empty = %v", len(b.Rows), b.Empty)
	}

	if b.Rows[0].W != b.BarMax {
		t.Errorf("largest bar width = %v, want the full %v", b.Rows[0].W, b.BarMax)
	}

	if got, want := float64(b.Rows[1].W), float64(b.BarMax)/2; got != want {
		t.Errorf("half bar width = %v, want %v", got, want)
	}

	if b.Rows[2].W != 0 {
		t.Errorf("zero bar width = %v, want 0", b.Rows[2].W)
	}

	if b.Rows[1].Count != 25 || b.Rows[1].Label != "React" || b.Rows[1].Detail != "25.0% (25/100)" {
		t.Errorf("row 1 lost its data: %+v", b.Rows[1])
	}

	if b.Height <= 0 || b.Rows[2].Y <= b.Rows[1].Y {
		t.Errorf("rows are not laid out top to bottom: %+v", b.Rows)
	}
}

func TestNewBarsAllZeroIsEmpty(t *testing.T) {
	b := NewBars([]BarInput{{Label: "A", Count: 0}, {Label: "B", Count: 0}})
	if !b.Empty {
		t.Error("all-zero bars must be flagged empty")
	}

	for _, r := range b.Rows {
		if r.W != 0 {
			t.Errorf("zero row has width %v", r.W)
		}
	}
}

func TestNewStackedBarsSharesAddUpToTheRow(t *testing.T) {
	s := NewStackedBars([]StackedInput{
		{Label: "Profile A", Segments: []SegmentInput{
			{Label: "Ignore", Count: 6, Class: "c1"},
			{Label: "React", Count: 3, Class: "c2"},
			{Label: "Reply", Count: 1, Class: "c3"},
		}},
		{Label: "Profile B", Segments: []SegmentInput{
			{Label: "Ignore", Count: 0, Class: "c1"},
			{Label: "React", Count: 0, Class: "c2"},
			{Label: "Reply", Count: 0, Class: "c3"},
		}},
	})

	a, b := s.Rows[0], s.Rows[1]
	if a.Total != 10 {
		t.Fatalf("total = %d", a.Total)
	}

	var sum Coord
	for _, seg := range a.Segments {
		sum += seg.W
	}

	if diff := float64(sum - s.BarWidth); diff > 0.01 || diff < -0.01 {
		t.Errorf("segments sum to %v, want the bar width %v", sum, s.BarWidth)
	}

	if a.Segments[1].X <= a.Segments[0].X {
		t.Errorf("segments are not laid out left to right: %+v", a.Segments)
	}

	if !b.Empty || b.Total != 0 {
		t.Errorf("a zero row must be flagged empty: %+v", b)
	}

	if len(s.Legend) != 3 || s.Legend[0].Label != "Ignore" || s.Legend[2].Class != "c3" {
		t.Errorf("legend = %+v", s.Legend)
	}
}

func scoreHist(counts ...uint64) statistics.HistogramSnapshot {
	edges := make([]float64, len(counts)+1)
	for i := range edges {
		edges[i] = float64(i) / float64(len(counts))
	}

	return statistics.HistogramSnapshot{Edges: edges, Counts: counts}
}

func TestNewScoreHistBinsAndMarkers(t *testing.T) {
	counts := make([]uint64, 20)
	counts[2], counts[10], counts[19] = 4, 8, 2

	h := NewScoreHist("Base score", scoreHist(counts...), []MarkerInput{
		{Label: "React ≥ 0.35", Value: 0.35, Class: "m-react"},
		{Label: "Reply ≥ 0.45", Value: 0.45, Class: "m-reply"},
		{Label: "off", Value: 1.5, Class: "m-none"}, // outside the axis: dropped
	})

	if len(h.Bins) != 20 || h.Total != 14 || h.MaxCount != 8 {
		t.Fatalf("bins = %d, total = %d, max = %d", len(h.Bins), h.Total, h.MaxCount)
	}

	if h.Bins[10].Label != "0.50–0.55" || h.Bins[19].Label != "0.95–1.00" {
		t.Errorf("labels = %q, %q", h.Bins[10].Label, h.Bins[19].Label)
	}

	if h.Bins[10].H <= h.Bins[2].H || h.Bins[0].H != 0 {
		t.Errorf("bar heights do not follow counts: %v %v %v", h.Bins[0].H, h.Bins[2].H, h.Bins[10].H)
	}

	if len(h.Markers) != 2 {
		t.Fatalf("markers = %+v, want the two in range", h.Markers)
	}

	// 0.35 sits at bin 7's left edge: the marker x matches the bar x.
	if h.Markers[0].X != h.Bins[7].X {
		t.Errorf("marker x = %v, want the left edge of bin 7 (%v)", h.Markers[0].X, h.Bins[7].X)
	}

	if h.Markers[0].Label != "React ≥ 0.35" {
		t.Errorf("marker label = %q", h.Markers[0].Label)
	}
}

func TestNewScoreHistEmpty(t *testing.T) {
	h := NewScoreHist("Base score", scoreHist(make([]uint64, 20)...), nil)
	if !h.Empty || h.Total != 0 {
		t.Errorf("empty histogram: %+v", h)
	}

	for _, b := range h.Bins {
		if b.H != 0 {
			t.Errorf("empty histogram draws a bar: %+v", b)
		}
	}

	tb := h.Table()
	for _, r := range tb.Rows {
		if r[2] != "—" {
			t.Errorf("row %v: share of an empty histogram must be —", r)
		}
	}
}

func TestNewLatencyHistLabelsOpenEndedBins(t *testing.T) {
	h := NewLatencyHist("Decision latency", statistics.HistogramSnapshot{
		Edges:     []float64{100, 250, 1000},
		OpenEnded: true,
		Counts:    []uint64{1, 2, 3, 4},
	})

	got := []string{}
	for _, b := range h.Bins {
		got = append(got, b.Label)
	}

	want := []string{"0–100ms", "100ms–250ms", "250ms–1s", "≥1s"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("labels = %v, want %v", got, want)
	}

	if len(h.Markers) != 0 {
		t.Error("a latency histogram has no threshold markers")
	}

	tb := h.Table()
	if tb.Rows[3][1] != "4" || tb.Rows[3][2] != "40.0% (4/10)" {
		t.Errorf("table row = %v", tb.Rows[3])
	}
}

func TestPercentileTableMarksApproximations(t *testing.T) {
	f := func(v float64) *float64 { return &v }

	tb := PercentileTable("Decision", statistics.LatencyPercentiles{
		P50: &statistics.PercentileValue{ApproxMs: f(1500)},
		P90: &statistics.PercentileValue{AtLeastMs: f(120000)},
		P99: nil,
	}, 12)

	if tb.Rows[0][1] != "≈1.5s" || tb.Rows[1][1] != "≥120s" || tb.Rows[2][1] != "—" {
		t.Errorf("rows = %v", tb.Rows)
	}

	empty := PercentileTable("Decision", statistics.LatencyPercentiles{}, 0)
	for _, r := range empty.Rows {
		if r[1] != "—" {
			t.Errorf("empty percentile row = %v", r)
		}
	}
}

func TestNewLatencyHistClosedHistogramDoesNotPanic(t *testing.T) {
	// A histogram not marked open-ended whose counts still run one past the
	// edges, and one with fewer edges than bins.
	closed := NewLatencyHist("Closed", statistics.HistogramSnapshot{Edges: []float64{100, 250}, Counts: []uint64{1, 2, 3}})

	got := []string{}
	for _, b := range closed.Bins {
		got = append(got, b.Label)
	}

	if strings.Join(got, "|") != "0–100ms|100ms–250ms|≥250ms" {
		t.Errorf("closed labels = %v", got)
	}

	ragged := NewLatencyHist("Ragged", statistics.HistogramSnapshot{Edges: []float64{100}, Counts: []uint64{1, 2, 3, 4}})
	if len(ragged.Bins) != 4 || ragged.Bins[3].Label == "" {
		t.Errorf("ragged bins = %+v", ragged.Bins)
	}

	none := NewLatencyHist("No edges", statistics.HistogramSnapshot{Counts: []uint64{5, 6}})
	if len(none.Bins) != 2 {
		t.Errorf("edgeless bins = %+v", none.Bins)
	}
}

func TestShortLabel(t *testing.T) {
	if got := shortLabel("Chat -1001234"); got != "Chat -1001234" {
		t.Errorf("short label changed: %q", got)
	}

	long := strings.Repeat("é", 80)
	got := shortLabel(long)

	if r := []rune(got); len(r) != maxLabelRunes || r[len(r)-1] != '…' {
		t.Errorf("shortLabel = %q (%d runes)", got, len(r))
	}

	b := NewBars([]BarInput{{Label: long, Count: 1}})
	if b.Rows[0].Label != long || b.Rows[0].Short != got {
		t.Errorf("bar row keeps the full label for the tooltip: %+v", b.Rows[0])
	}

	s := NewStackedBars([]StackedInput{{Label: long, Segments: []SegmentInput{{Label: "A", Count: 1}}}})
	if s.Rows[0].Label != long || s.Rows[0].Short != got {
		t.Errorf("stacked row keeps the full label for the tooltip: %+v", s.Rows[0])
	}
}

func TestScoreHistsShareOnePlotHeightAndOffsetMarkerLabels(t *testing.T) {
	plain := NewScoreHist("Relevance", scoreHist(make([]uint64, 20)...), nil)
	one := NewScoreHist("Intrusion", scoreHist(make([]uint64, 20)...), []MarkerInput{{Label: "Veto from 0.8", Value: 0.8, Class: "m3"}})
	two := NewScoreHist("Base", scoreHist(make([]uint64, 20)...), []MarkerInput{
		{Label: "React from 0.35", Value: 0.35, Class: "m1"}, {Label: "Reply from 0.45", Value: 0.45, Class: "m2"},
	})

	if plain.PlotY != one.PlotY || one.PlotY != two.PlotY || plain.Height != two.Height {
		t.Errorf("plot heights differ: %v/%v/%v, %d/%d", plain.PlotY, one.PlotY, two.PlotY, plain.Height, two.Height)
	}

	m := two.Markers
	if m[0].LabelX <= m[0].X || m[0].Anchor != "start" {
		t.Errorf("a left marker label must sit right of its line: %+v", m[0])
	}

	if r := one.Markers[0]; r.LabelX >= r.X || r.Anchor != "end" {
		t.Errorf("a right marker label must sit left of its line: %+v", r)
	}

	if m[1].Top <= m[0].Top {
		t.Errorf("marker labels share a row: %v %v", m[0].Top, m[1].Top)
	}

	if two.PlotRight != two.PlotX+two.PlotW {
		t.Errorf("plot right edge = %v", two.PlotRight)
	}
}

func TestMarkerRowsSkipDroppedMarkers(t *testing.T) {
	h := NewScoreHist("Base", scoreHist(make([]uint64, 20)...), []MarkerInput{
		{Label: "off", Value: 1.5}, {Label: "a", Value: 0.2, Class: "m1"}, {Label: "b", Value: 0.3, Class: "m2"},
	})

	if len(h.Markers) != 2 || h.Markers[0].Top != 10 || h.Markers[1].Top != 24 {
		t.Errorf("markers = %+v", h.Markers)
	}
}

func TestFigureTextCarriesTheMarkers(t *testing.T) {
	h := NewScoreHist("Base score", scoreHist(make([]uint64, 20)...), []MarkerInput{
		{Label: "React from 0.35", Value: 0.35, Class: "m1"},
		{Label: "Reply from 0.45", Value: 0.45, Class: "m2"},
	})

	f := Figure{ID: "base", Title: "Base", Hists: []Hist{h}}.Seal()
	for _, want := range []string{"Base score markers", "React from 0.35", "0.35", "Reply from 0.45", "0.45"} {
		if !strings.Contains(f.Text, want) {
			t.Errorf("text block lacks %q:\n%s", want, f.Text)
		}
	}

	// A histogram without markers adds no marker section.
	plain := Figure{ID: "p", Hists: []Hist{NewScoreHist("Relevance", scoreHist(make([]uint64, 20)...), nil)}}.Seal()
	if strings.Contains(plain.Text, "markers") {
		t.Errorf("unexpected marker section:\n%s", plain.Text)
	}
}
