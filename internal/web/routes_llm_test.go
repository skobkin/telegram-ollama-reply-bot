package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

const llmHeading = "How fast and reliable are the model requests?"

// seedLLM records a small, hand-countable history: five chat requests (three
// ok, one timeout, one failed), a canceled summary and two router decisions.
func seedLLM(c *statistics.Collector) {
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
	obs(statistics.LLMKindSummary, statistics.LLMOriginNone, "m2", statistics.LLMOutcomeCanceled, 200*time.Millisecond)
	obs(statistics.LLMKindRouter, statistics.LLMOriginProactive, "m3", statistics.LLMOutcomeOK, 15*time.Second)
	obs(statistics.LLMKindRouter, statistics.LLMOriginProactive, "m3", statistics.LLMOutcomeOK, 15*time.Second)
}

func seedStatsAndLLM(c *statistics.Collector) {
	seedStats(c)
	seedLLM(c)
}

func TestLLMViewRendersFromARepresentativeAndAnEmptyCollector(t *testing.T) {
	for _, withData := range []bool{true, false} {
		var seed func(*statistics.Collector)
		if withData {
			seed = seedLLM
		}

		h, _ := newStatsHarness(t, nil, seed)
		session := h.signIn()

		rec := h.get("/statistics/llm", withCookies(session))
		if rec.Code != http.StatusOK {
			t.Fatalf("data=%v GET = %d", withData, rec.Code)
		}

		body := rec.Body.String()

		if !strings.Contains(body, "<h1>"+html.EscapeString(llmHeading)+"</h1>") {
			t.Errorf("data=%v: heading missing", withData)
		}

		if !strings.Contains(body, `aria-current="page">LLM</a>`) || !strings.Contains(body, `aria-current="page">Statistics</a>`) {
			t.Errorf("data=%v: the LLM tab and the Statistics nav entry must be active", withData)
		}

		if strings.Contains(body, "NaN") || strings.Contains(body, "Inf%") || strings.Contains(body, ` style="`) || strings.Contains(body, "<script>") {
			t.Errorf("data=%v: not-a-number, inline style or script in the page", withData)
		}

		// What the page does not measure is told with or without data.
		for _, want := range []string{"Load and residency time", "MiniMax image recognizer"} {
			if !strings.Contains(body, want) {
				t.Errorf("data=%v: the notes lack %q", withData, want)
			}
		}

		if withData {
			for _, id := range []string{"outcomes", "latency", "tokens", "models"} {
				if !strings.Contains(figureHTML(t, body, id), "Data as text") {
					t.Errorf("figure %s has no Data as text", id)
				}
			}
		} else if !strings.Contains(body, "No model requests in this period yet") || strings.Contains(body, `class="card figure"`) {
			t.Error("an empty dataset must show the empty state and no figures")
		}
	}
}

func TestLLMViewCountsAndRatesCarryTheirDenominators(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedLLM)
	session := h.signIn()

	body := h.get("/statistics/llm", withCookies(session)).Body.String()
	fig := figureHTML(t, body, "outcomes")

	// The same numbers in the chart tooltip, the table and the text block.
	for _, want := range []string{
		"Chat, OK: 3 · 60.0% (3/5)", "Chat, Timed out: 1 · 20.0% (1/5)", "Chat, Failed: 1 · 20.0% (1/5)",
		"Summary, Canceled: 1 · 100.0% (1/1)",
	} {
		if !strings.Contains(html.UnescapeString(fig), want) {
			t.Errorf("the outcomes chart lacks %q", want)
		}
	}

	pre := preBlock.FindStringSubmatch(fig)
	if pre == nil {
		t.Fatal("no Data as text in the outcomes figure")
	}

	text := html.UnescapeString(pre[1])
	for _, want := range []string{"60.0% (3/5)", "100.0% (1/1)"} {
		if !strings.Contains(text, want) {
			t.Errorf("the text block lacks %q:\n%s", want, text)
		}
	}

	// Image has no request: a zero denominator is a dash, in text and table.
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "Image") && (!strings.HasSuffix(l, "—") || strings.Contains(l, "%")) {
			t.Errorf("image line %q must be dashes", l)
		}
	}

	if !strings.Contains(figureHTML(t, body, "latency"), "including timeouts, failures and cancellations") {
		t.Error("the latency figure does not say it covers every outcome")
	}
}

