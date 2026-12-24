package web

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

// fakePersister records the reset acknowledgements it is asked for.
type fakePersister struct {
	mu      sync.Mutex
	calls   []persistCall
	outcome statistics.DurableOutcome
}

type persistCall struct {
	dataset    string
	generation uint64
}

func (f *fakePersister) EnsureDurable(_ context.Context, dataset string, generation uint64) statistics.DurableOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, persistCall{dataset, generation})

	return f.outcome
}

func (f *fakePersister) callList() []persistCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]persistCall(nil), f.calls...)
}

// statsHarness is a harness whose server has a statistics collector. The
// private chat 555 stands for a user's ID: it must never be printed.
func newStatsHarness(t *testing.T, persist StatsResetter, seed func(c *statistics.Collector)) (*harness, *statistics.Collector) {
	t.Helper()

	return newStatsHarnessLogged(t, persist, seed, nil)
}

func newStatsHarnessLogged(t *testing.T, persist StatsResetter, seed func(c *statistics.Collector), logger *slog.Logger) (*harness, *statistics.Collector) {
	t.Helper()

	auth := &fakeAuth{userID: testAdminID}
	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	c := statistics.NewCollector(statistics.Config{Now: clock.now, RubricVersion: 1})

	if seed != nil {
		seed(c)
	}

	deps := Deps{
		AdminIDs: []int64{testAdminID}, BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1"},
		Now: clock.now, Stats: c, Logger: logger,
	}
	if persist != nil {
		deps.StatsPersistence = persist
	}

	srv, err := newServer(deps, Options{PublicURL: testPublicURL, Auth: auth})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	return &harness{t: t, srv: srv, auth: auth, clock: clock}, c
}

func seedStats(c *statistics.Collector) {
	scores := &statistics.ScoreSet{Base: 0.5, Relevance: 0.6, Contribution: 0.4, Intrusion: 0.1, ReactSuitability: 0.7, ReplySuitability: 0.3}

	decide := func(chat int64, profile, model string, outcome statistics.InteractionOutcome) {
		epoch := c.BeginSubmission(chat)
		keys := statistics.InteractionKeys{ChatID: chat, Profile: profile, DecisionModel: model}
		c.RecordInference(statistics.InferenceAttempt{Epoch: epoch, Keys: keys, Model: model, Latency: 800 * time.Millisecond})
		c.RecordDecision(statistics.DecisionObservation{Epoch: epoch, Keys: keys, Outcome: outcome, Scores: scores, DecisionLatency: 900 * time.Millisecond})
	}

	for range 4 {
		decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedIgnoreBelow)
	}

	for range 3 {
		decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedReact)
	}

	decide(-100, "talk_low", "m-a", statistics.OutcomeSelectedReply)

	for range 2 {
		decide(-200, "reactions_high", "m-b", statistics.OutcomeSelectedReact)
	}

	decide(555, "talk_low", "m-a", statistics.OutcomeSelectedReact)

	exec := func(chat int64, profile, model string, action statistics.InteractionAction, obs statistics.ExecutionObservation) {
		keys := statistics.InteractionKeys{ChatID: chat, Profile: profile, DecisionModel: model}
		obs.Keys, obs.GenerationModel, obs.Action = keys, "g-1", action
		c.RecordExecutionDispatch(statistics.ExecutionDispatch{Keys: keys, GenerationModel: "g-1", Action: action})
		c.RecordExecution(obs)
	}

	exec(-100, "talk_low", "m-a", statistics.ActionReact, statistics.ExecutionObservation{ReactionConfirmed: true, Duration: 2 * time.Second})
	exec(-100, "talk_low", "m-a", statistics.ActionReply, statistics.ExecutionObservation{TextConfirmed: true, Duration: 4 * time.Second})
	exec(-200, "reactions_high", "m-b", statistics.ActionReact, statistics.ExecutionObservation{Failure: statistics.ExecFailureDelivery, Duration: time.Second})

	c.GroupRequest()
	c.GroupRequest()
	c.PrivateRequest()
	c.AddUsage(80, 20, 100, 0.5)
}

var statsViews = []struct{ path, heading string }{
	{"/statistics", "What has the bot been doing since it started?"},
	{"/statistics/participation", "How often does the bot join in, and does it follow through?"},
	{"/statistics/scores", "Where do the thresholds sit against what the model scores?"},
	{"/statistics/latency", "How long does a decision take?"},
	{"/statistics/compare", "Which profile, decision model or chat behaves differently?"},
	{"/statistics/compare?by=model", "Which profile, decision model or chat behaves differently?"},
	{"/statistics/compare?by=chat", "Which profile, decision model or chat behaves differently?"},
}

