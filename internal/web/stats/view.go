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
	// Table is the figure's visible table, if it has one.
	Table *Table
	// Caveats are notes printed next to the numbers they affect.
	Caveats []string
	// Text is the Data-as-text block: Table and every histogram table.
	Text string
}

// Seal fills Text from the figure's table and histograms. Every constructor
// seals its figure; a page that assembles a Figure by hand must too.
func (f Figure) Seal() Figure {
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
// "—" for a zero denominator. Task pages (tools) reuse it for any list of
// counts with denominators.
func RateFigure(id, title, note string, rows []RateRow) Figure {
	table := Table{Head: []string{"Item", "Count", "Of", "Rate"}}

	var bars []BarInput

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
			continue
		}

		detail := rate
		if r.Of == "" {
			detail = ""
		}

		bars = append(bars, BarInput{Label: r.Label, Count: r.Count, Detail: detail, Class: r.Class})
	}

	b := NewBars(bars)

	return Figure{ID: id, Title: title, Note: note, Bars: &b, Table: &table}.Seal()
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
	Links   []Link
}
