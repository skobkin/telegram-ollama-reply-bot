package stats

// Figure is one chart-or-table block of a statistics page. It always carries
// its Data as text: the numbers of its table, of every histogram and of
// every marker drawn on one, as aligned plain text.
type Figure struct {
	ID    string
	Title string
	// Note is a sentence under the title: how to read the figure, what its
	// denominator is.
	Note string

	Bars    *Bars
	Stacked *StackedBars
	// Hists are the figure's histograms; Grid lays several of them out as
	// small multiples.
	Hists []Hist
	Grid  bool
	// Table is the figure's table, if it has one.
	Table *Table
	// TableInDetails says the table only repeats the numbers the chart
	// shows, so the page folds it into a collapsed "Table" next to Data as
	// text instead of printing it under the chart. A figure whose table
	// carries more than its chart (more columns, rows the chart leaves out)
	// keeps it visible.
	TableInDetails bool
	// Empty marks a figure with nothing counted: the page prints one empty
	// state line instead of its charts, table and Data as text. Seal sets it
	// for a figure whose charts are all empty and whose table adds nothing
	// to them; a constructor may also set it for a table-only figure.
	Empty bool
	// Caveats are notes printed next to the numbers they affect.
	Caveats []string
	// Text is the Data-as-text block: Table and every histogram table.
	Text string
}

// chartsEmpty reports whether the figure draws charts and none of them has
// data. A table that is not chart-equivalent (more columns than the chart)
// is information the charts do not hold, so such a figure is not empty; the
// percentile table of a histogram figure only restates the histogram.
func (f Figure) chartsEmpty() bool {
	if f.Bars == nil && f.Stacked == nil && len(f.Hists) == 0 {
		return false
	}

	if f.Table != nil && !f.TableInDetails && len(f.Hists) == 0 {
		return false
	}

	if f.Bars != nil && !f.Bars.Empty {
		return false
	}

	if f.Stacked != nil {
		return false // a stacked figure's table (turns, rows) always adds to the chart
	}

	for _, h := range f.Hists {
		if !h.Empty {
			return false
		}
	}

	return true
}

// Seal fills Text from the figure's table and histograms, and sets Empty. A
// figure with nothing counted has no Data as text: there is nothing to
// paste. Every constructor seals its figure; a page that assembles a Figure
// by hand must too.
func (f Figure) Seal() Figure {
	f.Empty = f.Empty || f.chartsEmpty()
	if f.Empty {
		f.Text = ""

		return f
	}

	var tables []Table

	if f.Table != nil {
		tables = append(tables, *f.Table)
	}

	for _, h := range f.Hists {
		tables = append(tables, h.Table())

		if len(h.Markers) > 0 {
			tables = append(tables, h.MarkerTable())
		}
	}

	if len(tables) > 0 {
		f.Text = JoinText(tables...)
	}

	return f
}

// RateRow is one row of a rate figure: a count and, for rates, the
// denominator it is a share of.
type RateRow struct {
	Label string
	Count uint64
	// Of names the denominator ("eligible messages"); empty for a row that
	// is not a rate.
	Of  string
	Den uint64
	// Class is the series class of the bar ("c1".."c6").
	Class string
	// Unavailable marks a count the selection does not provide; it shows
	// "—", draws no bar, and is never read as zero.
	Unavailable bool
}

// RateFigure builds the common figure of the statistics pages: a bar chart
// and a table over the same rows, each rate printed as "42.0% (21/50)" and
// "—" for a zero denominator. The figure is empty only when every available
// row has a zero count and a zero denominator: "0.0% (0/4)" is a result.
// Task pages (tools) reuse it for any list of
// counts with denominators.
func RateFigure(id, title, note string, rows []RateRow) Figure {
	table := Table{Head: []string{"Item", "Count", "Of", "Rate"}}

	var bars []BarInput

	// The table repeats the chart unless a row is left out of the chart.
	inDetails := true

	for _, r := range rows {
		count, rate, of := num(r.Count), dash, r.Of

		switch {
		case r.Unavailable:
			count = dash
		case r.Of != "":
			rate = ratio(r.Count, r.Den)
		}

		if of == "" {
			of = dash
		}

		table.Rows = append(table.Rows, []string{r.Label, count, of, rate})

		if r.Unavailable {
			inDetails = false

			continue
		}

		detail := rate
		if r.Of == "" {
			detail = ""
		}

		var den uint64
		if r.Of != "" {
			den = r.Den
		}

		bars = append(bars, BarInput{Label: r.Label, Count: r.Count, Den: den, Detail: detail, Class: r.Class})
	}

	b := NewBars(bars)

	return Figure{ID: id, Title: title, Note: note, Bars: &b, Table: &table, TableInDetails: inDetails}.Seal()
}

// Tab is one entry of the statistics sub-navigation.
type Tab struct {
	Key, Label, Href string
	Active           bool
	// Scoped tabs carry the scope bar's selection (chat, profile, model) in
	// their link.
	Scoped bool
}

// defaultTabs is the statistics sub-navigation in display order; a page that
// adds a view adds its entry here. The Tools entry points at the tool
// statistics views, which come with their own page.
func defaultTabs() []Tab {
	return []Tab{
		{Key: "overview", Label: "Overview", Href: "/statistics"},
		{Key: "participation", Label: "Participation", Href: "/statistics/participation", Scoped: true},
		{Key: "scores", Label: "Scores", Href: "/statistics/scores", Scoped: true},
		{Key: "latency", Label: "Latency", Href: "/statistics/latency", Scoped: true},
		{Key: "compare", Label: "Compare", Href: "/statistics/compare", Scoped: true},
		{Key: "tools", Label: "Tools", Href: "/statistics/tools"},
		{Key: "llm", Label: "LLM", Href: llmPath},
	}
}

// TabsFor returns the tabs with the active one marked and the scope query
// added to scoped links.
func TabsFor(active string, q Query) []Tab {
	out := defaultTabs()

	for i := range out {
		out[i].Active = out[i].Key == active
		if out[i].Scoped {
			out[i].Href += q.Suffix()
		}
	}

	return out
}

// Link is a plain link on a statistics page (export, reset).
type Link struct{ Label, Href string }

// Page is the data of the generic statistics template.
type Page struct {
	// Key is the active tab.
	Key string
	// Title is the browser title; Heading the question the page answers.
	Title, Heading string
	Tabs           []Tab
	// SubTabs switch a page's variant (compare by profile / model / chat).
	SubTabs []Tab
	// Scope is the scope bar; nil for pages without one.
	Scope *ScopeBar
	// Intro is a sentence under the heading.
	Intro string
	// Notices are warnings about the whole selection (inexact totals,
	// overflow, persistence).
	Notices []string
	// Empty explains a selection without observations; the figures are then
	// left out.
	Empty   string
	Figures []Figure
	// Notes are what the page does not measure and how to read it, printed
	// after the figures (also when the selection is empty).
	Notes []string
	Links []Link
}
