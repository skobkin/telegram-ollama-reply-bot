package stats

import (
	"fmt"
	"strconv"

	"telegram-ollama-reply-bot/internal/statistics"
)

// Coord is a coordinate or length in an SVG's user units. It prints with one
// decimal, so the templates never emit exponents or long float tails.
type Coord float64

// String implements fmt.Stringer; html/template uses it for output.
func (c Coord) String() string { return strconv.FormatFloat(float64(c), 'f', 1, 64) }

// The charts are plain geometry. The templates draw them as inline SVG whose
// colours come from classes in app.css; nothing here knows about colour
// beyond a series class name ("c1".."c6"). Every drawn element carries its
// label and count (data-label / data-count), the same numbers the Data as
// text block prints.

const (
	barsWidth      = 760
	barsLabelWidth = 220
	barsMax        = 200
	barsRowHeight  = 28
	barsBarHeight  = 16
)

// maxLabelRunes is how many characters of a row label fit left of the bars.
const maxLabelRunes = 30

// shortLabel cuts a long label to fit the label column, ending it with an
// ellipsis; short labels are returned unchanged.
func shortLabel(s string) string {
	r := []rune(s)
	if len(r) <= maxLabelRunes {
		return s
	}

	return string(r[:maxLabelRunes-1]) + "…"
}

// BarInput is one horizontal bar: a label, the count that sets the length,
// and the text printed after the bar (typically a rate such as
// "42.0% (21/50)", or "—").
type BarInput struct {
	Label  string
	Count  uint64
	Detail string
	// Class is the series class ("c1".."c6") that colours the bar.
	Class string
}

// BarRow is one laid-out bar.
type BarRow struct {
	Label, Detail, Class string
	// Short is the label as drawn: cut with an ellipsis when it would run
	// into the bars; the full Label is its tooltip.
	Short string
	Count uint64
	// Value is the count as text, printed with Detail after the bar.
	Value string
	// LabelX is the right edge of the label, BarX the left edge of the bar,
	// TextX where the value text starts; Y is the row top, TextY the text
	// baseline.
	LabelX, BarX, TextX, Y, TextY, H, W Coord
}

// Bars is a horizontal bar chart, every bar scaled to the largest count.
type Bars struct {
	Width, Height int
	BarMax        Coord
	Rows          []BarRow
	// Empty is true when no bar has a count: the chart then says so instead
	// of drawing a row of nothing.
	Empty bool
}

// NewBars lays out horizontal bars, one per input, scaled so the largest
// count fills BarMax.
func NewBars(rows []BarInput) Bars {
	b := Bars{Width: barsWidth, Height: len(rows)*barsRowHeight + 8, BarMax: barsMax, Empty: true}

	var maxCount uint64

	for _, r := range rows {
		maxCount = max(maxCount, r.Count)
	}

	b.Empty = maxCount == 0

	for i, r := range rows {
		w := Coord(0)
		if maxCount > 0 {
			w = Coord(float64(barsMax) * float64(r.Count) / float64(maxCount))
		}

		y := Coord(4 + i*barsRowHeight)
		b.Rows = append(b.Rows, BarRow{
			Label: r.Label, Short: shortLabel(r.Label), Detail: r.Detail, Class: r.Class, Count: r.Count, Value: num(r.Count),
			LabelX: barsLabelWidth - 8, BarX: barsLabelWidth, TextX: barsLabelWidth + w + 8,
			Y: y, TextY: y + barsBarHeight - 3, H: barsBarHeight, W: w,
		})
	}

	return b
}

// SegmentInput is one part of a stacked bar.
type SegmentInput struct {
	Label string
	Count uint64
	Class string
}

// StackedInput is one stacked bar, a row of a comparison. Detail is printed
// after the bar.
type StackedInput struct {
	Label    string
	Detail   string
	Segments []SegmentInput
}

// Segment is one laid-out part of a stacked bar.
type Segment struct {
	Label, Class string
	Count        uint64
	// Share is the segment as a rate of its row, "42.0% (21/50)".
	Share string
	X, W  Coord
}

// StackedRow is one laid-out stacked bar. Each row is scaled to its own
// total (a 100% stack), so rows with different volumes compare by share.
type StackedRow struct {
	Label, Detail string
	// Short is the label as drawn (see BarRow.Short).
	Short        string
	Total        uint64
	Segments     []Segment
	Empty        bool
	LabelX, BarX Coord
	Y, TextX     Coord
	TextY, H     Coord
}

// LegendItem names one series of a stacked chart.
type LegendItem struct{ Label, Class string }

// StackedBars is a set of 100% stacked horizontal bars with a legend.
type StackedBars struct {
	Width, Height int
	BarWidth      Coord
	Rows          []StackedRow
	Legend        []LegendItem
}