func TestStatsViewsRenderFromARepresentativeAndAnEmptyCollector(t *testing.T) {
	for _, withData := range []bool{true, false} {
		var seed func(*statistics.Collector)
		if withData {
			seed = seedStats
		}

		h, _ := newStatsHarness(t, nil, seed)
		session := h.signIn()

		for _, v := range statsViews {
			rec := h.get(v.path, withCookies(session))
			if rec.Code != http.StatusOK {
				t.Errorf("data=%v GET %s = %d", withData, v.path, rec.Code)

				continue
			}

			body := rec.Body.String()

			if !strings.Contains(body, "<h1>"+html.EscapeString(v.heading)+"</h1>") {
				t.Errorf("data=%v GET %s: heading %q missing", withData, v.path, v.heading)
			}

			if !strings.Contains(body, `aria-current="page">Statistics</a>`) {
				t.Errorf("GET %s: the Statistics nav entry is not active", v.path)
			}

			if strings.Contains(body, "NaN") || strings.Contains(body, "Inf%") {
				t.Errorf("data=%v GET %s: not-a-number in the page", withData, v.path)
			}

			// The page's CSP forbids inline styles: nothing may rely on them.
			if strings.Contains(body, ` style="`) || strings.Contains(body, "<script>") {
				t.Errorf("GET %s uses inline style or script", v.path)
			}

			if withData && v.path != "/statistics" && !strings.Contains(body, "Data as text") {
				t.Errorf("GET %s has no Data as text block", v.path)
			}
		}
	}
}

func TestStatsEmptyInteractionViewsSayTheyAreEmpty(t *testing.T) {
	h, _ := newStatsHarness(t, nil, nil)
	session := h.signIn()

	for _, v := range statsViews[1:] {
		body := h.get(v.path, withCookies(session)).Body.String()
		if !strings.Contains(body, "No interaction observations in this period yet") {
			t.Errorf("GET %s: no empty-state message", v.path)
		}
	}
}

func TestStatsPagesNeedASession(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)

	for _, v := range statsViews {
		rec := h.get(v.path)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
			t.Errorf("GET %s without a session = %d -> %q", v.path, rec.Code, rec.Header().Get("Location"))
		}
	}

	for _, p := range []string{"/statistics/export/interaction.json", "/statistics/export/general.json", "/statistics/reset/interaction"} {
		if rec := h.get(p); rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s without a session = %d", p, rec.Code)
		}
	}
}

func TestStatsWithoutACollectorIsUnavailable(t *testing.T) {
	h := newHarness(t) // no Deps.Stats
	session := h.signIn()

	for _, p := range []string{"/statistics", "/statistics/participation", "/statistics/export/general.json", "/statistics/reset/general"} {
		if rec := h.get(p, withCookies(session)); rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 503/404", p, rec.Code)
		}
	}
}

