package stats

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

func toolRowNames(tb *Table) []string {
	var out []string
	for _, r := range tb.Rows {
		out = append(out, r[0])
	}

	return out
}

// toolFoldedNames are the labels of the rows folded below the table.
func toolFoldedNames(tb *Table) []string {
	var out []string
	for _, r := range tb.Folded {
		out = append(out, r[0])
	}

	return out
}

func toolsTable(t *testing.T, p Page) *Table {
	t.Helper()

	return figureByID(t, p, "tools").Table
}

func TestParseToolQuery(t *testing.T) {
	cases := []struct {
		name string
		in   url.Values
		want ToolQuery
	}{
		{"empty", url.Values{}, ToolQuery{}},
		{"chat", url.Values{"chat": {"-1001"}}, ToolQuery{Chat: -1001, ChatSet: true}},
		{"private chat is ignored", url.Values{"chat": {"555"}}, ToolQuery{}},
		{"bad chat", url.Values{"chat": {"x"}}, ToolQuery{}},
		{"models view", url.Values{"view": {"models"}}, ToolQuery{View: "models"}},
		{"unknown view", url.Values{"view": {"zzz"}}, ToolQuery{}},
		{"sort", url.Values{"sort": {"attempts"}, "dir": {"asc"}}, ToolQuery{Sort: "attempts", Dir: "asc"}},
		{"unknown sort column", url.Values{"sort": {"password"}, "dir": {"asc"}}, ToolQuery{}},
		{"unknown direction", url.Values{"sort": {"tool"}, "dir": {"sideways"}}, ToolQuery{Sort: "tool"}},
		{"profile and model do not apply", url.Values{"profile": {"talk_low"}, "model": {"m"}}, ToolQuery{}},
	}

	for _, c := range cases {
		if got := ParseToolQuery(c.in); got != c.want {
			t.Errorf("%s: ParseToolQuery = %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestToolsTableRowsAndFlags(t *testing.T) {
	p := Tools(toolSnap(t), nil, ToolQuery{})
	tb := toolsTable(t, p)

	wantHead := []string{"Tool", "Advertised turns", "Utilization", "Attempts", "Succeeded", "Failed", "Rejected", "Recovery", "p50", "p90", "Flags"}
	if strings.Join(tb.Head, "|") != strings.Join(wantHead, "|") {
		t.Fatalf("head = %v", tb.Head)
	}

	byName := func(name string) []string { return rowOf(t, tb, name) }

	// search: advertised in 3 turns, called in 2 of them (turn 3's call was rejected),
	// 4 attempts = 2 succeeded + 1 failed + 1 rejected; of the 2 turns with an error 1 was followed by a success.
	search := byName("search")
	if search[1] != "3" || search[3] != "4" || search[4] != "2" || search[5] != "1" || search[6] != "1" {
		t.Errorf("search row = %v", search)
	}

	if !strings.HasSuffix(search[2], "(2/3)") || search[7] != "50.0% (1/2)" || search[10] != "—" {
		t.Errorf("search utilization/recovery/flags = %v", search)
	}

	// Registered but never advertised, advertised but never called, gone from the catalog.
	if f := byName("never")[10]; f != "never advertised" {
		t.Errorf("never flags = %q", f)
	}

	if f := byName("idle")[10]; f != "advertised, unused" {
		t.Errorf("idle flags = %q", f)
	}

	if f := byName("legacy")[10]; f != "advertised, unused, no longer registered" {
		t.Errorf("legacy flags = %q", f)
	}

	// The hallucinated names row is a tag, never a name, and is not "registered".
	ghost := byName("(unregistered names)")
	if ghost[3] != "1" || ghost[6] != "1" || ghost[10] != "never advertised" {
		t.Errorf("unregistered row = %v", ghost)
	}

	// A rate over nothing is a dash, never 0%.
	never := byName("never")
	for _, i := range []int{2, 7, 8, 9} {
		if never[i] != "—" {
			t.Errorf("never[%d] = %q, want —", i, never[i])
		}
	}

	// Default order is the snapshot's: attempts descending.
	if got := toolRowNames(tb)[0]; got != "search" {
		t.Errorf("first row = %q", got)
	}
}

func TestToolsTableLinksOnlyTrackedTools(t *testing.T) {
	tb := toolsTable(t, Tools(toolSnap(t), nil, ToolQuery{Chat: -100, ChatSet: true}))

	for i, r := range tb.Rows {
		link := tb.LinkAt(i)

		switch r[0] {
		case "(unregistered names)", "(other registered tools)":
			if link != "" {
				t.Errorf("%s must not link to a detail page, got %q", r[0], link)
			}
		case "search":
			if link != "/statistics/tools/search?chat=-100" {
				t.Errorf("search link = %q", link)
			}
		}
	}
}

func TestToolsSortingIsServerSideWithAWhitelist(t *testing.T) {
	snap := toolSnap(t)

	order := func(q ToolQuery) string { return strings.Join(toolRowNames(toolsTable(t, Tools(snap, nil, q))), ",") }

	byAttempts := order(ToolQuery{})
	if byAttempts != order(ToolQuery{Sort: "attempts", Dir: "desc"}) {
		t.Error("attempts descending is the default order")
	}

	// An unknown column is rejected by the parser, and falls back to the default order.
	if got := order(ParseToolQuery(url.Values{"sort": {"nonsense"}})); got != byAttempts {
		t.Errorf("unknown column order = %s, want %s", got, byAttempts)
	}

	names := strings.Split(order(ToolQuery{Sort: "tool", Dir: "asc"}), ",")
	// Named tools alphabetically, the tag rows last; "never" is folded below the table.
	if strings.Join(names, ",") != "fetch,idle,legacy,search,(unregistered names)" {
		t.Errorf("by name asc = %v", names)
	}

	names = strings.Split(order(ToolQuery{Sort: "tool", Dir: "desc"}), ",")
	if names[0] != "search" || names[len(names)-1] != "(unregistered names)" {
		t.Errorf("by name desc = %v (tag rows stay last)", names)
	}

	// Rates without a denominator sort last in both directions.
	for _, dir := range []string{"asc", "desc"} {
		got := strings.Split(order(ToolQuery{Sort: "utilization", Dir: dir}), ",")
		if got[len(got)-1] == "search" || got[len(got)-1] == "fetch" {
			t.Errorf("utilization %s: a tool with a rate sorts last: %v", dir, got)
		}
	}

	// Both tools with a rate come first; the tag row has none and sorts last
	// ("never" has none either, but it is folded away from this table).
	got := strings.Split(order(ToolQuery{Sort: "utilization", Dir: "desc"}), ",")
	if first := got[0] + "," + got[1]; first != "search,fetch" && first != "fetch,search" {
		t.Errorf("utilization desc = %v", got)
	}

	if last := got[len(got)-1]; last != "(unregistered names)" {
		t.Errorf("row without a rate = %q, want it last: %v", last, got)
	}

	// Ties keep the default order, so the table never shuffles between
	// reloads: only "search" has a failed call, and the rows with none
	// (equal sort keys) stay in the default order, ahead of it.
	var wantTies []string

	for _, n := range strings.Split(byAttempts, ",") {
		if n != "search" {
			wantTies = append(wantTies, n)
		}
	}

	wantTies = append(wantTies, "search")

	if got := order(ToolQuery{Sort: "failed", Dir: "asc"}); got != strings.Join(wantTies, ",") {
		t.Errorf("failed asc = %s, want ties in input order: %s", got, strings.Join(wantTies, ","))
	}
}

// A tool that was neither advertised nor called is folded below the table;
// one that was advertised but never called stays in it (that is the finding).
func TestToolsFoldsNeverUsedToolsButKeepsAdvertisedUnused(t *testing.T) {
	p := Tools(toolSnap(t), nil, ToolQuery{})
	tb := toolsTable(t, p)

	if got := strings.Join(toolRowNames(tb), ","); got != "search,fetch,(unregistered names),idle,legacy" {
		t.Errorf("used rows = %s", got)
	}

	if got := strings.Join(toolFoldedNames(tb), ","); got != "never" {
		t.Errorf("folded rows = %s", got)
	}

	if tb.FoldedTitle != "1 tool never used in this selection" {
		t.Errorf("summary = %q", tb.FoldedTitle)
	}

	items := tb.FoldedItems()
	if len(items) != 1 || items[0].Label != "never" || items[0].Note != "never advertised" || items[0].Href != "/statistics/tools/never" {
		t.Errorf("folded items = %+v", items)
	}

	// Under a chat selection the wording of the flag and the link follow it.
	scoped := Tools(toolCollector(t).ToolSnapshot(statistics.ChatScope(-200)), nil, ToolQuery{Chat: -200, ChatSet: true})

	stb := toolsTable(t, scoped)
	if got := strings.Join(toolFoldedNames(stb), ","); got != "never,fetch,idle" && got != "fetch,idle,never" && got != "idle,fetch,never" {
		t.Errorf("scoped folded rows = %s", got)
	}

	if stb.FoldedTitle != "3 tools never used in this selection" {
		t.Errorf("scoped summary = %q", stb.FoldedTitle)
	}

	for _, it := range stb.FoldedItems() {
		if it.Note != "never advertised in this selection" || !strings.HasSuffix(it.Href, "?chat=-200") {
			t.Errorf("scoped folded item = %+v", it)
		}
	}
}

func TestToolsFoldedRowsAreSortedWithinTheirOwnPart(t *testing.T) {
	// Every tool of this catalog is unused except one: the folded part has
	// several rows to order.
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	c.SetToolCatalog([]string{"zeta", "alpha", "mid", "used"})
	c.RecordToolTurn(statistics.ToolTurnObservation{
		Epoch: c.ToolEpoch(), ChatID: -100, Mode: statistics.ToolModeExplicit, GenerationModel: "m",
		Advertised: []string{"used"}, Calls: []statistics.ToolCallObservation{toolOK("used", time.Millisecond)},
	})

	snap := c.ToolSnapshot(statistics.GlobalScope())

	for dir, want := range map[string]string{"asc": "alpha,mid,zeta", "desc": "zeta,mid,alpha"} {
		tb := toolsTable(t, Tools(snap, nil, ToolQuery{Sort: "tool", Dir: dir}))

		if got := strings.Join(toolRowNames(tb), ","); got != "used" {
			t.Errorf("%s: used rows = %s", dir, got)
		}

		if got := strings.Join(toolFoldedNames(tb), ","); got != want {
			t.Errorf("%s: folded rows = %s, want %s", dir, got, want)
		}
	}

	// The default order (no sort) keeps the snapshot's own order inside the part.
	def := toolsTable(t, Tools(snap, nil, ToolQuery{}))
	if len(def.Folded) != 3 || def.FoldedTitle != "3 tools never used in this selection" {
		t.Errorf("default folded = %v / %q", def.Folded, def.FoldedTitle)
	}
}

func TestToolsDataAsTextListsEveryToolIncludingTheFoldedOnes(t *testing.T) {
	fig := figureByID(t, Tools(toolSnap(t), nil, ToolQuery{}), "tools")

	lines := map[string]bool{}
	for _, l := range strings.Split(fig.Text, "\n") {
		lines[strings.Join(strings.Fields(l), " ")] = true
	}

	all := append(append([][]string(nil), fig.Table.Rows...), fig.Table.Folded...)
	if len(all) != 6 || len(fig.Table.Folded) != 1 {
		t.Fatalf("rows %d, folded %d", len(all), len(fig.Table.Folded))
	}

	for _, r := range all {
		if line := strings.Join(strings.Fields(strings.Join(r, " ")), " "); !lines[line] {
			t.Errorf("row %v is not a line of the text block:\n%s", r, fig.Text)
		}
	}

	if !strings.Contains(fig.Text, "never") {
		t.Errorf("the folded tool is missing from the text block:\n%s", fig.Text)
	}
}

func TestTableDenseFromLongTables(t *testing.T) {
	short := Table{Rows: make([][]string, denseRows)}
	if short.Dense() {
		t.Error("a table of denseRows rows is not dense")
	}

	if !(Table{Rows: make([][]string, denseRows-3), Folded: make([][]string, 4)}).Dense() {
		t.Error("folded rows count towards the length")
	}
}

func TestToolsSortHeadersLinkAndAnnounceTheDirection(t *testing.T) {
	p := Tools(toolSnap(t), nil, ToolQuery{Chat: -100, ChatSet: true, Sort: "attempts", Dir: "desc"})
	tb := toolsTable(t, p)

	attempts := tb.SortAt(3)
	if attempts.Dir != "descending" || attempts.Href != "/statistics/tools?chat=-100&dir=asc&sort=attempts#tools" {
		t.Errorf("attempts header = %+v", attempts)
	}

	// A column that is not sorted by yet starts in its natural direction.
	if h := tb.SortAt(0); h.Dir != "" || !strings.Contains(h.Href, "dir=asc&sort=tool") {
		t.Errorf("tool header = %+v", h)
	}

	if h := tb.SortAt(1); !strings.Contains(h.Href, "dir=desc&sort=advertised") {
		t.Errorf("advertised header = %+v", h)
	}

	// Flags are not sortable.
	if h := tb.SortAt(10); h.Href != "" {
		t.Errorf("flags header = %+v", h)
	}
}

func TestToolsFigureTextCarriesEveryCellAndTheChartMatches(t *testing.T) {
	p := Tools(toolSnap(t), nil, ToolQuery{})
	fig := figureByID(t, p, "tools")

	for _, r := range fig.Table.Rows {
		line := strings.Join(strings.Fields(strings.Join(r, " ")), " ")

		var found bool

		for _, l := range strings.Split(fig.Text, "\n") {
			if strings.Join(strings.Fields(l), " ") == line {
				found = true
			}
		}

		if !found {
			t.Errorf("row %v is not a line of the text block:\n%s", r, fig.Text)
		}
	}

	if fig.Stacked == nil {
		t.Fatal("no stacked attempts chart")
	}

	for _, row := range fig.Stacked.Rows {
		tr := rowOf(t, fig.Table, row.Label)
		counts := map[string]string{}

		for _, s := range row.Segments {
			counts[s.Label] = num(s.Count)
		}

		if counts["Succeeded"] != tr[4] || counts["Failed"] != tr[5] || counts["Rejected"] != tr[6] {
			t.Errorf("%s: chart %v vs table %v", row.Label, counts, tr[4:7])
		}

		if row.Total != mustUint(t, tr[3]) {
			t.Errorf("%s: chart total %d vs attempts %s", row.Label, row.Total, tr[3])
		}
	}

	// Only tools with attempts are drawn (a zero-use tool has nothing to stack).
	for _, row := range fig.Stacked.Rows {
		if row.Total == 0 {
			t.Errorf("zero-attempt row %q in the chart", row.Label)
		}
	}
}

func mustUint(t *testing.T, s string) uint64 {
	t.Helper()

	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		t.Fatalf("%q is not a count: %v", s, err)
	}

	return n
}

func TestToolsEmptySnapshotSaysSo(t *testing.T) {
	p := Tools(emptyToolSnap(), nil, ToolQuery{})
	if p.Empty == "" || len(p.Figures) != 0 {
		t.Fatalf("empty page = %+v", p)
	}

	// A registered catalog without any turn is still an empty period.
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	c.SetToolCatalog([]string{"a", "b"})

	if p := Tools(c.ToolSnapshot(statistics.GlobalScope()), nil, ToolQuery{}); p.Empty == "" || len(p.Figures) != 0 {
		t.Errorf("catalog-only page = %+v", p)
	}

	// A narrowed selection with nothing must not claim the dataset is empty.
	narrowed := Tools(emptyToolSnap(), nil, ToolQuery{Chat: -9, ChatSet: true})
	if !strings.Contains(narrowed.Empty, "selected chat") {
		t.Errorf("narrowed empty message = %q", narrowed.Empty)
	}
}

func TestToolsSummaryFigureCarriesTurnsByMode(t *testing.T) {
	p := Tools(toolSnap(t), nil, ToolQuery{})
	tb := figureByID(t, p, "turns").Table

	explicit := rowOf(t, tb, "Explicit")
	proactive := rowOf(t, tb, "Proactive")

	// Head: Mode, Turns, With tool calls, Timed out, Cancelled, Generation failed.
	if explicit[1] != "4" || explicit[2] != "75.0% (3/4)" || proactive[1] != "1" || proactive[2] != "100.0% (1/1)" {
		t.Errorf("explicit = %v, proactive = %v", explicit, proactive)
	}

	// No failed turns: the rate is a real 0%, not a dash.
	if explicit[3] != "0.0% (0/4)" {
		t.Errorf("explicit timeouts = %q", explicit[3])
	}

	// A mode without turns has no rates.
	none := Tools(func() statistics.ToolSnapshot {
		c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
		c.RecordToolTurn(statistics.ToolTurnObservation{Epoch: c.ToolEpoch(), ChatID: -1, GenerationModel: "m", Advertised: []string{"a"}})

		return c.ToolSnapshot(statistics.GlobalScope())
	}(), nil, ToolQuery{})

	if r := rowOf(t, figureByID(t, none, "turns").Table, "Proactive"); r[2] != "—" || r[3] != "—" {
		t.Errorf("proactive row without turns = %v", r)
	}
}

func TestToolsModelsViewIsGlobalOnly(t *testing.T) {
	p := Tools(toolSnap(t), nil, ToolQuery{View: "models"})
	fig := figureByID(t, p, "models")

	if len(fig.Table.Rows) != 2 || fig.Stacked == nil {
		t.Fatalf("models figure = %+v", fig)
	}

	m1 := rowOf(t, fig.Table, "m1 · explicit")
	// Head: Model and mode, Turns, Attempts, Succeeded, Unsuccessful.
	if m1[1] != "4" || m1[2] != "5" || m1[3] != "80.0% (4/5)" || m1[4] != "20.0% (1/5)" {
		t.Errorf("m1 row = %v", m1)
	}

	// Per-chat statistics carry no model dimension.
	chat := Tools(toolCollector(t).ToolSnapshot(statistics.ChatScope(-100)), nil, ToolQuery{Chat: -100, ChatSet: true, View: "models"})
	if !strings.Contains(chat.Empty, "per chat") || len(chat.Figures) != 0 {
		t.Errorf("chat-scoped models page = empty %q, %d figures", chat.Empty, len(chat.Figures))
	}

	if len(p.SubTabs) != 2 || !p.SubTabs[1].Active {
		t.Errorf("sub tabs = %+v", p.SubTabs)
	}
}

func TestToolsScopeBarListsGroupChatsOnly(t *testing.T) {
	c := toolCollector(t)
	p := Tools(c.ToolSnapshot(statistics.GlobalScope()), c.ToolChats(), ToolQuery{})

	if p.Scope == nil || len(p.Scope.Profiles) != 0 || len(p.Scope.Models) != 0 {
		t.Fatalf("scope bar = %+v", p.Scope)
	}

	var values []string
	for _, ch := range p.Scope.Chats {
		values = append(values, ch.Value)
	}

	if strings.Join(values, ",") != ",-200,-100" && strings.Join(values, ",") != ",-100,-200" {
		t.Errorf("chat choices = %v (555 is a private chat and is never offered)", values)
	}

	for _, ch := range p.Scope.Chats {
		if strings.Contains(ch.Value+ch.Label, "555") {
			t.Errorf("private chat leaked into the scope bar: %+v", ch)
		}
	}
}

func TestToolsNoticesDiscloseWhatTheBoundsOmit(t *testing.T) {
	snap := toolSnap(t)
	snap.PerChatComplete = false
	snap.ModelAttributionComplete = false
	snap.Catalog = statistics.ToolCatalogInfo{Size: 130, Tracked: 128, Omitted: 2}
	snap.UntrackedSelection = "no tracked observations match this chat"
	snap.Persistence.State = statistics.PersistWriteFailing

	p := Tools(snap, nil, ToolQuery{})
	all := strings.Join(p.Notices, "\n")

	for _, want := range []string{"per-chat attribution", "model attribution", "2 registered tools", "No tracked observations match this chat", "Saving statistics is failing"} {
		if !strings.Contains(strings.ToLower(all), strings.ToLower(want)) {
			t.Errorf("notices lack %q:\n%s", want, all)
		}
	}
}

func TestToolDetailShowsOutcomesErrorsAndLatency(t *testing.T) {
	snap := toolSnap(t)

	p, ok := ToolDetail(snap, snap, nil, ToolQuery{}, "search")
	if !ok {
		t.Fatal("search has a detail page")
	}

	if !strings.Contains(p.Heading, "search") {
		t.Errorf("heading = %q", p.Heading)
	}

	outcomes := figureByID(t, p, "outcomes")
	if r := rowOf(t, outcomes.Table, "Succeeded"); r[1] != "2" || r[3] != "50.0% (2/4)" {
		t.Errorf("succeeded = %v", r)
	}

	if r := rowOf(t, outcomes.Table, "Rejected before running"); r[1] != "1" || r[3] != "25.0% (1/4)" {
		t.Errorf("rejected = %v", r)
	}

	classes := figureByID(t, p, "classes")
	// 1 failed + 1 rejected: invalid_arguments 1, unavailable 1.
	if r := rowOf(t, classes.Table, "invalid_arguments"); r[1] != "1" || r[3] != "50.0% (1/2)" {
		t.Errorf("invalid_arguments = %v", r)
	}

	codes := figureByID(t, p, "codes")
	if r := rowOf(t, codes.Table, "bad_args"); r[1] != "1" {
		t.Errorf("bad_args = %v", r)
	}

	lat := figureByID(t, p, "latency")
	if len(lat.Hists) != 1 || lat.Hists[0].Total != 3 || !strings.Contains(lat.Text, "p50") || !strings.Contains(lat.Text, "Bin") {
		t.Errorf("latency figure = %+v", lat)
	}

	if rec := figureByID(t, p, "recovery"); rowOf(t, rec.Table, "Recovered after an error")[3] != "50.0% (1/2)" {
		t.Errorf("recovery = %v", rec.Table.Rows)
	}

	// The tool was called by two models/modes: it is compared per model.
	by := figureByID(t, p, "by-model")
	if len(by.Table.Rows) != 2 {
		t.Errorf("by-model rows = %v", by.Table.Rows)
	}
}

func TestToolDetailOfAnUnusedToolHasDashesNotZeroRates(t *testing.T) {
	snap := toolSnap(t)

	p, ok := ToolDetail(snap, snap, nil, ToolQuery{}, "never")
	if !ok {
		t.Fatal("a catalog tool without use has a detail page")
	}

	outcomes := figureByID(t, p, "outcomes")
	if r := rowOf(t, outcomes.Table, "Succeeded"); r[3] != "—" {
		t.Errorf("succeeded rate = %q, want —", r[3])
	}

	for _, id := range []string{"classes", "codes", "by-model"} {
		for _, f := range p.Figures {
			if f.ID == id {
				t.Errorf("figure %q is drawn for a tool without calls", id)
			}
		}
	}

	if !strings.Contains(strings.Join(p.Notices, " "), "never advertised") {
		t.Errorf("notices = %v", p.Notices)
	}
}

func TestToolDetailOfAnUnknownToolIsNotFound(t *testing.T) {
	snap := toolSnap(t)

	for _, name := range []string{"nope", "", "other_registered", "unregistered", "ghost"} {
		if _, ok := ToolDetail(snap, snap, nil, ToolQuery{}, name); ok {
			t.Errorf("%q has no detail page", name)
		}
	}

	if _, ok := ToolDetail(snap, snap, nil, ToolQuery{}, "legacy"); !ok {
		t.Error("a tool with data that is no longer registered still has a detail page")
	}
}

func TestToolDetailInAChatWithoutTheToolSaysSo(t *testing.T) {
	c := toolCollector(t)
	global := c.ToolSnapshot(statistics.GlobalScope())
	scoped := c.ToolSnapshot(statistics.ChatScope(-200))

	// "legacy" has rows only in chat -100.
	p, ok := ToolDetail(global, scoped, nil, ToolQuery{Chat: -200, ChatSet: true}, "legacy")
	if !ok {
		t.Fatal("legacy exists globally")
	}

	if !strings.Contains(p.Empty, "selected chat") {
		t.Errorf("empty = %q", p.Empty)
	}
}

func TestToolDetailEscapesNothingItself(t *testing.T) {
	// The heading carries the raw name; html/template escapes it on output.
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	c.SetToolCatalog([]string{`<b>x</b>`})
	snap := c.ToolSnapshot(statistics.GlobalScope())

	p, ok := ToolDetail(snap, snap, nil, ToolQuery{}, `<b>x</b>`)
	if !ok || !strings.Contains(p.Heading, `<b>x</b>`) {
		t.Fatalf("heading = %q ok=%v", p.Heading, ok)
	}
}

// Under a chat selection the flags describe that selection, not the whole
// observation period.
func TestToolFlagsUnderAChatSelectionSayInThisSelection(t *testing.T) {
	c := toolCollector(t)
	scoped := c.ToolSnapshot(statistics.ChatScope(-200))
	q := ToolQuery{Chat: -200, ChatSet: true}

	tb := toolsTable(t, Tools(scoped, nil, q))
	for name, want := range map[string]string{
		"fetch":  "never advertised in this selection",
		"idle":   "never advertised in this selection",
		"search": "—",
	} {
		if got := rowOf(t, tb, name)[10]; got != want {
			t.Errorf("%s flags = %q, want %q", name, got, want)
		}
	}

	// The unscoped table keeps the plain wording.
	if f := rowOf(t, toolsTable(t, Tools(toolSnap(t), nil, ToolQuery{})), "never")[10]; f != "never advertised" {
		t.Errorf("unscoped flags = %q", f)
	}

	// Advertised but unused, in a chat where it was advertised and not called.
	scoped100 := c.ToolSnapshot(statistics.ChatScope(-100))
	tb = toolsTable(t, Tools(scoped100, nil, ToolQuery{Chat: -100, ChatSet: true}))

	if f := rowOf(t, tb, "idle")[10]; f != "advertised, unused in this selection" {
		t.Errorf("idle flags in chat -100 = %q", f)
	}

	// "no longer registered" is a fact about the catalog, not the selection.
	if f := rowOf(t, tb, "legacy")[10]; f != "advertised, unused in this selection, no longer registered" {
		t.Errorf("legacy flags in chat -100 = %q", f)
	}
}

func TestToolDetailNoticesUnderAChatSelection(t *testing.T) {
	c := toolCollector(t)
	global := c.ToolSnapshot(statistics.GlobalScope())
	scoped := c.ToolSnapshot(statistics.ChatScope(-200))
	q := ToolQuery{Chat: -200, ChatSet: true}

	// fetch is registered and was advertised elsewhere, not in this chat.
	p, ok := ToolDetail(global, scoped, nil, q, "fetch")
	if !ok {
		t.Fatal("fetch exists")
	}

	notes := strings.Join(p.Notices, " | ")
	if !strings.Contains(notes, "never advertised in this selection") {
		t.Errorf("notices = %q, want the selection wording", notes)
	}

	if strings.Contains(notes, "observation period") || strings.Contains(notes, "no longer registered") {
		t.Errorf("notices = %q: a registered tool must not read as unregistered, nor the selection as the period", notes)
	}

	// A registered tool the selection has no row for is still registered.
	for _, name := range []string{"fetch", "idle", "never", "search"} {
		p, _ := ToolDetail(global, scoped, nil, q, name)
		if strings.Contains(strings.Join(p.Notices, " "), "no longer registered") {
			t.Errorf("%s: a registered tool is reported as no longer registered", name)
		}
	}

	// Unscoped, the period wording stays.
	p, _ = ToolDetail(global, global, nil, ToolQuery{}, "never")
	if !strings.Contains(strings.Join(p.Notices, " "), "never advertised in the observation period") {
		t.Errorf("unscoped notices = %v", p.Notices)
	}

	// An unregistered tool keeps its notice, taken from the global row.
	p, _ = ToolDetail(global, scoped, nil, q, "legacy")
	if !strings.Contains(strings.Join(p.Notices, " "), "no longer registered") {
		t.Errorf("legacy notices = %v", p.Notices)
	}
}

// Scheduled turns are a mode of their own on the tools pages: they show in the
// turns summary and in the tool's mode split, never folded into explicit.
func TestToolsPagesShowScheduledTurnsAsTheirOwnMode(t *testing.T) {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})
	c.RecordToolTurn(statistics.ToolTurnObservation{
		Epoch: c.ToolEpoch(), ChatID: -1, GenerationModel: "m", Mode: statistics.ToolModeScheduled, Advertised: []string{"a"},
		Calls: []statistics.ToolCallObservation{{Name: "a", Executed: true, Status: "ok"}},
	})
	snap := c.ToolSnapshot(statistics.GlobalScope())

	turns := figureByID(t, Tools(snap, nil, ToolQuery{}), "turns").Table
	if scheduled := rowOf(t, turns, "Scheduled"); scheduled[1] != "1" {
		t.Errorf("scheduled turns row = %v", scheduled)
	}
	if explicit := rowOf(t, turns, "Explicit"); explicit[1] != "0" {
		t.Errorf("a scheduled turn must not count as explicit: %v", explicit)
	}

	detail, ok := ToolDetail(snap, snap, nil, ToolQuery{}, "a")
	if !ok {
		t.Fatal("tool a has a detail page")
	}
	modes := figureByID(t, detail, "modes").Table
	if scheduled := rowOf(t, modes, "Scheduled"); scheduled[2] != "1" {
		t.Errorf("scheduled attempts row = %v", scheduled)
	}
	if explicit := rowOf(t, modes, "Explicit"); explicit[2] != "0" {
		t.Errorf("explicit attempts row = %v", explicit)
	}
}