// NewStackedBars lays out stacked bars. The legend lists each distinct
// segment label once, in order of first appearance.
func NewStackedBars(rows []StackedInput) StackedBars {
	const barWidth = 300

	s := StackedBars{Width: barsWidth, Height: len(rows)*barsRowHeight + 8, BarWidth: barWidth}

	seen := map[string]bool{}

	for i, r := range rows {
		y := Coord(4 + i*barsRowHeight)
		row := StackedRow{
			Label: r.Label, Short: shortLabel(r.Label), Detail: r.Detail, Empty: true,
			LabelX: barsLabelWidth - 8, BarX: barsLabelWidth, TextX: barsLabelWidth + barWidth + 8,
			Y: y, TextY: y + barsBarHeight - 3, H: barsBarHeight,
		}

		for _, seg := range r.Segments {
			row.Total += seg.Count

			if !seen[seg.Label] {
				seen[seg.Label] = true
				s.Legend = append(s.Legend, LegendItem{Label: seg.Label, Class: seg.Class})
			}
		}

		row.Empty = row.Total == 0

		x := Coord(barsLabelWidth)

		for _, seg := range r.Segments {
			w := Coord(0)
			if row.Total > 0 {
				w = Coord(float64(barWidth) * float64(seg.Count) / float64(row.Total))
			}

			row.Segments = append(row.Segments, Segment{
				Label: seg.Label, Class: seg.Class, Count: seg.Count, Share: ratio(seg.Count, row.Total), X: x, W: w,
			})
			x += w
		}

		s.Rows = append(s.Rows, row)
	}

	return s
}

const (
	histWidth   = 760
	histPlotX   = 44
	histPlotW   = 700
	histPlotH   = 140
	histMarkGap = 14
	// scoreMarkerRows is the number of marker label rows a score histogram
	// always reserves; markerLabelGap offsets a label from its line.
	scoreMarkerRows = 2
	markerLabelGap  = 4
)

// HistBin is one bar of a histogram.
type HistBin struct {
	Label string
	Count uint64
	// Share is the bin as a rate of the histogram's total.
	Share string
	// X, Y, W, H are the bar rectangle; Y is its top. LabelX is where the
	// bin's axis label starts (the bar's left edge).
	X, Y, W, H, LabelX Coord
	// AxisLabel is the short label drawn under the bar.
	AxisLabel string
}

// MarkerInput is a reference line on a score histogram, such as a profile's
// threshold. Value is on the score axis [0,1].
type MarkerInput struct {
	Label string
	Value float64
	Class string
}

// HistMarker is a laid-out reference line.
type HistMarker struct {
	Label, Class string
	Value        string
	// X is the x of the line.
	X Coord
	// Top is the y of the label baseline, Bottom the y the line ends at.
	Top, Bottom Coord
	// LabelX is where the label is anchored, a few units off the line so
	// the text does not sit on it. Anchor is the text-anchor of the label:
	// "start" to the right of the line, "end" to the left of it near the
	// right edge so the label stays inside the chart.
	LabelX Coord
	Anchor string
}

// Hist is a histogram drawn as bars with an optional set of markers.
type Hist struct {
	Title         string
	Width, Height int
	PlotX, PlotY  Coord
	PlotW, PlotH  Coord
	// PlotRight is the x of the plot's right edge, where the x axis ends.
	PlotRight Coord
	// BaseY is the y of the zero line; LabelY the baseline of the axis
	// labels; MaxX and MaxY place the label of the tallest bar's count.
	BaseY    Coord
	LabelY   Coord
	MaxX     Coord
	MaxY     Coord
	Bins     []HistBin
	Markers  []HistMarker
	Total    uint64
	MaxCount uint64
	Empty    bool
	// Unit names what the axis measures ("score", "ms").
	Unit string
}

// NewScoreHist lays out a histogram of a score on the closed domain [0,1].
// A bin i covers [edges[i], edges[i+1]); markers outside [0,1] are dropped
// (a disabled action's threshold of 1 is never drawn as a gate).
func NewScoreHist(title string, h statistics.HistogramSnapshot, markers []MarkerInput) Hist {
	labels := make([]string, len(h.Counts))
	axis := make([]string, len(h.Counts))

	for i := range h.Counts {
		lo, hi := 0.0, 1.0
		if i+1 < len(h.Edges) {
			lo, hi = h.Edges[i], h.Edges[i+1]
		}

		labels[i] = fmt.Sprintf("%.2f–%.2f", lo, hi)
		// Every fifth bin is named on the axis; the rest stay blank.
		if i%5 == 0 {
			axis[i] = fmt.Sprintf("%.2f", lo)
		}
	}

	// Every score histogram reserves the same room for marker labels, so
	// small multiples with and without markers have the same plot height.
	hist := newHist(title, "score", h.Counts, labels, axis, max(len(markers), scoreMarkerRows))

	for _, m := range markers {
		if m.Value < 0 || m.Value > 1 {
			continue
		}

		x := hist.PlotX + Coord(float64(hist.PlotW)*m.Value)

		anchor, dx := "start", Coord(markerLabelGap)
		if m.Value > 0.7 {
			anchor, dx = "end", -markerLabelGap
		}

		hist.Markers = append(hist.Markers, HistMarker{
			Label: m.Label, Class: m.Class, Value: strconv.FormatFloat(m.Value, 'f', -1, 64),
			X: x, Top: Coord(10 + len(hist.Markers)*histMarkGap), Bottom: hist.BaseY, LabelX: x + dx, Anchor: anchor,
		})
	}

	return hist
}