var (
	chartPair = regexp.MustCompile(`data-label="([^"]*)" data-count="(\d+)"`)
	preBlock  = regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`)
)

// chartCounts reads (label -> count) from the bar chart of a figure.
func figureHTML(t *testing.T, body, id string) string {
	t.Helper()

	start := strings.Index(body, `id="`+id+`"`)
	if start < 0 {
		t.Fatalf("figure %q not in page", id)
	}

	end := strings.Index(body[start:], "</section>")

	return body[start : start+end]
}

func TestStatsChartAndTextCarryTheSameNumbers(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	for _, id := range []string{"funnel", "outcomes", "failures", "ledger"} {
		fig := figureHTML(t, h.get("/statistics/participation", withCookies(session)).Body.String(), id)

		pairs := chartPair.FindAllStringSubmatch(fig, -1)
		if len(pairs) == 0 {
			t.Fatalf("figure %s has no chart data", id)
		}

		pre := preBlock.FindStringSubmatch(fig)
		if pre == nil {
			t.Fatalf("figure %s has no Data as text", id)
		}

		text := html.UnescapeString(pre[1])
		lines := map[string][]string{}

		for _, l := range strings.Split(text, "\n") {
			for _, p := range pairs {
				if strings.HasPrefix(l, html.UnescapeString(p[1])+" ") {
					lines[html.UnescapeString(p[1])] = strings.Fields(strings.TrimPrefix(l, html.UnescapeString(p[1])))
				}
			}
		}

		for _, p := range pairs {
			label, count := html.UnescapeString(p[1]), p[2]

			fields, ok := lines[label]
			if !ok || len(fields) == 0 || fields[0] != count {
				t.Errorf("figure %s: chart says %s = %s, text line = %v", id, label, count, fields)
			}
		}
	}
}

func TestStatsZeroDenominatorIsADashInChartAndText(t *testing.T) {
	// One submission and nothing else: every rate over "evaluated" has a zero
	// denominator.
	h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) { c.BeginSubmission(-100) })
	session := h.signIn()

	body := h.get("/statistics/participation", withCookies(session)).Body.String()
	fig := figureHTML(t, body, "funnel")

	if !strings.Contains(fig, "Selected React: 0 · —") {
		t.Errorf("the chart tooltip does not print — for the zero denominator:\n%s", fig)
	}

	if !strings.Contains(fig, `>0 · —</text>`) {
		t.Errorf("the chart label does not print — for the zero denominator")
	}

	text := html.UnescapeString(preBlock.FindStringSubmatch(fig)[1])
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "Selected React") && !strings.HasSuffix(l, "—") {
			t.Errorf("text line %q should end with —", l)
		}
	}

	if strings.Contains(body, "NaN") {
		t.Error("NaN in the page")
	}
}

func TestStatsScoresNeverMixThresholdsOfDifferentProfiles(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	body := h.get("/statistics/scores", withCookies(session)).Body.String()

	markers := regexp.MustCompile(`data-marker="([^"]+)"`)

	talk := markers.FindAllStringSubmatch(figureHTML(t, body, "base-talk_low"), -1)
	high := markers.FindAllStringSubmatch(figureHTML(t, body, "base-reactions_high"), -1)

	vals := func(m [][]string) string {
		var s []string
		for _, x := range m {
			s = append(s, x[1])
		}

		return strings.Join(s, ",")
	}

	if vals(talk) != "0.35,0.45" {
		t.Errorf("talk_low markers = %q", vals(talk))
	}

	if vals(high) != "0.25" {
		t.Errorf("reactions_high markers = %q", vals(high))
	}

	if comp := markers.FindAllString(figureHTML(t, body, "components"), -1); len(comp) != 0 {
		t.Errorf("components across profiles carry markers: %v", comp)
	}

	// With the profile selected the components get its own.
	sel := h.get("/statistics/scores?profile=talk_low", withCookies(session)).Body.String()
	if got := markers.FindAllStringSubmatch(figureHTML(t, sel, "components"), -1); len(got) != 3 {
		t.Errorf("components of one profile carry %d markers, want 3", len(got))
	}
}

func TestStatsPagesNeverPrintAPrivateChatOrAnIdentity(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	paths := []string{}
	for _, v := range statsViews {
		paths = append(paths, v.path)
	}

	paths = append(paths, "/statistics/participation?chat=555", "/statistics/compare?by=chat", "/statistics/scores?chat=555")

	for _, p := range paths {
		body := h.get(p, withCookies(session)).Body.String()
		if strings.Contains(body, "555") {
			t.Errorf("GET %s prints the private chat's ID", p)
		}

		if strings.Contains(body, "1001") { // the admin's own ID
			t.Errorf("GET %s prints the signed-in admin's ID", p)
		}
	}
}

func TestStatsScopeBarSelectsAndFilters(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	body := h.get("/statistics/participation?profile=talk_low&chat=-100&model=m-a", withCookies(session)).Body.String()

	for _, want := range []string{
		`<option value="talk_low" selected>Talk (low)</option>`,
		`<option value="-100" selected>Chat -100</option>`,
		`<option value="m-a" selected>m-a</option>`,
		"Observation period since 2026-01-02 03:04 UTC",
		"Clear selection",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scope bar lacks %q", want)
		}
	}

	// Tabs keep the selection.
	if !strings.Contains(body, `href="/statistics/latency?chat=-100&amp;model=m-a&amp;profile=talk_low"`) {
		t.Error("the latency tab lost the selection")
	}

	// A bogus selection falls back to everything instead of failing.
	if rec := h.get("/statistics/scores?profile=bogus&chat=x&model=%00", withCookies(session)); rec.Code != http.StatusOK {
		t.Errorf("bogus selection = %d", rec.Code)
	}

	// A filter that matches nothing says so instead of printing zeros as truth.
	none := h.get("/statistics/participation?profile=talk_high", withCookies(session)).Body.String()
	if !strings.Contains(none, "No observations match this selection") {
		t.Error("a narrowed empty view must not claim the dataset is empty")
	}
}

