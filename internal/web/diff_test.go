package web

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestLineDiff(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want []diffLine
	}{
		{"both empty", "", "", nil},
		{"equal", "a\nb", "a\nb", []diffLine{{' ', "a"}, {' ', "b"}}},
		{"empty before", "", "a\nb", []diffLine{{'+', "a"}, {'+', "b"}}},
		{"empty after", "a\nb", "", []diffLine{{'-', "a"}, {'-', "b"}}},
		{"insert in the middle", "a\nc", "a\nb\nc", []diffLine{{' ', "a"}, {'+', "b"}, {' ', "c"}}},
		{"delete in the middle", "a\nb\nc", "a\nc", []diffLine{{' ', "a"}, {'-', "b"}, {' ', "c"}}},
		{"replace", "a\nb\nc", "a\nB\nc", []diffLine{{' ', "a"}, {'-', "b"}, {'+', "B"}, {' ', "c"}}},
		{"append", "a", "a\nb", []diffLine{{' ', "a"}, {'+', "b"}}},
		{"prepend", "b", "a\nb", []diffLine{{'+', "a"}, {' ', "b"}}},
		{"crlf equals lf", "a\r\nb", "a\nb", []diffLine{{' ', "a"}, {' ', "b"}}},
		{"trailing newline is a line", "a", "a\n", []diffLine{{' ', "a"}, {'+', ""}}},
		{"swap", "a\nb", "b\na", []diffLine{{'-', "a"}, {' ', "b"}, {'+', "a"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := lineDiff(tc.a, tc.b)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("lineDiff(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// Applying the diff to a must give b, and its context and removed lines must
// give back a.
func TestLineDiffReconstructsBothSides(t *testing.T) {
	a := "one\ntwo\nthree\nfour\nfive\nsix"
	b := "one\n2\nthree\nfive\nsix\nseven"

	var gotA, gotB []string

	for _, l := range lineDiff(a, b) {
		if l.Op != '+' {
			gotA = append(gotA, l.Text)
		}

		if l.Op != '-' {
			gotB = append(gotB, l.Text)
		}
	}

	if strings.Join(gotA, "\n") != a || strings.Join(gotB, "\n") != b {
		t.Errorf("sides not reconstructed: a=%q b=%q", gotA, gotB)
	}
}

func TestDiffFitsCapsEachSide(t *testing.T) {
	lines := func(n int) string { return strings.Repeat("x\n", n-1) + "x" }

	if !diffFits(lines(maxDiffLines), lines(maxDiffLines)) {
		t.Errorf("%d lines per side must fit", maxDiffLines)
	}

	if diffFits(lines(maxDiffLines+1), "a") || diffFits("a", lines(maxDiffLines+1)) {
		t.Errorf("more than %d lines on a side must not fit", maxDiffLines)
	}

	if got := lineDiff(lines(maxDiffLines+1), "a"); got != nil {
		t.Errorf("lineDiff beyond the cap = %d lines, want nil", len(got))
	}
}

func TestLineDiffLargeSimilarInputs(t *testing.T) {
	var a, b []string

	for i := 0; i < maxDiffLines; i++ {
		a = append(a, fmt.Sprintf("line %d", i))
		b = append(b, fmt.Sprintf("line %d", i))
	}

	b[1000] = "changed"

	got := lineDiff(strings.Join(a, "\n"), strings.Join(b, "\n"))
	if len(got) != maxDiffLines+1 {
		t.Fatalf("diff length = %d, want %d", len(got), maxDiffLines+1)
	}
}

func TestCollapseDiff(t *testing.T) {
	var lines []diffLine
	for i := 0; i < 20; i++ {
		lines = append(lines, diffLine{' ', fmt.Sprintf("c%d", i)})
	}

	lines[10] = diffLine{'+', "new"}

	rows := collapseDiff(lines, 2)

	var got []string

	for _, r := range rows {
		if r.Skipped > 0 {
			got = append(got, fmt.Sprintf("skip %d", r.Skipped))

			continue
		}

		got = append(got, string(r.Op)+r.Text)
	}

	want := []string{"skip 8", " c8", " c9", "+new", " c11", " c12", "skip 7"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("collapsed = %v, want %v", got, want)
	}
}

func TestCollapseDiffKeepsShortGapsAndAllEqual(t *testing.T) {
	lines := []diffLine{{' ', "a"}, {'-', "b"}, {' ', "c"}, {' ', "d"}, {' ', "e"}, {'+', "f"}}
	if got := collapseDiff(lines, 2); len(got) != len(lines) {
		t.Errorf("a gap that is not longer than the context must stay whole: %v", got)
	}

	if got := collapseDiff([]diffLine{{' ', "a"}, {' ', "b"}}, 3); len(got) != 2 {
		t.Errorf("short unchanged text must stay whole: %v", got)
	}
}
