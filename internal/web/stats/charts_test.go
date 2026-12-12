package stats

import (
	"math"
	"slices"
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

// A rate over a nonzero denominator is a result even when its count is zero.
func TestNewBarsZeroCountWithADenominatorIsNotEmpty(t *testing.T) {
	b := NewBars([]BarInput{{Label: "Failed", Count: 0, Den: 4, Detail: "0.0% (0/4)"}})
	if b.Empty {
		t.Error("a 0/4 row was flagged empty")
	}

	if len(b.Rows) != 1 || b.Rows[0].W != 0 || b.Rows[0].Detail != "0.0% (0/4)" {
		t.Errorf("row = %+v", b.Rows)
	}

	if !NewBars([]BarInput{{Label: "A"}, {Label: "B", Den: 0}}).Empty {
		t.Error("rows without count and denominator must stay empty")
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

func lineTexts(lines []LabelLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Text)
	}

	return out
}

func TestLabelColumnFitsTheLongestLabelUpToACap(t *testing.T) {
	const model = "gemma-4-12b-it-qat-rp · proactive"

	// A 33-character label fits the column on one line, untruncated.
	b := NewBars([]BarInput{{Label: model, Count: 3}, {Label: "short", Count: 1}})
	if got := lineTexts(b.Rows[0].Lines); len(got) != 1 || got[0] != model {
		t.Fatalf("lines = %q, want the whole label on one line", got)
	}

	if b.Rows[0].Label != model {
		t.Errorf("the full label is the tooltip: %q", b.Rows[0].Label)
	}

	if b.Rows[0].BarX <= 220 || b.Rows[0].BarX > labelColMax {
		t.Errorf("label column = %v, want it widened past the old 220 and within the cap %d", b.Rows[0].BarX, labelColMax)
	}

	if b.Rows[1].BarX != b.Rows[0].BarX || b.Rows[0].LabelX != b.Rows[0].BarX-labelMargin {
		t.Errorf("rows share one label column: %+v %+v", b.Rows[0], b.Rows[1])
	}

	// Short labels get the minimum column.
	if narrow := NewBars([]BarInput{{Label: "a", Count: 1}}); narrow.Rows[0].BarX != labelColMin {
		t.Errorf("minimum column = %v", narrow.Rows[0].BarX)
	}
}

func TestLongLabelsWrapOntoTwoLinesThenTruncate(t *testing.T) {
	wrapping := "gemma-4-12b-it-qat-rp-with-a-very-long-name · proactive decision turns"
	b := NewBars([]BarInput{{Label: wrapping, Count: 1}, {Label: "x", Count: 1}})

	lines := lineTexts(b.Rows[0].Lines)
	if len(lines) != 2 || strings.Contains(strings.Join(lines, ""), "…") {
		t.Fatalf("lines = %q, want two lines without truncation", lines)
	}

	if lines[0]+" "+lines[1] != wrapping && lines[0]+lines[1] != wrapping {
		t.Errorf("wrapped lines lose text: %q", lines)
	}

	if b.Rows[0].BarX != labelColMax || b.Rows[0].Lines[1].Y <= b.Rows[0].Lines[0].Y {
		t.Errorf("a wrapped label uses the capped column and two baselines: %+v", b.Rows[0])
	}

	if b.Rows[1].Y <= b.Rows[0].Y+barsRowHeight {
		t.Errorf("a two-line row is taller: rows at %v and %v", b.Rows[0].Y, b.Rows[1].Y)
	}

	if want := 2*barsRowHeight + wrapRowExtra + barsPad; b.Height != want {
		t.Errorf("height = %d, want %d", b.Height, want)
	}

	huge := strings.Repeat("é", 200)
	h := NewBars([]BarInput{{Label: huge, Count: 1}})

	hl := h.Rows[0].Lines
	if len(hl) != 2 || !strings.HasSuffix(hl[1].Text, "…") || h.Rows[0].Label != huge {
		t.Errorf("an over-long label is cut on its second line and keeps the full tooltip: %q", lineTexts(hl))
	}

	if n := len([]rune(hl[0].Text)); n > (labelColMax-2*labelMargin)/labelCharWidth {
		t.Errorf("first line has %d runes, over the column", n)
	}

	s := NewStackedBars([]StackedInput{{Label: wrapping, Segments: []SegmentInput{{Label: "A", Count: 1}}}})
	if len(s.Rows[0].Lines) != 2 || s.Rows[0].Label != wrapping || s.Rows[0].BarX != labelColMax {
		t.Errorf("stacked rows wrap too: %+v", s.Rows[0])
	}
}

func TestWrapLabelBreaksAtSeparators(t *testing.T) {
	if got := wrapLabel("alpha beta gamma", 12); got[0] != "alpha beta" || got[1] != "gamma" {
		t.Errorf("space break: %q", got)
	}

	if got := wrapLabel("alpha-beta-gamma-delta", 12); got[0] != "alpha-beta-" || got[1] != "gamma-delta" {
		t.Errorf("hyphen break: %q", got)
	}

	if got := wrapLabel("abcdefghijklmnopqrst", 12); got[0] != "abcdefghijkl" || got[1] != "mnopqrst" {
		t.Errorf("hard break: %q", got)
	}
}

func TestHistogramYTicks(t *testing.T) {
	cases := []struct {
		max   uint64
		ticks []string
		top   uint64
	}{
		{1, []string{"0", "1"}, 1},
		{3, []string{"0", "1", "2", "3"}, 3},
		{7, []string{"0", "5", "10"}, 10},
		{13, []string{"0", "5", "10", "15"}, 15},
		{100, []string{"0", "50", "100"}, 100},
		{120, []string{"0", "50", "100", "150"}, 150},
		{8421, []string{"0", "5000", "10000"}, 10000},
	}

	for _, c := range cases {
		h := NewLatencyHist("t", statistics.HistogramSnapshot{Edges: []float64{10}, Counts: []uint64{c.max, 0}})

		var got []string
		for _, tk := range h.Ticks {
			got = append(got, tk.Label)
		}

		if !slices.Equal(got, c.ticks) || h.AxisMax != c.top {
			t.Errorf("max %d: ticks %q top %d, want %q top %d", c.max, got, h.AxisMax, c.ticks, c.top)
		}

		first, last := h.Ticks[0], h.Ticks[len(h.Ticks)-1]
		if first.Y != h.BaseY || first.Grid || last.Y != h.PlotY || !last.Grid {
			t.Errorf("max %d: zero tick %+v / top tick %+v, plot %v..%v", c.max, first, last, h.PlotY, h.BaseY)
		}

		// The tallest bar reaches the top tick: bars use the axis maximum.
		if bin := h.Bins[0]; bin.Y != h.PlotY && c.max == c.top {
			t.Errorf("max %d: tallest bar top %v, want %v", c.max, bin.Y, h.PlotY)
		}
	}

	empty := NewLatencyHist("t", statistics.HistogramSnapshot{Edges: []float64{10}, Counts: []uint64{0, 0}})
	if len(empty.Ticks) != 0 || empty.AxisMax != 0 {
		t.Errorf("an empty histogram has no ticks: %+v", empty.Ticks)
	}
}

// Counts near the uint64 limit must neither wrap nor loop: the axis either
// reaches a round top without overflow or is left out.
func TestYTicksSurviveHugeCounts(t *testing.T) {
	t.Parallel()

	if step := niceStep(math.MaxUint64, histTickIntervals); step == 0 {
		t.Fatal("niceStep(MaxUint64) = 0")
	}

	ticks, top := yTicks(1e19, 100, 50)
	if top != 1e19 || len(ticks) != 3 || ticks[2].Label != "10000000000000000000" {
		t.Errorf("1e19: ticks %+v, top %d; want 0, 5e18, 1e19", ticks, top)
	}

	for _, max := range []uint64{math.MaxUint64, math.MaxUint64 - 1, 15_000_000_000_000_000_000} {
		ticks, top := yTicks(max, 100, 50)
		if len(ticks) != 0 || top != max {
			t.Errorf("max %d: %d ticks, top %d; want no ticks and the count as the scale", max, len(ticks), top)
		}
	}

	h := NewLatencyHist("t", statistics.HistogramSnapshot{Edges: []float64{10}, Counts: []uint64{math.MaxUint64, 1}})
	if len(h.Ticks) != 0 || h.Bins[0].H != histPlotH {
		t.Errorf("huge histogram: ticks %d, tallest bar %v, want none and %v", len(h.Ticks), h.Bins[0].H, histPlotH)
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
	counts := make([]uint64, 20)
	counts[3] = 5

	h := NewScoreHist("Base score", scoreHist(counts...), []MarkerInput{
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
	plain := Figure{ID: "p", Hists: []Hist{NewScoreHist("Relevance", scoreHist(counts...), nil)}}.Seal()
	if strings.Contains(plain.Text, "markers") {
		t.Errorf("unexpected marker section:\n%s", plain.Text)
	}
}

func TestSealMarksFiguresWithoutDataEmptyAndDropsTheirText(t *testing.T) {
	empty := NewScoreHist("Base score", scoreHist(make([]uint64, 20)...), []MarkerInput{{Label: "React from 0.35", Value: 0.35, Class: "m1"}})

	if f := (Figure{ID: "h", Hists: []Hist{empty}}).Seal(); !f.Empty || f.Text != "" {
		t.Errorf("an empty histogram figure = %+v", f)
	}

	zero := RateFigure("r", "Rates", "", []RateRow{{Label: "A", Count: 0, Of: "all", Den: 0}, {Label: "B", Count: 0, Of: "all", Den: 0}})
	if !zero.Empty || zero.Text != "" || !zero.TableInDetails {
		t.Errorf("a rate figure of zeros = %+v", zero)
	}

	counted := RateFigure("r", "Rates", "", []RateRow{{Label: "A", Count: 2, Of: "all", Den: 4}, {Label: "B", Count: 0, Of: "all", Den: 4}})
	if counted.Empty || counted.Text == "" || !counted.TableInDetails {
		t.Errorf("a rate figure with counts = %+v", counted)
	}

	// A single 0/4 row is a result: the figure is not empty and shows 0.0% (0/4).
	failures := RateFigure("r", "Failures", "", []RateRow{{Label: "Failed", Count: 0, Of: "executed", Den: 4}})
	if failures.Empty || failures.Bars.Empty || failures.Text == "" || !strings.Contains(failures.Text, "0.0% (0/4)") || failures.Bars.Rows[0].Detail != "0.0% (0/4)" {
		t.Errorf("a 0/4 rate figure = %+v", failures)
	}

	// A row the chart leaves out makes the table carry more than the chart:
	// it stays visible, and a figure whose only data is that row is not empty.
	unavailable := RateFigure("r", "Rates", "", []RateRow{{Label: "A", Count: 0, Of: "all", Den: 4}, {Label: "B", Unavailable: true}})
	if unavailable.Empty || unavailable.TableInDetails || unavailable.Text == "" {
		t.Errorf("a rate figure with an unavailable row = %+v", unavailable)
	}

	// A stacked figure's table (turns, tools) carries more than the chart,
	// so an all-empty chart does not make the figure empty.
	table := Table{Head: []string{"Row", "Turns"}, Rows: [][]string{{"x", "4"}}}
	st := Figure{ID: "s", Table: &table, Stacked: &StackedBars{Rows: []StackedRow{{Empty: true}}}}.Seal()

	if st.Empty || st.TableInDetails || st.Text == "" {
		t.Errorf("a stacked figure = %+v", st)
	}

	// A table-only figure is never empty by itself.
	if f := (Figure{ID: "t", Table: &table}).Seal(); f.Empty {
		t.Errorf("a table-only figure is empty: %+v", f)
	}

	// A constructor may declare a table-only figure empty.
	if f := (Figure{ID: "t", Table: &table, Empty: true}).Seal(); !f.Empty || f.Text != "" {
		t.Errorf("a declared-empty figure = %+v", f)
	}
}

func TestTableFirstAndLastHead(t *testing.T) {
	tb := Table{Head: []string{"Tool", "Turns", "Flags"}}
	if tb.FirstHead() != "Tool" || tb.LastHead() != "Flags" {
		t.Errorf("heads = %q %q", tb.FirstHead(), tb.LastHead())
	}

	if (Table{}).FirstHead() != "" || (Table{}).LastHead() != "" {
		t.Error("an empty table has no heads")
	}
}
