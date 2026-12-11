package web

import "strings"

// maxDiffLines bounds each side of a diff. The longest-common-subsequence
// table grows with the product of the two sides, so larger inputs are not
// diffed (the page says so).
const maxDiffLines = 2000

// diffLine is one line of a line diff: Op is ' ' for a line both sides have,
// '-' for one only the old side has and '+' for one only the new side has.
type diffLine struct {
	Op   byte
	Text string
}

// diffRow is a line of the rendered diff: either a diffLine or, when Skipped
// is positive, a run of that many unchanged lines left out.
type diffRow struct {
	Op      byte
	Text    string
	Skipped int
}

// splitLines splits text into lines, counting CRLF as LF. An empty text has no
// lines, and a trailing newline leaves a final empty line, so a missing final
// newline shows as a difference.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}

	return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
}

// diffFits reports whether both sides are small enough for lineDiff.
func diffFits(a, b string) bool {
	return strings.Count(a, "\n") < maxDiffLines && strings.Count(b, "\n") < maxDiffLines
}

// lineDiff returns the line-by-line difference that turns a into b, built on
// a longest common subsequence: deletions come before insertions within a
// changed block. It returns nil when a side exceeds maxDiffLines lines (see
// diffFits) and when both sides are empty.
func lineDiff(a, b string) []diffLine {
	if !diffFits(a, b) {
		return nil
	}

	as, bs := splitLines(a), splitLines(b)

	// Lines shared at both ends need no table.
	start := 0
	for start < len(as) && start < len(bs) && as[start] == bs[start] {
		start++
	}

	endA, endB := len(as), len(bs)
	for endA > start && endB > start && as[endA-1] == bs[endB-1] {
		endA--
		endB--
	}

	out := make([]diffLine, 0, len(as)+len(bs))
	for _, l := range as[:start] {
		out = append(out, diffLine{' ', l})
	}

	out = append(out, diffMiddle(as[start:endA], bs[start:endB])...)

	for _, l := range as[endA:] {
		out = append(out, diffLine{' ', l})
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// diffMiddle diffs the part of two sides that has no common prefix or suffix.
func diffMiddle(a, b []string) []diffLine {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		out := make([]diffLine, 0, n+m)
		for _, l := range a {
			out = append(out, diffLine{'-', l})
		}

		for _, l := range b {
			out = append(out, diffLine{'+', l})
		}

		return out
	}

	// lcs[i*(m+1)+j] is the length of the longest common subsequence of a[i:]
	// and b[j:]. Each side has fewer than maxDiffLines lines, so uint16 holds
	// it.
	width := m + 1
	lcs := make([]uint16, (n+1)*width)

	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				lcs[i*width+j] = lcs[(i+1)*width+j+1] + 1
			case lcs[(i+1)*width+j] >= lcs[i*width+j+1]:
				lcs[i*width+j] = lcs[(i+1)*width+j]
			default:
				lcs[i*width+j] = lcs[i*width+j+1]
			}
		}
	}

	out := make([]diffLine, 0, n+m)
	i, j := 0, 0

	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, diffLine{' ', a[i]})
			i++
			j++
		case lcs[(i+1)*width+j] >= lcs[i*width+j+1]:
			out = append(out, diffLine{'-', a[i]})
			i++
		default:
			out = append(out, diffLine{'+', b[j]})
			j++
		}
	}

	for ; i < n; i++ {
		out = append(out, diffLine{'-', a[i]})
	}

	for ; j < m; j++ {
		out = append(out, diffLine{'+', b[j]})
	}

	return out
}

// collapseDiff shortens a diff for display: a run of unchanged lines keeps
// context lines next to each change and is replaced by one skipped row for
// the rest, when that hides at least two lines. A diff without a change is
// returned whole.
func collapseDiff(lines []diffLine, context int) []diffRow {
	changed := false

	for _, l := range lines {
		if l.Op != ' ' {
			changed = true

			break
		}
	}

	rows := make([]diffRow, 0, len(lines))

	for i := 0; i < len(lines); {
		if lines[i].Op != ' ' || !changed {
			rows = append(rows, diffRow{Op: lines[i].Op, Text: lines[i].Text})
			i++

			continue
		}

		end := i
		for end < len(lines) && lines[end].Op == ' ' {
			end++
		}

		// Context is kept after a change (not at the start) and before one
		// (not at the end).
		head, tail := context, context
		if i == 0 {
			head = 0
		}

		if end == len(lines) {
			tail = 0
		}

		run := lines[i:end]
		if skipped := len(run) - head - tail; skipped >= 2 {
			for _, l := range run[:head] {
				rows = append(rows, diffRow{Op: ' ', Text: l.Text})
			}

			rows = append(rows, diffRow{Skipped: skipped})

			for _, l := range run[len(run)-tail:] {
				rows = append(rows, diffRow{Op: ' ', Text: l.Text})
			}
		} else {
			for _, l := range run {
				rows = append(rows, diffRow{Op: ' ', Text: l.Text})
			}
		}

		i = end
	}

	return rows
}
