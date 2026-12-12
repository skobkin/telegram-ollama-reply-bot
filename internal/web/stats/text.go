// Package stats builds the view models of the web admin's statistics pages
// from statistics snapshots: tables, charts as plain geometry (the templates
// draw them as inline SVG), and the "Data as text" block that carries the
// same numbers as aligned plain text. It never touches chat content, and it
// does not depend on the Telegram front-ends.
package stats

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// dash is shown wherever a value does not exist: a rate without a
// denominator, a percentile of an empty histogram, a section the filters
// omit. It is never replaced by 0 or 0%.
const dash = "—"

// ratio renders "n of d" as a percentage with both numbers, "42.0% (21/50)".
// A zero denominator has no rate: it renders "—", never 0% or NaN.
func ratio(n, d uint64) string {
	if d == 0 {
		return dash
	}

	return fmt.Sprintf("%.1f%% (%d/%d)", float64(n)/float64(d)*100, n, d)
}

// num renders a counter as a plain decimal.
func num(n uint64) string { return strconv.FormatUint(n, 10) }

// humanMs renders a millisecond value compactly ("250ms", "2.5s"). Values
// come from histogram interpolation, so they are rounded: whole milliseconds
// below a second (the bins are wider than that), hundredths of a second above.
func humanMs(ms float64) string {
	if ms >= 999.5 {
		return strconv.FormatFloat(math.Round(ms/10)/100, 'f', -1, 64) + "s"
	}

	return strconv.FormatFloat(math.Round(ms), 'f', -1, 64) + "ms"
}

// Table is a rendered table. The first column is a label, every other
// column a number or rate; the HTML table and the Data-as-text block are
// both produced from the same cells, so they cannot drift apart.
type Table struct {
	Caption string
	Head    []string
	Rows    [][]string
	// Note is printed under the table (not part of the text block).
	Note string
	// Sorts, parallel to Head, make a header a sort link; RowLinks, parallel
	// to Rows, make a row's first cell a link. Both are optional and appear
	// in the HTML table only: the text block carries the cells.
	Sorts    []SortLink
	RowLinks []string
	// Folded are rows with nothing to show (a tool that was never used): the
	// page lists them collapsed under the table, under the summary
	// FoldedTitle, as a name, its link and its last cell. They have the same
	// columns as Rows, and the text block prints them after Rows, so no
	// row is lost from it. FoldedLinks is parallel to Folded.
	Folded      [][]string
	FoldedLinks []string
	FoldedTitle string
}

// denseRows is the length from which a table gets the tighter row padding.
const denseRows = 12

// Dense reports whether the table is long enough for compact rows.
func (t Table) Dense() bool { return len(t.Rows)+len(t.Folded) > denseRows }

// FirstHead and LastHead are the first and the last column header: the names
// of the two columns a folded row shows (its label and its last cell).
func (t Table) FirstHead() string {
	if len(t.Head) == 0 {
		return ""
	}

	return t.Head[0]
}

// LastHead is the header of the last column (see FirstHead).
func (t Table) LastHead() string {
	if len(t.Head) == 0 {
		return ""
	}

	return t.Head[len(t.Head)-1]
}

// FoldedItem is one collapsed row: its label, the link of the label ("" for
// none) and the row's last cell.
type FoldedItem struct{ Label, Href, Note string }

// FoldedItems returns the collapsed rows as the page lists them.
func (t Table) FoldedItems() []FoldedItem {
	items := make([]FoldedItem, 0, len(t.Folded))

	for i, r := range t.Folded {
		if len(r) == 0 {
			continue
		}

		item := FoldedItem{Label: r[0]}
		if len(r) > 1 {
			item.Note = r[len(r)-1]
		}

		if i < len(t.FoldedLinks) {
			item.Href = t.FoldedLinks[i]
		}

		items = append(items, item)
	}

	return items
}

// SortLink is the sorting state of one column header: Href is empty for a
// column that cannot be sorted, Dir is "ascending" or "descending" for the
// column the table is sorted by and empty otherwise.
type SortLink struct{ Href, Dir string }

// SortAt returns the sorting state of column i (none when out of range).
func (t Table) SortAt(i int) SortLink {
	if i < 0 || i >= len(t.Sorts) {
		return SortLink{}
	}

	return t.Sorts[i]
}

// LinkAt returns the link of row i's first cell ("" for none).
func (t Table) LinkAt(i int) string {
	if i < 0 || i >= len(t.RowLinks) {
		return ""
	}

	return t.RowLinks[i]
}

// Text renders the table as aligned plain text for pasting into a note or
// to an agent: the caption, a header line and one line per row, the label
// column left-aligned and the others right-aligned.
func (t Table) Text() string {
	rows := append(append([][]string(nil), t.Rows...), t.Folded...)

	cols := len(t.Head)
	for _, r := range rows {
		cols = max(cols, len(r))
	}

	widths := make([]int, cols)

	measure := func(cells []string) {
		for i, c := range cells {
			widths[i] = max(widths[i], utf8.RuneCountInString(c))
		}
	}

	measure(t.Head)

	for _, r := range rows {
		measure(r)
	}

	var b strings.Builder

	if t.Caption != "" {
		b.WriteString(t.Caption)
		b.WriteByte('\n')
	}

	line := func(cells []string) {
		var l strings.Builder

		for i := range cols {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}

			pad := strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell))
			if i > 0 {
				l.WriteString("  ")
				l.WriteString(pad)
				l.WriteString(cell)

				continue
			}

			l.WriteString(cell)
			l.WriteString(pad)
		}

		b.WriteString(strings.TrimRight(l.String(), " "))
		b.WriteByte('\n')
	}

	line(t.Head)

	for _, r := range rows {
		line(r)
	}

	return b.String()
}

// JoinText joins the text of several tables, separated by a blank line.
func JoinText(tables ...Table) string {
	parts := make([]string, 0, len(tables))
	for _, t := range tables {
		parts = append(parts, strings.TrimRight(t.Text(), "\n"))
	}

	return strings.Join(parts, "\n\n") + "\n"
}
