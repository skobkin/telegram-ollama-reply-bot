package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

// seedTools records a small, hand-countable tool history (see the stats
// package's fixture): search 4 attempts (2 ok, 1 failed, 1 rejected), fetch
// 2 ok, idle advertised and never called, never not advertised, legacy no
// longer registered; the private chat 555 stands for a user's ID.
func seedTools(c *statistics.Collector) {
	c.SetToolCatalog([]string{"search", "fetch", "idle", "never"})

	ok := func(name string, d time.Duration) statistics.ToolCallObservation {
		return statistics.ToolCallObservation{Name: name, Executed: true, Status: "ok", Duration: d}
	}
	turn := func(chat int64, model string, mode statistics.ToolMode, adv []string, calls ...statistics.ToolCallObservation) {
		c.RecordToolTurn(statistics.ToolTurnObservation{Epoch: c.ToolEpoch(), ChatID: chat, Mode: mode, GenerationModel: model, Advertised: adv, Calls: calls})
	}

	bad := statistics.ToolCallObservation{Name: "search", Executed: true, Status: "error", ErrorCode: "bad_args", ErrorClass: "invalid_arguments", Duration: 30 * time.Millisecond}
	rejected := statistics.ToolCallObservation{Name: "search", Rejection: statistics.ToolRejectedUnavailable, Status: "error", ErrorCode: "tool_unavailable", ErrorClass: "unavailable"}
	ghost := statistics.ToolCallObservation{Name: "ghost", Rejection: statistics.ToolRejectedNotRegistered, Status: "error", ErrorCode: "tool_not_found", ErrorClass: "not_found"}

	turn(-100, "m1", statistics.ToolModeExplicit, []string{"search", "fetch", "idle"}, ok("search", 80*time.Millisecond), bad, ok("search", 120*time.Millisecond))
	turn(-100, "m1", statistics.ToolModeExplicit, []string{"search", "fetch", "idle"}, ok("fetch", 900*time.Millisecond))
	turn(-200, "m2", statistics.ToolModeProactive, []string{"search"}, rejected, ghost)
	turn(-100, "m1", statistics.ToolModeExplicit, []string{"legacy"})
	turn(555, "m1", statistics.ToolModeExplicit, []string{"fetch"}, ok("fetch", 50*time.Millisecond))
}

var toolViews = []struct{ path, heading string }{
	{"/statistics/tools", "Which tools does the model use, and which ones fail?"},
	{"/statistics/tools?view=models", "Which tools does the model use, and which ones fail?"},
	{"/statistics/tools?sort=attempts&dir=asc", "Which tools does the model use, and which ones fail?"},
	{"/statistics/tools?chat=-100", "Which tools does the model use, and which ones fail?"},
	{"/statistics/tools/search", "How is the tool “search” doing?"},
	{"/statistics/tools/never", "How is the tool “never” doing?"},
	{"/statistics/tools/legacy", "How is the tool “legacy” doing?"},
	{"/statistics/tools/search?chat=-100", "How is the tool “search” doing?"},
}

func TestToolViewsRenderFromARepresentativeAndAnEmptyCollector(t *testing.T) {
	for _, withData := range []bool{true, false} {
		h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) {
			c.SetToolCatalog([]string{"search", "fetch", "idle", "never"})

			if withData {
				seedTools(c)
			}
		})
		session := h.signIn()

		for _, v := range toolViews {
			if !withData && strings.HasSuffix(v.path, "legacy") {
				continue // a tool that is neither registered nor used does not exist
			}

			rec := h.get(v.path, withCookies(session))
			if rec.Code != http.StatusOK {
				t.Errorf("data=%v GET %s = %d", withData, v.path, rec.Code)

				continue
			}

			body := rec.Body.String()

			if !strings.Contains(body, "<h1>"+html.EscapeString(v.heading)+"</h1>") {
				t.Errorf("data=%v GET %s: heading %q missing", withData, v.path, v.heading)
			}

			if !strings.Contains(body, `aria-current="page">Statistics</a>`) || !strings.Contains(body, `aria-current="page">Tools</a>`) {
				t.Errorf("GET %s: the Statistics nav entry or the Tools tab is not active", v.path)
			}

			if strings.Contains(body, "NaN") || strings.Contains(body, "Inf%") {
				t.Errorf("data=%v GET %s: not-a-number in the page", withData, v.path)
			}

			if strings.Contains(body, ` style="`) || strings.Contains(body, "<script>") {
				t.Errorf("GET %s uses inline style or script", v.path)
			}

			// A tool with no counted calls has nothing to paste: its figures are
			// empty states, and none of them carries a Data as text block.
			if withData && v.path == "/statistics/tools/never" {
				if strings.Contains(body, "Data as text") || !strings.Contains(body, `class="empty-state"`) {
					t.Errorf("GET %s: an unused tool shows data blocks instead of empty states", v.path)
				}
			} else if withData && !strings.Contains(body, "Data as text") {
				t.Errorf("GET %s has no Data as text block", v.path)
			}

			if !withData && !strings.HasPrefix(v.path, "/statistics/tools/") && !strings.Contains(body, "No tool observations") {
				t.Errorf("GET %s: an empty period does not say so", v.path)
			}
		}
	}
}

