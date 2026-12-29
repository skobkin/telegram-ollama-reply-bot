package stats

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

// llmFixture records a hand-countable LLM history:
//
//	chat   explicit  m1: 3 ok (usage 100/20, 300/40, none), 1 timeout (60 s)
//	chat   proactive m1: 1 failed
//	tool_turn explicit m2: 2 ok, no usage
//	summary none m2: 1 canceled
//	router proactive m3: 2 ok, no tokens
//	(no image requests at all)
func llmFixture() statistics.LLMSnapshot {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})

	obs := func(kind statistics.LLMKind, origin statistics.LLMOrigin, model string, outcome statistics.LLMOutcome, d time.Duration, usage ...int64) {
		o := statistics.LLMObservation{Kind: kind, Origin: origin, Model: model, Outcome: outcome, Duration: d}
		if len(usage) == 2 {
			o.HasUsage, o.PromptTokens, o.CompletionTokens = true, usage[0], usage[1]
		}

		c.ObserveLLM(o)
	}

	obs(statistics.LLMKindChat, statistics.LLMOriginExplicit, "m1", statistics.LLMOutcomeOK, 800*time.Millisecond, 100, 20)
	obs(statistics.LLMKindChat, statistics.LLMOriginExplicit, "m1", statistics.LLMOutcomeOK, 3*time.Second, 300, 40)
	obs(statistics.LLMKindChat, statistics.LLMOriginExplicit, "m1", statistics.LLMOutcomeOK, time.Second)
	obs(statistics.LLMKindChat, statistics.LLMOriginExplicit, "m1", statistics.LLMOutcomeTimeout, 60*time.Second)
	obs(statistics.LLMKindChat, statistics.LLMOriginProactive, "m1", statistics.LLMOutcomeFailed, 50*time.Millisecond)
	obs(statistics.LLMKindToolTurn, statistics.LLMOriginExplicit, "m2", statistics.LLMOutcomeOK, 2*time.Second)
	obs(statistics.LLMKindToolTurn, statistics.LLMOriginExplicit, "m2", statistics.LLMOutcomeOK, 2*time.Second)
	obs(statistics.LLMKindSummary, statistics.LLMOriginNone, "m2", statistics.LLMOutcomeCanceled, 200*time.Millisecond)
	obs(statistics.LLMKindRouter, statistics.LLMOriginProactive, "m3", statistics.LLMOutcomeOK, 15*time.Second)
	obs(statistics.LLMKindRouter, statistics.LLMOriginProactive, "m3", statistics.LLMOutcomeOK, 15*time.Second)

	return c.LLMSnapshot(statistics.LLMFilter{})
}

func TestLLMPageFigures(t *testing.T) {
	p := LLM(llmFixture(), LLMQuery{})

	if p.Heading != "How fast and reliable are the model requests?" || p.Key != "llm" {
		t.Fatalf("page = %q / %q", p.Key, p.Heading)
	}

	for _, id := range []string{"outcomes", "latency", "tokens", "models"} {
		if figureByID(t, p, id).Empty {
			t.Errorf("figure %s is empty", id)
		}
	}

	out := figureByID(t, p, "outcomes")

	chat := rowOf(t, out.Table, "Chat")
	// 3 ok, 1 timeout, 0 canceled, 1 failed of 5; the four outcomes add up.
	for i, want := range []string{"5", "60.0% (3/5)", "20.0% (1/5)", "0.0% (0/5)", "20.0% (1/5)"} {
		if chat[i+1] != want {
			t.Errorf("chat outcomes[%d] = %q, want %q (row %v)", i, chat[i+1], want, chat)
		}
	}

	if sum := rowOf(t, out.Table, "Summary"); sum[4] != "100.0% (1/1)" {
		t.Errorf("summary canceled = %q, want the canceled share shown", sum[4])
	}

	// A kind without any request has nothing to divide by.
	img := rowOf(t, out.Table, "Image")
	for i, c := range img[1:] {
		want := "—"
		if i == 0 {
			want = "0"
		}

		if c != want {
			t.Errorf("image row cell %d = %q, want %q (%v)", i, c, want, img)
		}
	}

	if out.Stacked == nil || len(out.Stacked.Legend) != 4 {
		t.Fatalf("stacked outcomes = %+v", out.Stacked)
	}

	if !strings.Contains(out.Text, "60.0% (3/5)") || !strings.Contains(out.Text, "100.0% (1/1)") {
		t.Errorf("the text block lacks the table's numbers:\n%s", out.Text)
	}
}