func TestStatsExportsDownloadTheExistingJSON(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	rec := h.get("/statistics/export/interaction.json?profile=talk_low&chat=-100", withCookies(session))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="interaction-stats-20260102-030405.json"`) {
		t.Fatalf("export = %d, disposition %q", rec.Code, rec.Header().Get("Content-Disposition"))
	}

	if rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("content type = %q", rec.Header().Get("Content-Type"))
	}

	var doc struct {
		Schema  string `json:"schema"`
		Version int    `json:"version"`
		Scope   struct {
			Kind   string `json:"kind"`
			ChatID *int64 `json:"chat_id"`
		} `json:"scope"`
		Filters struct {
			Profile string `json:"profile"`
		} `json:"filters_applied"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("export is not JSON: %v", err)
	}

	if doc.Schema != statistics.InteractionSchemaName || doc.Version != statistics.InteractionSchemaVersion ||
		doc.Scope.Kind != "chat" || doc.Scope.ChatID == nil || *doc.Scope.ChatID != -100 || doc.Filters.Profile != "talk_low" {
		t.Errorf("export envelope = %+v", doc)
	}

	gen := h.get("/statistics/export/general.json", withCookies(session))
	if gen.Code != http.StatusOK || !strings.Contains(gen.Body.String(), `"group_requests": 2`) ||
		!strings.Contains(gen.Header().Get("Content-Disposition"), "general-stats-") {
		t.Errorf("general export = %d %q %q", gen.Code, gen.Header().Get("Content-Disposition"), gen.Body.String())
	}
}

func TestStatsResetNeedsConfirmationAndCSRF(t *testing.T) {
	persist := &fakePersister{outcome: statistics.DurableOutcome{Durable: true, State: statistics.PersistEnabled}}
	h, c := newStatsHarness(t, persist, seedStats)
	session := h.signIn()

	// The confirmation page changes nothing.
	conf := h.get("/statistics/reset/interaction", withCookies(session))
	if conf.Code != http.StatusOK || !strings.Contains(conf.Body.String(), "Reset interaction statistics?") ||
		!strings.Contains(conf.Body.String(), `action="/statistics/reset/interaction"`) ||
		!strings.Contains(conf.Body.String(), `name="confirm" value="1"`) {
		t.Fatalf("confirmation = %d\n%s", conf.Code, conf.Body.String())
	}

	if c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Submission.Submitted == 0 {
		t.Fatal("GET reset cleared the dataset")
	}

	// Without the CSRF token, or from a foreign origin, nothing happens.
	if rec := h.post("/statistics/reset/interaction", url.Values{}, withCookies(session)); rec.Code != http.StatusForbidden {
		t.Errorf("POST without csrf = %d", rec.Code)
	}

	if rec := h.post("/statistics/reset/interaction", url.Values{"csrf": {h.csrfFor(session)}}, withCookies(session), withHeader("Origin", "https://evil.example")); rec.Code != http.StatusForbidden {
		t.Errorf("POST from a foreign origin = %d", rec.Code)
	}

	// Without confirm=1 nothing is reset: the request goes to the confirmation.
	for _, form := range []url.Values{{}, {"confirm": {"0"}}, {"confirm": {"yes"}}} {
		form.Set("csrf", h.csrfFor(session))

		rec := h.post("/statistics/reset/interaction", form, withCookies(session))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/statistics/reset/interaction" {
			t.Errorf("POST %v = %d -> %q", form, rec.Code, rec.Header().Get("Location"))
		}
	}

	// An unknown dataset is still not found.
	if rec := h.post("/statistics/reset/nope", url.Values{"csrf": {h.csrfFor(session)}}, withCookies(session)); rec.Code != http.StatusNotFound {
		t.Errorf("unconfirmed POST for an unknown dataset = %d", rec.Code)
	}

	if len(persist.callList()) != 0 || c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Submission.Submitted == 0 {
		t.Fatal("a refused request changed state")
	}
}