func TestToolPagesNeedASessionAndACollector(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)

	for _, p := range []string{"/statistics/tools", "/statistics/tools/search", "/statistics/export/tools.json"} {
		if rec := h.get(p); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
			t.Errorf("GET %s without a session = %d -> %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}

	bare := newHarness(t) // no Deps.Stats
	session := bare.signIn()

	for _, p := range []string{"/statistics/tools", "/statistics/tools/search", "/statistics/export/tools.json"} {
		if rec := bare.get(p, withCookies(session)); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s without a collector = %d, want 503", p, rec.Code)
		}
	}
}

func TestToolDetailOfAnUnknownToolIs404(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	for _, name := range []string{"nope", "other_registered", "unregistered", "ghost"} {
		rec := h.get("/statistics/tools/"+name, withCookies(session))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET /statistics/tools/%s = %d, want 404", name, rec.Code)
		}
	}

	// A tool with a usage row but no catalog entry, and a catalog entry without use, both exist.
	for _, name := range []string{"legacy", "never", "idle"} {
		if rec := h.get("/statistics/tools/"+name, withCookies(session)); rec.Code != http.StatusOK {
			t.Errorf("GET /statistics/tools/%s = %d, want 200", name, rec.Code)
		}
	}
}

func TestToolNamesAreEscaped(t *testing.T) {
	h, _ := newStatsHarness(t, nil, func(c *statistics.Collector) {
		c.SetToolCatalog([]string{`<img src=x onerror=alert(1)>`, "a b/c"})
		c.RecordToolTurn(statistics.ToolTurnObservation{Epoch: c.ToolEpoch(), ChatID: -1, GenerationModel: "m", Advertised: []string{`<img src=x onerror=alert(1)>`}})
	})
	session := h.signIn()

	for _, path := range []string{"/statistics/tools", "/statistics/tools/" + url.PathEscape(`<img src=x onerror=alert(1)>`)} {
		rec := h.get(path, withCookies(session))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}

		body := rec.Body.String()
		if strings.Contains(body, "<img src=x") {
			t.Errorf("GET %s prints a tool name unescaped", path)
		}

		if !strings.Contains(body, "&lt;img src=x onerror=alert(1)&gt;") {
			t.Errorf("GET %s does not show the escaped name", path)
		}
	}

	// A name with a space and a slash links to a path that resolves back to it.
	body := h.get("/statistics/tools", withCookies(session)).Body.String()
	if !strings.Contains(body, `href="/statistics/tools/a%20b%2fc"`) && !strings.Contains(body, `href="/statistics/tools/a%20b%2Fc"`) {
		t.Errorf("link for a name with a space and a slash:\n%s", regexp.MustCompile(`href="/statistics/tools/[^"]*"`).FindAllString(body, -1))
	}

	if rec := h.get("/statistics/tools/a%20b%2Fc", withCookies(session)); rec.Code != http.StatusOK {
		t.Errorf("the escaped link = %d", rec.Code)
	}
}

var (
	trRow  = regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	cellRe = regexp.MustCompile(`(?s)<t[hd][^>]*>(.*?)</t[hd]>`)
	tagRe  = regexp.MustCompile(`<[^>]+>`)
)

// foldedMarker opens the <details> that holds the rows of tools never used.
const foldedMarker = `<details class="folded">`

// tableRows reads the body rows of the figure's main HTML table as plain
// cells; the folded rows of never-used tools are read by foldedRows.
func tableRows(t *testing.T, fig string) [][]string {
	t.Helper()

	main, _, _ := strings.Cut(fig, foldedMarker)

	return bodyRows(t, main)
}