func TestLLMViewFilterBarHasKindAndOriginNotChat(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStatsAndLLM)
	session := h.signIn()

	body := h.get("/statistics/llm?kind=chat&origin=proactive", withCookies(session)).Body.String()

	start := strings.Index(body, `<form class="filter-bar"`)
	if start < 0 {
		t.Fatal("no filter bar")
	}

	form := body[start : start+strings.Index(body[start:], "</form>")]

	for _, want := range []string{
		`action="/statistics/llm"`, `<select name="kind">`, `<select name="origin">`,
		`<option value="chat" selected>Chat</option>`, `<option value="proactive" selected>Proactive</option>`,
		`<option value="">All kinds</option>`, `<option value="tool_turn">Tool turn</option>`, `<option value="none">None</option>`,
		`<button type="submit" class="button-primary">Apply</button>`, `Clear selection`, `Showing: kind Chat, origin Proactive`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("the filter bar lacks %q:\n%s", want, form)
		}
	}

	if strings.Contains(form, "data-autosubmit") {
		t.Errorf("the filter bar submits on change:\n%s", form)
	}

	for _, banned := range []string{`name="chat"`, `name="profile"`, `name="model"`} {
		if strings.Contains(form, banned) {
			t.Errorf("the LLM filter bar has %s", banned)
		}
	}

	// Chat/proactive is one failed request.
	if fig := figureHTML(t, body, "outcomes"); !strings.Contains(html.UnescapeString(fig), "Chat, Failed: 1 · 100.0% (1/1)") {
		t.Errorf("the filter was not applied:\n%s", fig)
	}

	// The filter bar of the interaction views is unchanged: it keeps the chat select.
	if other := h.get("/statistics/participation", withCookies(session)).Body.String(); !strings.Contains(other, `<select name="chat">`) {
		t.Error("the interaction filter bar lost its chat select")
	}
}

func TestLLMViewIgnoresMalformedFiltersAndEmptyFilterSaysSo(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedLLM)
	session := h.signIn()

	for _, q := range []string{"?kind=bogus", "?origin=%00", "?kind=CHAT&origin=x&chat=-100&model=m1", "?kind=" + strings.Repeat("z", 3000)} {
		rec := h.get("/statistics/llm"+q, withCookies(session))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %.40s = %d", q, rec.Code)
		}

		body := rec.Body.String()
		if !strings.Contains(figureHTML(t, body, "outcomes"), "Chat, OK: 3 · 60.0% (3/5)") || strings.Contains(body, `class="empty-state"><p>No requests match`) {
			t.Errorf("GET %.40s did not fall back to All", q)
		}
	}

	// A valid selection without requests: its own empty state, not "empty dataset".
	body := h.get("/statistics/llm?kind=image", withCookies(session)).Body.String()
	if !strings.Contains(body, "No requests match this selection") || strings.Contains(body, `class="card figure"`) {
		t.Error("a narrowed selection without requests must say so")
	}
}