func TestLLMPageLatencyIsLabelledAndApproximated(t *testing.T) {
	p := LLM(llmFixture(), LLMQuery{})
	lat := figureByID(t, p, "latency")

	if !strings.Contains(lat.Note, "including timeouts, failures and cancellations") {
		t.Errorf("latency note = %q", lat.Note)
	}

	// One histogram per kind with traffic, each with its request count.
	totals := map[string]uint64{}
	for _, h := range lat.Hists {
		totals[h.Title] = h.Total
	}

	if len(lat.Hists) != 4 || totals["Chat"] != 5 || totals["Tool turn"] != 2 || totals["Summary"] != 1 || totals["Router"] != 2 {
		t.Errorf("histograms = %v", totals)
	}

	if r := rowOf(t, lat.Table, "Chat"); r[1] != "5" || !strings.HasPrefix(r[2], "≈") {
		t.Errorf("chat latency row = %v", r)
	}

	// The 60 s timeout falls in the 30–60 s bin, the router in 10–30 s.
	if r := rowOf(t, lat.Table, "Router"); !strings.HasPrefix(r[2], "≈") {
		t.Errorf("router p50 = %q", r[2])
	}

	// A kind without requests has no histogram and dashes in the table.
	if r := rowOf(t, lat.Table, "Image"); r[1] != "0" || r[2] != "—" || r[3] != "—" || r[4] != "—" {
		t.Errorf("image latency row = %v", r)
	}

	for _, want := range []string{"Chat (N=5)", "p99", "Image"} {
		if !strings.Contains(lat.Text, want) {
			t.Errorf("latency text lacks %q:\n%s", want, lat.Text)
		}
	}
}

func TestLLMPageTokensCountOnlyRequestsThatReportedUsage(t *testing.T) {
	tok := figureByID(t, LLM(llmFixture(), LLMQuery{}), "tokens")

	// Two of the five chat requests reported usage: 400/2 and 60/2.
	r := rowOf(t, tok.Table, "Chat")
	if r[2] != "40.0% (2/5)" || r[3] != "200" || r[4] != "30" {
		t.Errorf("chat tokens row = %v", r)
	}

	// No usage reported: no average, never a zero.
	for _, kind := range []string{"Tool turn", "Router", "Image"} {
		if r := rowOf(t, tok.Table, kind); r[3] != "—" || r[4] != "—" {
			t.Errorf("%s tokens row = %v, want dashes", kind, r)
		}
	}

	if tok.Bars == nil || len(tok.Bars.Rows) != 2 {
		t.Fatalf("token bars = %+v", tok.Bars)
	}

	if b := tok.Bars.Rows[0]; b.Label != "Chat, prompt" || b.Value != "200" || !strings.Contains(b.Detail, "2 requests with usage") {
		t.Errorf("first token bar = %+v", b)
	}

	if !strings.Contains(tok.Text, "40.0% (2/5)") {
		t.Errorf("tokens text lacks the usage share:\n%s", tok.Text)
	}
}

func TestLLMPageNoUsageAnywhereKeepsTheTableAndSaysSo(t *testing.T) {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	c.ObserveLLM(statistics.LLMObservation{Kind: statistics.LLMKindRouter, Origin: statistics.LLMOriginProactive, Model: "m", Outcome: statistics.LLMOutcomeOK})

	tok := figureByID(t, LLM(c.LLMSnapshot(statistics.LLMFilter{}), LLMQuery{}), "tokens")
	if tok.Bars != nil || tok.Empty || len(tok.Caveats) != 1 {
		t.Errorf("no-usage tokens figure: bars=%v empty=%v caveats=%v", tok.Bars, tok.Empty, tok.Caveats)
	}

	if r := rowOf(t, tok.Table, "Router"); r[2] != "0.0% (0/1)" || r[3] != "—" {
		t.Errorf("router tokens row = %v", r)
	}
}

func TestLLMPageModelsTableHasOneRowPerKindAndModel(t *testing.T) {
	models := figureByID(t, LLM(llmFixture(), LLMQuery{}), "models")

	// chat/m1 merges the explicit (4) and the proactive (1) rows.
	r := rowOf(t, models.Table, "Chat · m1")
	want := []string{"5", "60.0% (3/5)", "20.0% (1/5)", "0.0% (0/5)", "20.0% (1/5)"}

	for i, w := range want {
		if r[i+1] != w {
			t.Errorf("chat·m1 cell %d = %q, want %q (%v)", i+1, r[i+1], w, r)
		}
	}

	if len(models.Table.Rows) != 4 {
		t.Errorf("model rows = %d, want chat·m1, tool turn·m2, summary·m2, router·m3", len(models.Table.Rows))
	}

	if models.Table.Head[6] != "p50" || models.Table.Head[7] != "p90" {
		t.Errorf("head = %v", models.Table.Head)
	}
}