// foldedRows reads the rows of the collapsed never-used tools (nil when the
// figure folds nothing).
func foldedRows(t *testing.T, fig string) [][]string {
	t.Helper()

	_, folded, ok := strings.Cut(fig, foldedMarker)
	if !ok {
		return nil
	}

	return bodyRows(t, folded)
}

func bodyRows(t *testing.T, fig string) [][]string {
	t.Helper()

	start := strings.Index(fig, "<tbody>")
	if start < 0 {
		t.Fatalf("figure has no table body:\n%s", fig)
	}

	var rows [][]string

	for _, m := range trRow.FindAllStringSubmatch(fig[start:], -1) {
		var cells []string

		for _, c := range cellRe.FindAllStringSubmatch(m[1], -1) {
			cells = append(cells, html.UnescapeString(strings.TrimSpace(tagRe.ReplaceAllString(c[1], ""))))
		}

		rows = append(rows, cells)
	}

	return rows
}

func TestToolTableTextBlockAndChartCarryTheSameNumbers(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	fig := figureHTML(t, h.get("/statistics/tools", withCookies(session)).Body.String(), "tools")
	rows := tableRows(t, fig)

	if len(rows) != 5 { // search, fetch, idle, legacy, the unregistered-names row; "never" is folded
		t.Fatalf("table rows = %d: %v", len(rows), rows)
	}

	if folded := foldedRows(t, fig); len(folded) != 1 || folded[0][0] != "never" || folded[0][1] != "never advertised" {
		t.Errorf("folded rows = %v", folded)
	}

	pre := preBlock.FindStringSubmatch(fig)
	if pre == nil {
		t.Fatal("no Data as text")
	}

	lines := map[string]bool{}
	for _, l := range strings.Split(html.UnescapeString(pre[1]), "\n") {
		lines[strings.Join(strings.Fields(l), " ")] = true
	}

	for _, r := range rows {
		if want := strings.Join(strings.Fields(strings.Join(r, " ")), " "); !lines[want] {
			t.Errorf("table row %q is not a line of the text block", want)
		}
	}

	// Every segment of the attempts chart is the count in the table.
	seg := regexp.MustCompile(`data-row="([^"]*)" data-label="([^"]*)" data-count="(\d+)"`)
	col := map[string]int{"Succeeded": 4, "Failed": 5, "Rejected": 6}
	byTool := map[string][]string{}

	for _, r := range rows {
		byTool[r[0]] = r
	}

	segments := seg.FindAllStringSubmatch(fig, -1)
	if len(segments) == 0 {
		t.Fatal("no chart segments")
	}

	for _, s := range segments {
		row, label, count := html.UnescapeString(s[1]), s[2], s[3]
		if got := byTool[row][col[label]]; got != count {
			t.Errorf("chart %s/%s = %s, table = %s", row, label, count, got)
		}
	}

	// search: 2 + 1 + 1 attempts.
	if r := byTool["search"]; r[3] != "4" || r[4] != "2" || r[5] != "1" || r[6] != "1" {
		t.Errorf("search row = %v", r)
	}
}

func TestToolZeroDenominatorsAreDashesInTableAndText(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	fig := figureHTML(t, h.get("/statistics/tools", withCookies(session)).Body.String(), "tools")

	// The unused tool is folded away; its cells are in the text block, and
	// Utilization, recovery and both latency percentiles there have nothing to divide.
	pre := preBlock.FindStringSubmatch(fig)
	if pre == nil {
		t.Fatal("no Data as text")
	}

	var never []string

	for _, l := range strings.Split(html.UnescapeString(pre[1]), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "never" {
			never = f
		}
	}

	if len(never) < 11 {
		t.Fatalf("no complete line for never in the text block: %v", never)
	}

	for _, i := range []int{2, 7, 8, 9} {
		if never[i] != "—" {
			t.Errorf("never[%d] = %q, want —", i, never[i])
		}
	}

	if strings.Contains(fig, "0.0% (0/0)") || strings.Contains(fig, "NaN") {
		t.Error("a rate over a zero denominator is not a dash")
	}

	// The same holds in the visible HTML table: the advertised but never
	// called tool has no attempts to recover from or time.
	var idle []string

	for _, r := range tableRows(t, fig) {
		if r[0] == "idle" {
			idle = r
		}
	}

	if len(idle) < 10 {
		t.Fatalf("no complete idle row in the HTML table: %v", idle)
	}

	for _, i := range []int{7, 8, 9} { // Recovery, p50, p90
		if idle[i] != "—" {
			t.Errorf("idle[%d] = %q in the HTML table, want —", i, idle[i])
		}
	}
}

