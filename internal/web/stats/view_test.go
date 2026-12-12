package stats

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

func TestParseQuery(t *testing.T) {
	long := strings.Repeat("x", 129)

	cases := []struct {
		name string
		in   url.Values
		want Query
	}{
		{"empty", url.Values{}, Query{}},
		{"chat", url.Values{"chat": {"-1001"}}, Query{Chat: -1001, ChatSet: true}},
		{"bad chat", url.Values{"chat": {"abc"}}, Query{}},
		{"zero chat", url.Values{"chat": {"0"}}, Query{}},
		{"private chat", url.Values{"chat": {"555"}}, Query{}},
		{"profile", url.Values{"profile": {"talk_low"}}, Query{Profile: "talk_low"}},
		{"unknown profile", url.Values{"profile": {"nope"}}, Query{}},
		{"model", url.Values{"model": {"m-a"}}, Query{Model: "m-a"}},
		{"oversized model", url.Values{"model": {long}}, Query{}},
		{"control char model", url.Values{"model": {"a\nb"}}, Query{}},
	}

	for _, c := range cases {
		if got := ParseQuery(c.in); got != c.want {
			t.Errorf("%s: ParseQuery = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestQuerySuffixAndSelection(t *testing.T) {
	q := Query{Chat: -5, ChatSet: true, Profile: "talk_low", Model: "m a"}

	if got := q.Suffix(); got != "?chat=-5&model=m+a&profile=talk_low" {
		t.Errorf("Suffix = %q", got)
	}

	if (Query{}).Suffix() != "" {
		t.Error("an empty selection has no query string")
	}

	if !q.Scope().ChatSpecified || q.Scope().ChatID != -5 {
		t.Errorf("scope = %+v", q.Scope())
	}

	if f := q.Filters(); f.Profile != "talk_low" || f.DecisionModel != "m a" {
		t.Errorf("filters = %+v", f)
	}

	if !q.Narrowed() || (Query{}).Narrowed() {
		t.Error("Narrowed misreports")
	}
}

func TestTabsForCarriesTheScopeToScopedTabsOnly(t *testing.T) {
	tabs := TabsFor("scores", Query{Profile: "talk_low"})

	for _, tab := range tabs {
		switch tab.Key {
		case "overview", "tools", "llm":
			if tab.Href != "/statistics" && tab.Href != "/statistics/tools" && tab.Href != "/statistics/llm" {
				t.Errorf("overview href = %q", tab.Href)
			}
		case "scores":
			if !tab.Active || tab.Href != "/statistics/scores?profile=talk_low" {
				t.Errorf("scores tab = %+v", tab)
			}
		default:
			if tab.Active || !strings.HasSuffix(tab.Href, "?profile=talk_low") {
				t.Errorf("tab %+v", tab)
			}
		}
	}
}

func TestScopeBarOffersObservedGroupsProfilesAndModels(t *testing.T) {
	snap := fixtureSnapshot(t)
	bar := NewScopeBar(snap, snap, Query{Profile: "talk_low"}, "/statistics/scores", nil)

	var chats []string
	for _, c := range bar.Chats {
		chats = append(chats, c.Value)
	}

	// All, then the two groups; the private chat (a user's ID) is not offered.
	if strings.Join(chats, ",") != ",-200,-100" {
		t.Errorf("chat choices = %v", chats)
	}

	if len(bar.Profiles) != 6 || !bar.Profiles[4].Selected || bar.Profiles[4].Value != "talk_low" {
		t.Errorf("profiles = %+v", bar.Profiles)
	}

	if len(bar.Models) != 3 || bar.Models[1].Value != "m-a" {
		t.Errorf("models = %+v", bar.Models)
	}

	if bar.PeriodStart != "2026-03-04 12:00 UTC" || !bar.Narrowed {
		t.Errorf("period = %q, narrowed = %v", bar.PeriodStart, bar.Narrowed)
	}

	if bar.Label != "All chats, profile Talk (low)" {
		t.Errorf("label = %q", bar.Label)
	}
}

func TestScopeBarNeverPrintsAPrivateChatID(t *testing.T) {
	snap := fixtureSnapshot(t)
	bar := NewScopeBar(snap, snap, Query{Chat: 555, ChatSet: true}, "/statistics/latency", nil)

	if bar.Label != "Private chat" {
		t.Errorf("label = %q", bar.Label)
	}

	for _, c := range bar.Chats {
		if strings.Contains(c.Value+c.Label, "555") {
			t.Errorf("private chat ID leaked into %+v", c)
		}
	}
}

func TestScopeBarKeepsAVanishedSelectedChat(t *testing.T) {
	snap := emptySnapshot()
	bar := NewScopeBar(snap, snap, Query{Chat: -77, ChatSet: true}, "/statistics/latency", map[string]string{"by": "chat"})

	if len(bar.Chats) != 2 || !bar.Chats[1].Selected || bar.Chats[1].Value != "-77" {
		t.Errorf("chats = %+v", bar.Chats)
	}

	if bar.ClearHref != "/statistics/latency?by=chat" {
		t.Errorf("clear href = %q", bar.ClearHref)
	}
}

func TestSnapshotNoticesPersistenceStates(t *testing.T) {
	snap := emptySnapshot()

	for _, s := range []statistics.PersistState{statistics.PersistEnabled, statistics.PersistNotConfigured} {
		snap.Persistence.State = s
		if n := SnapshotNotices(snap); len(n) != 0 {
			t.Errorf("state %s: unexpected notices %v", s, n)
		}
	}

	for _, s := range []statistics.PersistState{statistics.PersistWriteFailing, statistics.PersistDisabledNewerFormat, statistics.PersistDisabledQuarantineFailed} {
		snap.Persistence.State = s
		if n := SnapshotNotices(snap); len(n) != 1 {
			t.Errorf("state %s: notices = %v", s, n)
		}
	}
}

func TestSatSubNeverWraps(t *testing.T) {
	if got := satSub(5, 2, 1); got != 2 {
		t.Errorf("satSub = %d", got)
	}

	if got := satSub(5, 9); got != 0 {
		t.Errorf("satSub = %d, want 0", got)
	}

	if got := satSub(5, 2, 9, 1); got != 0 {
		t.Errorf("satSub = %d, want 0", got)
	}
}

func TestUptimeText(t *testing.T) {
	cases := map[string]string{"30s": "0m", "5m": "5m", "90m": "1h30m", "50h": "2d2h0m", "-1h": "0m"}
	for in, want := range cases {
		d, _ := parseDuration(in)
		if got := uptimeText(d); got != want {
			t.Errorf("uptimeText(%s) = %q, want %q", in, got, want)
		}
	}
}

func parseDuration(s string) (time.Duration, error) { return time.ParseDuration(s) }

func TestTabsIncludeTheToolsView(t *testing.T) {
	var found bool

	for _, tab := range TabsFor("overview", Query{Profile: "talk_low"}) {
		if tab.Key == "tools" {
			found = true

			if tab.Href != "/statistics/tools" {
				t.Errorf("tools href = %q", tab.Href)
			}
		}
	}

	if !found {
		t.Error("no Tools tab")
	}

	// Each call returns its own slice: marking a tab active never leaks.
	TabsFor("scores", Query{})

	for _, tab := range TabsFor("overview", Query{}) {
		if tab.Active != (tab.Key == "overview") {
			t.Errorf("stale active flag: %+v", tab)
		}
	}
}