func TestLLMPageEmptyStates(t *testing.T) {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	empty := c.LLMSnapshot(statistics.LLMFilter{})

	p := LLM(empty, LLMQuery{})
	if !strings.Contains(p.Empty, "No model requests in this period yet") || len(p.Figures) != 0 {
		t.Errorf("empty page: %q, %d figures", p.Empty, len(p.Figures))
	}

	// The notes about what is not measured are there even without data.
	if len(p.Notes) == 0 {
		t.Error("the empty page has no notes")
	}

	p = LLM(empty, LLMQuery{Kind: statistics.LLMKindImage})
	if !strings.Contains(p.Empty, "No requests match this selection") {
		t.Errorf("narrowed empty = %q", p.Empty)
	}
}

func TestLLMPageNotesSayWhatIsNotMeasured(t *testing.T) {
	notes := strings.Join(LLM(llmFixture(), LLMQuery{}).Notes, "\n")

	for _, want := range []string{
		"Load and residency time", "MiniMax image recognizer bypasses the LLM service",
		"carry the origin of the turn that asked", "no choices counts as failed", "no chat selection",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
}

func TestLLMPageNoticesFollowTheSnapshot(t *testing.T) {
	snap := llmFixture()
	if n := llmNotices(snap); len(n) != 0 {
		t.Errorf("clean snapshot has notices: %v", n)
	}

	snap.ModelAttributionComplete = false
	snap.OversizedIDFolds = 1
	snap.Persistence.State = statistics.PersistWriteFailing

	if n := llmNotices(snap); len(n) != 3 {
		t.Errorf("notices = %v", n)
	}

	if f := figureByID(t, LLM(snap, LLMQuery{}), "models"); len(f.Caveats) != 1 {
		t.Errorf("overflow caveat missing: %v", f.Caveats)
	}
}

func TestParseLLMQueryIgnoresMalformedValues(t *testing.T) {
	cases := map[string]LLMQuery{
		"kind=chat&origin=proactive":          {Kind: statistics.LLMKindChat, Origin: statistics.LLMOriginProactive},
		"kind=tool_turn":                      {Kind: statistics.LLMKindToolTurn},
		"origin=none":                         {Origin: statistics.LLMOriginNone},
		"kind=bogus&origin=%00":               {},
		"kind=CHAT&origin=Explicit":           {},
		"kind=chat&kind=image":                {Kind: statistics.LLMKindChat},
		"kind=" + strings.Repeat("a", 5000):   {},
		"chat=-100&profile=talk_low&model=m1": {},
	}

	for raw, want := range cases {
		v, err := url.ParseQuery(raw)
		if err != nil {
			t.Fatal(err)
		}

		if got := ParseLLMQuery(v); got != want {
			t.Errorf("%q -> %+v, want %+v", raw, got, want)
		}
	}
}

func TestLLMQuerySuffixAndScopeBar(t *testing.T) {
	if s := (LLMQuery{}).Suffix(); s != "" {
		t.Errorf("empty suffix = %q", s)
	}

	q := LLMQuery{Kind: statistics.LLMKindToolTurn, Origin: statistics.LLMOriginExplicit}
	if s := q.Suffix(); s != "?kind=tool_turn&origin=explicit" {
		t.Errorf("suffix = %q", s)
	}

	bar := LLM(llmFixture(), q).Scope

	if len(bar.Chats) != 0 || len(bar.Profiles) != 0 || len(bar.Models) != 0 {
		t.Errorf("the LLM bar must have no chat, profile or decision-model select: %+v", bar)
	}

	if len(bar.Kinds) != 6 || len(bar.Origins) != 5 || !bar.Narrowed || bar.Label != "kind Tool turn, origin Explicit" {
		t.Errorf("bar = %+v", bar)
	}

	selected := 0

	for _, c := range append(append([]Choice(nil), bar.Kinds...), bar.Origins...) {
		if c.Selected {
			selected++
		}
	}

	if selected != 2 {
		t.Errorf("selected choices = %d, want kind and origin", selected)
	}

	if all := LLM(llmFixture(), LLMQuery{}).Scope; all.Narrowed || all.Label != "All requests" || all.ClearHref != "/statistics/llm" {
		t.Errorf("unfiltered bar = %+v", all)
	}
}

func TestLLMKindFilterShowsThatKindOnly(t *testing.T) {
	snap := llmFixture()
	rows := llmKindRows(snap, LLMQuery{Kind: statistics.LLMKindSummary})

	if len(rows) != 1 || rows[0].Kind != "summary" || rows[0].Requests != 1 {
		t.Errorf("rows = %+v", rows)
	}
}

func TestLLMTabIsAfterTools(t *testing.T) {
	tabs := TabsFor("llm", Query{Profile: "talk_low"})
	last := tabs[len(tabs)-1]

	if last.Key != "llm" || last.Label != "LLM" || last.Href != "/statistics/llm" || !last.Active || last.Scoped {
		t.Errorf("last tab = %+v", last)
	}

	if tabs[len(tabs)-2].Key != "tools" {
		t.Errorf("the tab before LLM is %q", tabs[len(tabs)-2].Key)
	}
}

// An average that falls on .5 must read the same in the bar, the table, the
// models table and the Data as text.
func TestLLMTokenAveragesRoundTheSameEverywhere(t *testing.T) {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})

	for _, tokens := range [][2]int64{{100, 10}, {101, 11}} { // averages 100.5 and 10.5
		c.ObserveLLM(statistics.LLMObservation{
			Kind: statistics.LLMKindChat, Origin: statistics.LLMOriginExplicit, Model: "m", Outcome: statistics.LLMOutcomeOK,
			HasUsage: true, PromptTokens: tokens[0], CompletionTokens: tokens[1],
		})
	}

	p := LLM(c.LLMSnapshot(statistics.LLMFilter{}), LLMQuery{})
	tok := figureByID(t, p, "tokens")

	row := rowOf(t, tok.Table, "Chat")
	if row[3] != "101" || row[4] != "11" {
		t.Fatalf("token table row = %v, want 101 and 11", row)
	}

	if tok.Bars == nil || tok.Bars.Rows[0].Value != row[3] || tok.Bars.Rows[1].Value != row[4] {
		t.Errorf("bar values %+v differ from the table cells %v", tok.Bars, row)
	}

	line := ""

	for _, l := range strings.Split(tok.Text, "\n") {
		if strings.HasPrefix(l, "Chat ") {
			line = l
		}
	}

	// The last column, the cached share, is "—": nothing reported it.
	if f := strings.Fields(line); len(f) < 3 || f[len(f)-3] != row[3] || f[len(f)-2] != row[4] || f[len(f)-1] != "—" {
		t.Errorf("Data as text line %q differs from the table cells %v", line, row)
	}

	models := rowOf(t, figureByID(t, p, "models").Table, "Chat · m")
	if models[8] != row[3] || models[9] != row[4] {
		t.Errorf("models table %v differs from the tokens table %v", models, row)
	}
}