func TestToolSortingIsServerSideAndNeedsNoScript(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	order := func(query string) []string {
		var names []string

		fig := figureHTML(t, h.get("/statistics/tools"+query, withCookies(session)).Body.String(), "tools")

		for _, r := range tableRows(t, fig) {
			names = append(names, r[0])
		}

		// The never-used tools follow, folded, in the same sort order.
		for _, r := range foldedRows(t, fig) {
			names = append(names, r[0])
		}

		return names
	}

	def := strings.Join(order(""), ",")

	if got := strings.Join(order("?sort=bogus&dir=asc"), ","); got != def {
		t.Errorf("an unknown column changes the order: %s vs %s", got, def)
	}

	if got := strings.Join(order("?sort=attempts&dir=sideways"), ","); got != def {
		t.Errorf("an unknown direction changes the order: %s vs %s", got, def)
	}

	if got := strings.Join(order("?sort=tool&dir=asc"), ","); got != "fetch,idle,legacy,search,(unregistered names),never" {
		t.Errorf("by name ascending = %s (used tools first, the folded one last)", got)
	}

	if got := order("?sort=tool&dir=desc"); got[0] != "search" || got[len(got)-1] != "never" {
		t.Errorf("by name descending = %v", got)
	}

	// The sorted column announces its direction and its header links to the opposite one.
	body := h.get("/statistics/tools?sort=attempts&dir=desc&view=", withCookies(session)).Body.String()
	if !strings.Contains(body, `aria-sort="descending"`) || !strings.Contains(body, `href="/statistics/tools?dir=asc&amp;sort=attempts#tools"`) {
		t.Error("the sorted header does not announce itself or link to the reverse order")
	}

	// The scope bar keeps the sort.
	if !strings.Contains(h.get("/statistics/tools?sort=failed&dir=asc", withCookies(session)).Body.String(), `<input type="hidden" name="sort" value="failed">`) {
		t.Error("the scope form drops the sort")
	}
}