// NewLatencyHist lays out a latency histogram: finite edges in milliseconds
// plus an open-ended terminal bin. Bins are drawn evenly spaced (the grid is
// roughly logarithmic), labelled with their ranges.
func NewLatencyHist(title string, h statistics.HistogramSnapshot) Hist {
	labels := make([]string, len(h.Counts))
	axis := make([]string, len(h.Counts))

	for i := range h.Counts {
		switch {
		case i == 0 && len(h.Edges) > 0:
			labels[i] = "0–" + humanMs(h.Edges[0])
			axis[i] = "0"
		case i > 0 && i < len(h.Edges):
			labels[i] = humanMs(h.Edges[i-1]) + "–" + humanMs(h.Edges[i])
			axis[i] = humanMs(h.Edges[i-1])
		case i > 0 && i-1 < len(h.Edges):
			// The bin past the last edge: the open-ended terminal bin (or,
			// for a histogram that is not marked open-ended, the overflow
			// bin its counts imply).
			labels[i] = "≥" + humanMs(h.Edges[i-1])
			axis[i] = labels[i]
		default:
			labels[i] = strconv.Itoa(i)
		}
	}

	return newHist(title, "ms", h.Counts, labels, axis, 0)
}

func newHist(title, unit string, counts []uint64, labels, axis []string, markers int) Hist {
	plotY := Coord(14 + markers*histMarkGap)
	hist := Hist{
		Title: title, Unit: unit, Width: histWidth,
		PlotX: histPlotX, PlotY: plotY, PlotW: histPlotW, PlotH: histPlotH, PlotRight: histPlotX + histPlotW,
		BaseY: plotY + histPlotH,
	}
	hist.LabelY = hist.BaseY + 16
	hist.MaxX, hist.MaxY = hist.PlotX-6, hist.PlotY+4
	hist.Height = int(hist.BaseY) + 28

	for _, c := range counts {
		hist.Total += c
		hist.MaxCount = max(hist.MaxCount, c)
	}

	hist.Empty = hist.Total == 0

	n := len(counts)
	if n == 0 {
		return hist
	}

	step := float64(histPlotW) / float64(n)

	for i, c := range counts {
		h := Coord(0)
		if hist.MaxCount > 0 {
			h = Coord(float64(histPlotH) * float64(c) / float64(hist.MaxCount))
		}

		x := hist.PlotX + Coord(step*float64(i))
		hist.Bins = append(hist.Bins, HistBin{
			Label: labels[i], AxisLabel: axis[i], Count: c, Share: ratio(c, hist.Total),
			X: x, W: Coord(step), Y: hist.BaseY - h, H: h, LabelX: x,
		})
	}

	return hist
}

// Table is the histogram as a table: one row per bin, with its share of the
// total ("—" for an empty histogram).
func (h Hist) Table() Table {
	t := Table{
		Caption: fmt.Sprintf("%s (N=%d)", h.Title, h.Total),
		Head:    []string{"Bin", "Count", "Share"},
	}

	for _, b := range h.Bins {
		t.Rows = append(t.Rows, []string{b.Label, num(b.Count), b.Share})
	}

	return t
}

// MarkerTable lists the markers drawn on the histogram, so the Data as text
// block carries the thresholds the chart shows.
func (h Hist) MarkerTable() Table {
	t := Table{Caption: h.Title + " markers", Head: []string{"Marker", "Score"}}

	for _, m := range h.Markers {
		t.Rows = append(t.Rows, []string{m.Label, m.Value})
	}

	return t
}

// PercentileTable renders approximate percentiles of a latency histogram:
// "≈1.5s" for an interpolated value, "≥120s" when the percentile falls in the
// open-ended bin (only a lower bound exists), "—" without data.
func PercentileTable(title string, p statistics.LatencyPercentiles, samples uint64) Table {
	return Table{
		Caption: fmt.Sprintf("%s percentiles, approximated from the histogram (N=%d)", title, samples),
		Head:    []string{"Percentile", "Latency"},
		Rows:    [][]string{{"p50", percentileCell(p.P50)}, {"p90", percentileCell(p.P90)}, {"p99", percentileCell(p.P99)}},
	}
}

// percentileCell renders one percentile: "≈1.5s" for an interpolated value,
// "≥120s" when it falls in the open-ended bin (only a lower bound exists),
// "—" without data.
func percentileCell(v *statistics.PercentileValue) string {
	switch {
	case v == nil:
		return dash
	case v.AtLeastMs != nil:
		return "≥" + humanMs(*v.AtLeastMs)
	case v.ApproxMs != nil:
		return "≈" + humanMs(*v.ApproxMs)
	default:
		return dash
	}
}