func TestLLMExportEqualsTheSharedExporter(t *testing.T) {
	h, c := newStatsHarness(t, nil, seedLLM)
	session := h.signIn()

	for _, tc := range []struct {
		query  string
		filter statistics.LLMFilter
	}{
		{"", statistics.LLMFilter{}},
		{"?kind=chat&origin=explicit", statistics.LLMFilter{Kind: statistics.LLMKindChat, Origin: statistics.LLMOriginExplicit}},
		{"?kind=bogus", statistics.LLMFilter{}},
	} {
		rec := h.get("/statistics/export/llm.json"+tc.query, withCookies(session))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" ||
			rec.Header().Get("Content-Disposition") != `attachment; filename="llm-stats-20260102-030405.json"` {
			t.Fatalf("export %q = %d, %q, %q", tc.query, rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition"))
		}

		want, err := statistics.LLMJSON(c.LLMSnapshot(tc.filter), tc.filter)
		if err != nil {
			t.Fatal(err)
		}

		if rec.Body.String() != string(want) {
			t.Errorf("export %q differs from LLMJSON:\n%s", tc.query, rec.Body.String())
		}
	}

	if rec := h.get("/statistics/export/llm.json"); rec.Code != http.StatusSeeOther {
		t.Errorf("export without a session = %d", rec.Code)
	}

	// The page links to the export with the selection.
	body := h.get("/statistics/llm?kind=chat", withCookies(session)).Body.String()
	if !strings.Contains(body, `href="/statistics/export/llm.json?kind=chat"`) || !strings.Contains(body, `href="/statistics/reset/llm"`) {
		t.Error("the page lacks its export and reset links")
	}
}

func TestLLMPagesNeedASessionAndACollector(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedLLM)

	for _, p := range []string{"/statistics/llm", "/statistics/export/llm.json", "/statistics/reset/llm"} {
		if rec := h.get(p); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
			t.Errorf("GET %s without a session = %d -> %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}

	bare := newHarness(t) // no Deps.Stats
	session := bare.signIn()

	for _, p := range []string{"/statistics/llm", "/statistics/export/llm.json", "/statistics/reset/llm"} {
		if rec := bare.get(p, withCookies(session)); rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without a collector = %d, want 503/404", p, rec.Code)
		}
	}
}

func TestLLMResetNeedsConfirmationAndAcknowledgesTheGeneration(t *testing.T) {
	persist := &fakePersister{outcome: statistics.DurableOutcome{Durable: true, State: statistics.PersistEnabled}}
	h, c := newStatsHarness(t, persist, seedStatsAndLLM)
	session := h.signIn()

	conf := h.get("/statistics/reset/llm", withCookies(session))
	if conf.Code != http.StatusOK || !strings.Contains(conf.Body.String(), `action="/statistics/reset/llm"`) ||
		!strings.Contains(conf.Body.String(), "Reset LLM request statistics?") || !strings.Contains(conf.Body.String(), "GLOBAL") {
		t.Fatalf("confirmation = %d\n%s", conf.Code, conf.Body.String())
	}

	if c.LLMSnapshot(statistics.LLMFilter{}).Totals.Requests == 0 {
		t.Fatal("GET reset cleared the dataset")
	}

	// No token, no reset; a foreign origin, no reset.
	if rec := h.post("/statistics/reset/llm", url.Values{}, withCookies(session)); rec.Code != http.StatusForbidden {
		t.Errorf("reset without a CSRF token = %d", rec.Code)
	}

	if rec := h.post("/statistics/reset/llm", url.Values{"csrf": {h.csrfFor(session)}}, withCookies(session), withHeader("Origin", "https://evil.example")); rec.Code != http.StatusForbidden {
		t.Errorf("reset from a foreign origin = %d", rec.Code)
	}

	if c.LLMSnapshot(statistics.LLMFilter{}).Totals.Requests == 0 || len(persist.callList()) != 0 {
		t.Fatal("a refused request changed state")
	}

	rec := h.post("/statistics/reset/llm", url.Values{"csrf": {h.csrfFor(session)}, "confirm": {"1"}}, withCookies(session))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/statistics" {
		t.Fatalf("reset = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	snap := c.LLMSnapshot(statistics.LLMFilter{})
	if snap.Totals.Requests != 0 || snap.Period.Resets != 1 {
		t.Errorf("the LLM dataset was not reset: %+v", snap.Period)
	}

	// Every other dataset is untouched.
	if c.GeneralSnapshot().GroupRequests != 2 || c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Submission.Submitted == 0 {
		t.Error("an LLM reset cleared another dataset")
	}

	// The persister is asked to make exactly this reset durable.
	calls := persist.callList()
	if len(calls) != 1 || calls[0].dataset != statistics.LLMDatasetName || calls[0].generation == 0 {
		t.Errorf("persistence calls = %+v", calls)
	}

	page := h.get("/statistics", withCookies(session)).Body.String()
	if !strings.Contains(page, "LLM request statistics reset — the observation period restarted. Reset saved.") {
		t.Errorf("flash missing:\n%s", page)
	}

	// A reset that is not durable is reported, as for the other datasets.
	failing := &fakePersister{outcome: statistics.DurableOutcome{State: statistics.PersistWriteFailing}}
	h2, _ := newStatsHarness(t, failing, seedLLM)
	session2 := h2.signIn()
	h2.post("/statistics/reset/llm", url.Values{"csrf": {h2.csrfFor(session2)}, "confirm": {"1"}}, withCookies(session2))

	if page := h2.get("/statistics", withCookies(session2)).Body.String(); !strings.Contains(page, "saving it failed; it will be retried") {
		t.Errorf("a failed save is not reported:\n%s", page)
	}
}

func TestLLMResetIsOfferedFromTheOverview(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedLLM)
	session := h.signIn()

	if body := h.get("/statistics", withCookies(session)).Body.String(); !strings.Contains(body, `href="/statistics/reset/llm"`) || !strings.Contains(body, `href="/statistics/llm"`) {
		t.Error("the overview lacks the LLM tab and its reset link")
	}
}

func TestLLMViewNeverPrintsAChatOrAnIdentity(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStatsAndLLM)
	session := h.signIn()

	for _, p := range []string{"/statistics/llm", "/statistics/llm?chat=555", "/statistics/llm?chat=-100", "/statistics/export/llm.json?chat=555"} {
		body := h.get(p, withCookies(session)).Body.String()

		for _, banned := range []string{"555", "1001", "-100", "-200"} {
			if strings.Contains(body, banned) {
				t.Errorf("GET %s prints %q", p, banned)
			}
		}
	}
}

func TestLLMViewShowsTheCachedPromptColumnInBothTables(t *testing.T) {
	h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) {
		c.ObserveLLM(statistics.LLMObservation{
			Kind: statistics.LLMKindChat, Origin: statistics.LLMOriginExplicit, Model: "m1", Outcome: statistics.LLMOutcomeOK,
			HasUsage: true, PromptTokens: 400, HasCachedPromptTokens: true, CachedPromptTokens: 100,
		})
	})

	rec := h.get("/statistics/llm", withCookies(h.signIn()))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{"Cached prompt", "25.0% (100/400)", "prompt tokens of the requests that reported"} {
		if n := strings.Count(body, want); n < 2 {
			t.Errorf("%q appears %d times, want it in the tokens and the models table", want, n)
		}
	}
}
