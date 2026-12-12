package stats

import (
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

func generalSnapshot() statistics.GeneralSnapshot {
	return statistics.GeneralSnapshot{
		RunningSince:    fixtureNow.Add(-90 * time.Minute),
		PeriodStartedAt: fixtureNow.Add(-26 * time.Hour),
		GroupRequests:   30, PrivateRequests: 10, InlineQueries: 0,
		Mentions: 12, SummarizeRequests: 3, ChatHistoryResets: 2,
		PromptTokens: 800, CompletionTokens: 200, TotalTokens: 1000, TotalCost: 0.0123, LlmTimeouts: 4,
	}
}

func TestOverviewFromRepresentativeSnapshot(t *testing.T) {
	p := Overview(generalSnapshot(), fixtureNow)

	if p.Heading != "What has the bot been doing since it started?" {
		t.Errorf("heading = %q", p.Heading)
	}

	if !strings.Contains(p.Intro, "2026-03-03 10:00 UTC") || !strings.Contains(p.Intro, "1h30m") {
		t.Errorf("intro = %q, want the period start and the uptime", p.Intro)
	}

	req := figureByID(t, p, "requests")
	if r := rowOf(t, req.Table, "Group chats"); r[1] != "30" || r[3] != "75.0% (30/40)" {
		t.Errorf("group row = %v", r)
	}

	if r := rowOf(t, req.Table, "Inline queries"); r[3] != "0.0% (0/40)" {
		t.Errorf("inline row = %v", r)
	}

	use := figureByID(t, p, "usage")
	if r := rowOf(t, use.Table, "Completion tokens"); r[3] != "20.0% (200/1000)" {
		t.Errorf("completion row = %v", r)
	}

	other := figureByID(t, p, "counters")
	if r := rowOf(t, other.Table, "LLM timeouts"); r[1] != "4" {
		t.Errorf("timeouts row = %v", r)
	}

	if r := rowOf(t, other.Table, "Total cost"); r[1] != "0.0123" {
		t.Errorf("cost row = %v", r)
	}
}

func TestOverviewEmptySnapshotShowsDashes(t *testing.T) {
	p := Overview(statistics.GeneralSnapshot{RunningSince: fixtureNow, PeriodStartedAt: fixtureNow}, fixtureNow)

	req := figureByID(t, p, "requests")
	for _, r := range req.Table.Rows {
		if r[1] != "0" || r[3] != "—" {
			t.Errorf("empty request row = %v, want a count of 0 and no rate", r)
		}
	}

	for _, r := range figureByID(t, p, "usage").Table.Rows {
		if r[3] != "—" && r[2] != "—" {
			t.Errorf("empty usage row = %v", r)
		}
	}
}

func TestOverviewWithNothingCountedHasOnlyEmptyFigures(t *testing.T) {
	p := Overview(statistics.GeneralSnapshot{RunningSince: fixtureNow, PeriodStartedAt: fixtureNow}, fixtureNow)

	if len(p.Figures) == 0 {
		t.Fatal("no figures")
	}

	for _, f := range p.Figures {
		if !f.Empty || f.Text != "" {
			t.Errorf("figure %s: Empty = %v, text %q; want an empty figure without text", f.ID, f.Empty, f.Text)
		}
	}

	// One counter is enough for the counters table to show.
	g := statistics.GeneralSnapshot{RunningSince: fixtureNow, PeriodStartedAt: fixtureNow, LlmTimeouts: 1}
	if f := figureByID(t, Overview(g, fixtureNow), "counters"); f.Empty || f.Text == "" {
		t.Errorf("a counted table is empty: %+v", f)
	}
}