func TestToolScopeNeverOffersOrPrintsAPrivateChat(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	for _, p := range []string{"/statistics/tools", "/statistics/tools?chat=555", "/statistics/tools?view=models", "/statistics/tools/fetch?chat=555", "/statistics/tools/fetch", "/statistics/export/tools.json?chat=555"} {
		rec := h.get(p, withCookies(session))
		if body := rec.Body.String(); strings.Contains(body, "555") || strings.Contains(body, "1001") {
			t.Errorf("GET %s prints the private chat's or the admin's ID", p)
		}
	}

	body := h.get("/statistics/tools?chat=-100", withCookies(session)).Body.String()

	for _, want := range []string{
		`<option value="-100" selected>Chat -100</option>`, `<option value="-200">Chat -200</option>`,
		"Showing: Chat -100", `href="/statistics/tools/search?chat=-100"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scoped page lacks %q", want)
		}
	}

	// In one chat, search was called in turn 1 only: 3 attempts, no rejection.
	rows := tableRows(t, figureHTML(t, body, "tools"))

	for _, r := range rows {
		if r[0] == "search" && (r[3] != "3" || r[6] != "0") {
			t.Errorf("search in chat -100 = %v", r)
		}
	}
}

func TestToolModelsViewIsGlobalOnly(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	body := h.get("/statistics/tools?view=models", withCookies(session)).Body.String()

	rows := tableRows(t, figureHTML(t, body, "models"))
	if len(rows) != 2 || rows[0][0] != "m1 · explicit" || rows[1][0] != "m2 · proactive" {
		t.Errorf("model rows = %v", rows)
	}

	chat := h.get("/statistics/tools?view=models&chat=-100", withCookies(session)).Body.String()
	if !strings.Contains(chat, "not kept per chat") || strings.Contains(chat, `id="models"`) {
		t.Error("the per-chat models view must say there is no attribution instead of drawing one")
	}

	// The tool's own page compares models; under a chat it cannot.
	if !strings.Contains(h.get("/statistics/tools/search", withCookies(session)).Body.String(), `id="by-model"`) {
		t.Error("no per-model comparison on the global detail page")
	}

	if strings.Contains(h.get("/statistics/tools/search?chat=-100", withCookies(session)).Body.String(), `id="by-model"`) {
		t.Error("per-model comparison under a chat selection")
	}
}

func TestToolDetailParityOfLatencyHistogramAndText(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	fig := figureHTML(t, h.get("/statistics/tools/search", withCookies(session)).Body.String(), "latency")

	var chart int

	for _, m := range chartPair.FindAllStringSubmatch(fig, -1) {
		chart += mustAtoi(t, m[2])
	}

	if chart != 3 { // 3 executed calls: 2 ok + 1 failed; the rejected one never ran
		t.Errorf("histogram counts add up to %d, want 3", chart)
	}

	text := html.UnescapeString(preBlock.FindStringSubmatch(fig)[1])
	if !strings.Contains(text, "(N=3)") || !strings.Contains(text, "p50") {
		t.Errorf("text block:\n%s", text)
	}

	for _, id := range []string{"outcomes", "classes", "codes", "recovery", "modes"} {
		if !strings.Contains(h.get("/statistics/tools/search", withCookies(session)).Body.String(), `id="`+id+`"`) {
			t.Errorf("detail page lacks the %s figure", id)
		}
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()

	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("%q is not a count: %v", s, err)
	}

	return n
}

func TestToolExportDownloadsTheExistingJSON(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	rec := h.get("/statistics/export/tools.json?chat=-100", withCookies(session))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="tool-stats-20260102-030405.json"`) ||
		rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("export = %d, %q, %q", rec.Code, rec.Header().Get("Content-Disposition"), rec.Header().Get("Content-Type"))
	}

	var doc struct {
		Schema  string `json:"schema"`
		Version int    `json:"version"`
		Scope   struct {
			Kind   string `json:"kind"`
			ChatID *int64 `json:"chat_id"`
		} `json:"scope"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("export is not JSON: %v", err)
	}

	if doc.Schema != statistics.ToolSchemaName || doc.Version != statistics.ToolSchemaVersion || doc.Scope.Kind != "chat" || doc.Scope.ChatID == nil || *doc.Scope.ChatID != -100 {
		t.Errorf("export envelope = %+v", doc)
	}

	body := h.get("/statistics/tools?chat=-100", withCookies(session)).Body.String()
	if !strings.Contains(body, `href="/statistics/export/tools.json?chat=-100"`) || !strings.Contains(body, `href="/statistics/reset/tools"`) {
		t.Error("the page does not link the export of the selection and the reset")
	}
}

func TestToolTabIsLinkedFromTheOtherStatisticsViews(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	for _, v := range statsViews {
		if !strings.Contains(h.get(v.path, withCookies(session)).Body.String(), `<a href="/statistics/tools">Tools</a>`) {
			t.Errorf("GET %s has no link to the tools view", v.path)
		}
	}
}

func TestToolsPageFoldsNeverUsedToolsBelowTheTable(t *testing.T) {
	h, _ := newStatsHarness(t, nil, seedTools)
	session := h.signIn()

	body := h.get("/statistics/tools", withCookies(session)).Body.String()
	fig := figureHTML(t, body, "tools")

	if !strings.Contains(fig, `<table class="table stats-table table--sticky-first">`) {
		t.Errorf("the tools table is not a sticky-first base table:\n%s", fig)
	}

	main, folded, ok := strings.Cut(fig, foldedMarker)
	if !ok {
		t.Fatalf("no folded <details> in the tools figure:\n%s", fig)
	}

	if strings.Contains(main, ">never<") || !strings.Contains(main, ">idle<") {
		t.Errorf("the unused tool must leave the main table and the advertised-unused one stay:\n%s", main)
	}

	for _, want := range []string{
		"<summary>1 tool never used in this selection</summary>", `href="/statistics/tools/never"`, "never advertised",
	} {
		if !strings.Contains(folded, want) {
			t.Errorf("the folded part lacks %q:\n%s", want, folded)
		}
	}

	// A figure that folds nothing prints no empty <details>.
	if strings.Contains(figureHTML(t, h.get("/statistics/tools?view=models", withCookies(session)).Body.String(), "models"), foldedMarker) {
		t.Error("the models table folds rows")
	}
}