func TestStatsResetPerDatasetThroughThePersistenceHook(t *testing.T) {
	persist := &fakePersister{outcome: statistics.DurableOutcome{Durable: true, State: statistics.PersistEnabled}}
	h, c := newStatsHarness(t, persist, seedStats)
	session := h.signIn()
	csrf := h.csrfFor(session)

	rec := h.post("/statistics/reset/interaction", url.Values{"csrf": {csrf}, "confirm": {"1"}}, withCookies(session))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/statistics" {
		t.Fatalf("reset = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	snap := c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{})
	if snap.Submission.Submitted != 0 || snap.Period.Resets != 1 {
		t.Errorf("interaction not reset: %+v", snap.Submission)
	}

	// General counters are a separate dataset: untouched.
	if c.GeneralSnapshot().GroupRequests != 2 {
		t.Error("an interaction reset cleared the general counters")
	}

	calls := persist.callList()
	if len(calls) != 1 || calls[0].dataset != statistics.InteractionDatasetName || calls[0].generation == 0 {
		t.Errorf("persistence calls = %+v", calls)
	}

	// The outcome is shown once, on the next page.
	page := h.get("/statistics", withCookies(session)).Body.String()
	if !strings.Contains(page, "Interaction statistics reset — the observation period restarted. Reset saved.") {
		t.Errorf("flash missing:\n%s", page)
	}

	if again := h.get("/statistics", withCookies(session)).Body.String(); strings.Contains(again, "Reset saved.") {
		t.Error("the flash was shown twice")
	}

	// The general reset needs no persistence.
	if rec := h.post("/statistics/reset/general", url.Values{"csrf": {csrf}, "confirm": {"1"}}, withCookies(session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("general reset = %d", rec.Code)
	}

	if c.GeneralSnapshot().GroupRequests != 0 || len(persist.callList()) != 1 {
		t.Error("general reset must clear the counters without touching the persister")
	}

	// The tool dataset has its own hook call.
	if rec := h.post("/statistics/reset/tools", url.Values{"csrf": {csrf}, "confirm": {"1"}}, withCookies(session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("tools reset = %d", rec.Code)
	}

	if calls := persist.callList(); len(calls) != 2 || calls[1].dataset != statistics.ToolDatasetName {
		t.Errorf("tool reset persistence calls = %+v", calls)
	}

	if rec := h.post("/statistics/reset/nope", url.Values{"csrf": {csrf}}, withCookies(session)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown dataset = %d", rec.Code)
	}
}

func TestStatsResetReportsAFailedOrDisabledPersistence(t *testing.T) {
	cases := []struct {
		name string
		out  statistics.DurableOutcome
		want string
	}{
		{"write failed", statistics.DurableOutcome{State: statistics.PersistWriteFailing}, "saving it failed; it will be retried"},
		{"disabled", statistics.DurableOutcome{State: statistics.PersistDisabledNewerFormat}, "persistence for this dataset is disabled (the stored data uses a newer format)"},
	}

	for _, c := range cases {
		h, _ := newStatsHarness(t, &fakePersister{outcome: c.out}, seedStats)
		session := h.signIn()

		h.post("/statistics/reset/interaction", url.Values{"csrf": {h.csrfFor(session)}, "confirm": {"1"}}, withCookies(session))

		page := h.get("/statistics", withCookies(session)).Body.String()
		if !strings.Contains(page, "flash-warn") || !strings.Contains(page, c.want) {
			t.Errorf("%s: flash = %q missing from the page", c.name, c.want)
		}
	}
}

func TestStatsResetWithoutAPersisterIsAMemoryNotice(t *testing.T) {
	h, c := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	h.post("/statistics/reset/interaction", url.Values{"csrf": {h.csrfFor(session)}, "confirm": {"1"}}, withCookies(session))

	if c.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Submission.Submitted != 0 {
		t.Error("interaction not reset")
	}

	if page := h.get("/statistics", withCookies(session)).Body.String(); !strings.Contains(page, "the observation period restarted.") || strings.Contains(page, "Reset saved") {
		t.Error("expected the in-memory notice without a durability claim")
	}
}

func TestStatsScoresMarkersAreInTheTextBlockToo(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	body := h.get("/statistics/scores", withCookies(session)).Body.String()
	figures := map[string][]string{
		"base-talk_low":       {"React from 0.35", "Reply from 0.45"},
		"base-reactions_high": {"React from 0.25"},
	}

	for id, labels := range figures {
		fig := figureHTML(t, body, id)
		text := html.UnescapeString(preBlock.FindStringSubmatch(fig)[1])

		// Every marker drawn on the chart is listed with its value.
		drawn := regexp.MustCompile(`data-marker="([^"]+)">([^<]+)</text>`).FindAllStringSubmatch(fig, -1)
		if len(drawn) != len(labels) {
			t.Fatalf("%s: %d markers drawn, want %d", id, len(drawn), len(labels))
		}

		for _, m := range drawn {
			label, value := html.UnescapeString(m[2]), m[1]
			if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(label) + ` +` + regexp.QuoteMeta(value) + `$`).MatchString(text) {
				t.Errorf("%s: marker %q = %s is not in the text block:\n%s", id, label, value, text)
			}
		}
	}

	// Components of one profile: the veto and suitability minimums too.
	sel := h.get("/statistics/scores?profile=talk_low", withCookies(session)).Body.String()
	text := html.UnescapeString(preBlock.FindStringSubmatch(figureHTML(t, sel, "components"))[1])

	for _, want := range []string{"Veto from 0.8", "Minimum 0.5", "Minimum 0.4"} {
		if !strings.Contains(text, want) {
			t.Errorf("components text lacks %q:\n%s", want, text)
		}
	}
}

func TestStatsCompareWrapsAndTruncatesLongLabelsWithATooltip(t *testing.T) {
	long := strings.Repeat("m", 100)
	h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) {
		keys := statistics.InteractionKeys{ChatID: -1, Profile: "talk_low", DecisionModel: long}
		epoch := c.BeginSubmission(-1)
		c.RecordDecision(statistics.DecisionObservation{Epoch: epoch, Keys: keys, Outcome: statistics.OutcomeSelectedReact})
	})
	session := h.signIn()

	body := h.get("/statistics/compare?by=model", withCookies(session)).Body.String()

	// The label wraps onto two <tspan> lines and is cut with an ellipsis
	// only at the end of the second; the tooltip keeps all of it.
	first, second := strings.Repeat("m", 40), strings.Repeat("m", 39)+"…"
	if !strings.Contains(body, `">`+first+`</tspan><tspan x="`) || !strings.Contains(body, `">`+second+`</tspan><title>`+long+`</title></text>`) {
		t.Errorf("label not wrapped and truncated with a full-label tooltip:\n%s", figureHTML(t, body, "compare"))
	}

	// The table and the text block keep the full label.
	if !strings.Contains(body, "<th scope=\"row\">"+long+"</th>") || !strings.Contains(body, long+" ") {
		t.Error("the table must print the full label")
	}
}