// "—" is "not reported", 0.0% is a reported zero; the denominator is the
// prompt tokens of the reporting requests only (#260).
func TestLLMPageCachedPromptColumn(t *testing.T) {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	obs := func(kind statistics.LLMKind, reported bool, cached int64) {
		c.ObserveLLM(statistics.LLMObservation{
			Kind: kind, Origin: statistics.LLMOriginExplicit, Model: "m", Outcome: statistics.LLMOutcomeOK,
			HasUsage: true, PromptTokens: 200, CompletionTokens: 10,
			HasCachedPromptTokens: reported, CachedPromptTokens: cached,
		})
	}
	obs(statistics.LLMKindChat, true, 150)
	obs(statistics.LLMKindChat, false, 0)
	obs(statistics.LLMKindToolTurn, true, 0)
	obs(statistics.LLMKindSummary, false, 0)

	p := LLM(c.LLMSnapshot(statistics.LLMFilter{}), LLMQuery{})

	for id, labels := range map[string][3]string{
		"tokens": {"Chat", "Tool turn", "Summary"},
		"models": {"Chat · m", "Tool turn · m", "Summary · m"},
	} {
		fig := figureByID(t, p, id)

		last := len(fig.Table.Head) - 1
		if fig.Table.Head[last] != "Cached prompt" {
			t.Fatalf("%s head = %v", id, fig.Table.Head)
		}

		for i, want := range []string{"75.0% (150/200)", "0.0% (0/200)", "—"} {
			if row := rowOf(t, fig.Table, labels[i]); len(row) != last+1 || row[last] != want {
				t.Errorf("%s %s = %v, want last cell %q", id, labels[i], row, want)
			}
		}

		if !strings.Contains(fig.Table.Note, "prompt tokens of the requests that reported") {
			t.Errorf("%s note does not name the denominator: %q", id, fig.Table.Note)
		}

		if !strings.Contains(fig.Text, "Cached prompt") || !strings.Contains(fig.Text, "75.0% (150/200)") {
			t.Errorf("%s text block:\n%s", id, fig.Text)
		}
	}
}
