package stats

import (
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/statistics"
)

func TestCompareByProfileIsOneTable(t *testing.T) {
	p := Compare(fixtureSnapshot(t), Query{}, ByProfile)

	if len(p.Figures) != 1 {
		t.Fatalf("one table answers the question, got figures %v", figureIDs(p))
	}

	f := p.Figures[0]
	if f.Table == nil || f.Stacked == nil || len(f.Table.Rows) != 2 {
		t.Fatalf("figure = %+v", f)
	}

	talk := rowOf(t, f.Table, "Talk (low)")
	high := rowOf(t, f.Table, "Reactions (high)")

	// Head: label, Decisions, Ignore, React, Reply, No verdict, Turns, Reactions applied, Text replies sent, Turns with effect, Turns failed.
	wantTalk := []string{"Talk (low)", "11", "45.5% (5/11)", "36.4% (4/11)", "18.2% (2/11)", "0.0% (0/11)", "6", "66.7% (4/6)", "16.7% (1/6)", "83.3% (5/6)", "16.7% (1/6)"}
	wantHigh := []string{"Reactions (high)", "5", "40.0% (2/5)", "40.0% (2/5)", "0.0% (0/5)", "20.0% (1/5)", "2", "50.0% (1/2)", "0.0% (0/2)", "50.0% (1/2)", "0.0% (0/2)"}

	if strings.Join(talk, "|") != strings.Join(wantTalk, "|") {
		t.Errorf("talk row = %v\nwant       %v", talk, wantTalk)
	}

	if strings.Join(high, "|") != strings.Join(wantHigh, "|") {
		t.Errorf("high row = %v\nwant       %v", high, wantHigh)
	}

	// The chart splits each row's decisions into the same counts.
	seg := f.Stacked.Rows[1] // talk_low sorts after reactions_high
	if seg.Label != "Talk (low)" || seg.Total != 11 || seg.Segments[0].Count != 5 {
		t.Errorf("stacked row = %+v", seg)
	}

	if len(p.SubTabs) != 3 {
		t.Errorf("sub tabs = %v", p.SubTabs)
	}
}

func TestCompareByModelAndChat(t *testing.T) {
	model := Compare(fixtureSnapshot(t), Query{}, ByModel).Figures[0]
	if r := rowOf(t, model.Table, "m-a"); r[1] != "11" {
		t.Errorf("m-a decisions = %q", r[1])
	}

	chat := Compare(fixtureSnapshot(t), Query{}, ByChat).Figures[0]
	if r := rowOf(t, chat.Table, "Chat -100"); r[1] != "10" || r[6] != "5" {
		t.Errorf("chat -100 row = %v", r)
	}

	// A private chat is never named by its ID (it is the user's ID).
	if r := rowOf(t, chat.Table, "Private chat 1"); r[1] != "1" {
		t.Errorf("private chat row = %v", r)
	}

	for _, r := range chat.Table.Rows {
		if strings.Contains(strings.Join(r, " "), "555") {
			t.Errorf("a private chat ID leaked into %v", r)
		}
	}

	if strings.Contains(chat.Text, "555") {
		t.Errorf("a private chat ID leaked into the text block:\n%s", chat.Text)
	}
}

func TestCompareOverflowRowsAreMarked(t *testing.T) {
	snap := fixtureSnapshot(t)
	snap.Decision.Buckets = append(snap.Decision.Buckets, statistics.DecisionBucket{
		ChatOverflow: true, Profile: "talk_low", Counters: statistics.InteractionOutcomeTotals{SelectedReact: 2},
	})

	f := Compare(snap, Query{}, ByChat).Figures[0]
	if r := rowOf(t, f.Table, "Other chats (overflow)"); r[1] != "2" {
		t.Errorf("overflow row = %v", r)
	}

	if len(f.Caveats) != 1 || !strings.Contains(f.Caveats[0], "overflow row") {
		t.Errorf("caveats = %v, want a note next to the overflow row", f.Caveats)
	}
}

func TestCompareEmptySnapshot(t *testing.T) {
	p := Compare(emptySnapshot(), Query{}, ByProfile)
	if p.Empty == "" || len(p.Figures) != 0 {
		t.Errorf("empty snapshot: %q, %d figures", p.Empty, len(p.Figures))
	}
}

func TestParseCompareBy(t *testing.T) {
	cases := map[string]CompareBy{"": ByProfile, "profile": ByProfile, "model": ByModel, "chat": ByChat, "bogus": ByProfile}
	for in, want := range cases {
		if got := ParseCompareBy(in); got != want {
			t.Errorf("ParseCompareBy(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCompareChartSegmentsAreTheTablesNumerators(t *testing.T) {
	f := Compare(fixtureSnapshot(t), Query{}, ByProfile).Figures[0]

	for i, row := range f.Stacked.Rows {
		cells := f.Table.Rows[i]
		if row.Label != cells[0] {
			t.Fatalf("row %d: chart %q, table %q", i, row.Label, cells[0])
		}

		// Ignore, React, Reply and No verdict sit in table columns 2 to 5.
		for j, seg := range row.Segments {
			if !strings.HasPrefix(cells[2+j], ratio(seg.Count, row.Total)) {
				t.Errorf("%s / %s: chart %d of %d, table says %q", row.Label, seg.Label, seg.Count, row.Total, cells[2+j])
			}
		}
	}
}