// Like every other web write (settings, access, chat resets), a statistics
// reset logs what changed but never who did it: admin IDs stay out of the
// Info log (docs/specs/web_admin.md).
func TestStatsResetLogDoesNotNameTheActingAdmin(t *testing.T) {
	var buf bytes.Buffer

	logger := slog.New(slog.NewTextHandler(&buf, nil))
	h, _ := newStatsHarnessLogged(t, nil, seedStats, logger)
	session := h.signIn()

	h.post("/statistics/reset/interaction", url.Values{"csrf": {h.csrfFor(session)}, "confirm": {"1"}}, withCookies(session))

	out := buf.String()
	if !strings.Contains(out, "statistics reset") || !strings.Contains(out, "dataset=interaction") {
		t.Errorf("reset log = %q, want the dataset", out)
	}

	if strings.Contains(out, "admin=") || strings.Contains(out, "1001") {
		t.Errorf("reset log = %q names the acting admin", out)
	}
}

func TestStatsTablesAreStickyFirstBaseTables(t *testing.T) {
	h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) {
		seedStats(c)
		seedTools(c)
	})
	session := h.signIn()

	for _, path := range []string{"/statistics/compare", "/statistics/compare?by=chat", "/statistics/tools"} {
		body := h.get(path, withCookies(session)).Body.String()

		if !strings.Contains(body, `<div class="scroll-x"><table class="table stats-table table--sticky-first`) {
			t.Errorf("GET %s: no sticky-first table inside .scroll-x", path)
		}

		if strings.Contains(body, "<table class=\"stats-table") {
			t.Errorf("GET %s: a table without the base .table class", path)
		}
	}
}

