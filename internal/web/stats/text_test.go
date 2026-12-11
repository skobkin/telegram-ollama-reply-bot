package stats

import (
	"strings"
	"testing"
)

func TestRatio(t *testing.T) {
	cases := []struct {
		n, d uint64
		want string
	}{
		{0, 0, "—"},
		{5, 0, "—"},
		{21, 50, "42.0% (21/50)"},
		{0, 7, "0.0% (0/7)"},
		{1, 3, "33.3% (1/3)"},
		{7, 7, "100.0% (7/7)"},
	}
	for _, c := range cases {
		if got := ratio(c.n, c.d); got != c.want {
			t.Errorf("ratio(%d,%d) = %q, want %q", c.n, c.d, got, c.want)
		}
	}
}

func TestTableTextAlignsColumns(t *testing.T) {
	tb := Table{
		Caption: "Requests",
		Head:    []string{"Kind", "Count", "Share"},
		Rows: [][]string{
			{"Group", "12", "60.0% (12/20)"},
			{"Private chats", "8", "—"},
		},
	}

	got := tb.Text()
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")

	if lines[0] != "Requests" {
		t.Fatalf("first line = %q, want the caption", lines[0])
	}

	// Header and rows share column starts: the numeric columns are right
	// aligned, so every row ends at the same column.
	width := len([]rune(lines[1]))
	for _, l := range lines[1:] {
		if strings.HasSuffix(l, " ") {
			t.Errorf("trailing space in %q", l)
		}

		if w := len([]rune(l)); w != width {
			t.Errorf("line %q has width %d, want %d", l, w, width)
		}
	}

	if !strings.Contains(got, "Group"+strings.Repeat(" ", 13)+"12  60.0% (12/20)") {
		t.Errorf("rows not aligned:\n%s", got)
	}
}

func TestTableTextEmptyRows(t *testing.T) {
	tb := Table{Head: []string{"A", "B"}}
	if got := tb.Text(); !strings.Contains(got, "A") {
		t.Errorf("head missing: %q", got)
	}
}

func TestJoinText(t *testing.T) {
	a := Table{Caption: "One", Head: []string{"X"}, Rows: [][]string{{"1"}}}
	b := Table{Caption: "Two", Head: []string{"X"}, Rows: [][]string{{"2"}}}

	got := JoinText(a, b)
	if !strings.Contains(got, "One\n") || !strings.Contains(got, "\n\nTwo\n") {
		t.Errorf("tables not separated by a blank line:\n%s", got)
	}
}

func TestHumanMs(t *testing.T) {
	cases := map[float64]string{0: "0ms", 100: "100ms", 999: "999ms", 1000: "1s", 2500: "2.5s", 60000: "60s", 120000: "120s",
		// An interpolated percentile carries float noise that must not be printed.
		205.00000000000003: "205ms", 74.96: "75ms", 1234.5678: "1.23s", 0.04: "0ms", 999.96: "1s"}
	for in, want := range cases {
		if got := humanMs(in); got != want {
			t.Errorf("humanMs(%v) = %q, want %q", in, got, want)
		}
	}
}