func TestStatsFilterBarIsSlimWithAnApplyButton(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	body := h.get("/statistics/participation?profile=talk_low", withCookies(session)).Body.String()

	start := strings.Index(body, `<form class="filter-bar"`)
	if start < 0 {
		t.Fatalf("no filter bar in the page")
	}

	form := body[start : start+strings.Index(body[start:], "</form>")]

	for _, want := range []string{
		`method="get"`,
		`<select name="chat">`, `<select name="profile">`, `<select name="model">`,
		`<button type="submit" class="button-primary">Apply</button>`,
		`Clear selection`, `<p class="subtext">Showing: `, `Observation period since`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("the filter bar lacks %q:\n%s", want, form)
		}
	}

	if strings.Contains(form, "data-autosubmit") {
		t.Errorf("the filter bar submits on change:\n%s", form)
	}

	// The bar is not a card, and its note sits under the controls.
	if strings.Contains(form, `class="card`) || strings.Contains(body, "scopebar") {
		t.Error("the filter bar is still a card")
	}

	if strings.Index(form, `<p class="subtext">`) < strings.Index(form, "Apply") {
		t.Error("the observation-period line is not under the controls")
	}

	// The head reads: tabs, the question, its intro, sub-tabs, filter bar.
	var last int

	for _, marker := range []string{`class="stats-tabs"`, "<h1>", `class="filter-bar"`} {
		i := strings.Index(body, marker)
		if i < last {
			t.Errorf("%s is out of order in the page head", marker)
		}

		last = i
	}
}

func TestStatsEmptyFiguresRenderOnlyTheEmptyState(t *testing.T) {
	h, _ := newStatsHarness(t, nil, nil)
	session := h.signIn()

	body := h.get("/statistics", withCookies(session)).Body.String()

	for _, id := range []string{"requests", "usage", "counters"} {
		fig := figureHTML(t, body, id)

		if !strings.Contains(fig, `<div class="empty-state"><p>Nothing counted yet in this selection.</p></div>`) {
			t.Errorf("figure %s has no empty state:\n%s", id, fig)
		}

		for _, bad := range []string{"<svg", "<table", "<details", "Data as text", "<pre"} {
			if strings.Contains(fig, bad) {
				t.Errorf("empty figure %s still renders %q:\n%s", id, bad, fig)
			}
		}

		if !strings.Contains(fig, "<h2>") {
			t.Errorf("empty figure %s lost its question", id)
		}
	}

	// A figure with counts keeps its chart, table and text.
	data, _ := newStatsHarness(t, nil, seedStats)

	counted := figureHTML(t, data.get("/statistics", withCookies(data.signIn())).Body.String(), "requests")
	if strings.Contains(counted, "empty-state") || !strings.Contains(counted, "<svg") || !strings.Contains(counted, "Data as text") {
		t.Errorf("a figure with counts:\n%s", counted)
	}
}

func TestStatsChartEquivalentTablesAreFoldedAndOthersStayVisible(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedStats)
	session := h.signIn()

	const fold = `<details class="datatext"><summary>Table</summary>`

	// A rate figure's table repeats its bars: collapsed, next to Data as text.
	funnel := figureHTML(t, h.get("/statistics/participation", withCookies(session)).Body.String(), "funnel")

	i := strings.Index(funnel, fold)
	if i < 0 || strings.Index(funnel, "<table") < i || strings.Index(funnel, "<svg") > i {
		t.Errorf("the funnel table is not folded under its chart:\n%s", funnel)
	}

	if !strings.Contains(funnel, "<summary>Data as text") || strings.Index(funnel, "<summary>Data as text") < i {
		t.Error("Data as text does not follow the folded table")
	}

	// Tables that carry more than their chart stay visible.
	tools, _ := newStatsHarness(t, nil, seedTools)
	toolSession := tools.signIn()

	for _, c := range []struct {
		h        *harness
		cookies  reqOpt
		path, id string
	}{
		{h, withCookies(session), "/statistics/compare", "compare"},
		{h, withCookies(session), "/statistics/latency", "decision"},
		{tools, withCookies(toolSession), "/statistics/tools", "tools"},
		{tools, withCookies(toolSession), "/statistics/tools?view=models", "models"},
	} {
		fig := figureHTML(t, c.h.get(c.path, c.cookies).Body.String(), c.id)
		if strings.Contains(fig, fold) || !strings.Contains(fig, "<table") {
			t.Errorf("figure %s on %s folds its table or lost it:\n%s", c.id, c.path, fig)
		}
	}
}
