package stats

import (
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/statistics"
)

// Series classes of the attempt outcomes.
const (
	classSucceeded = classReact   // green
	classFailed    = classFailure // red
	classRejected  = classEffect  // orange
)

// toolChartRows bounds the rows of the attempts chart; the table lists every
// tool.
const toolChartRows = 40

// Tools answers "which tools does the model use, and which ones fail?": one
// table with a row per tool (every registered tool, with its zero-use flag),
// the attempts of each tool as a succeeded/failed/rejected bar, and the
// turns they were counted in. The same page compares generation models.
func Tools(snap statistics.ToolSnapshot, chats []int64, q ToolQuery) Page {
	p := Page{
		Key:     "tools",
		Title:   "Tools",
		Heading: "Which tools does the model use, and which ones fail?",
		Intro: "Counted once per conversation turn, from the authoritative record of the tool loop. " +
			"Utilization is the share of the turns that advertised a tool in which it was also called.",
		Notices: toolNotices(snap, q),
		SubTabs: toolSubTabs(q),
		Scope:   newToolScopeBar(snap, chats, q, toolsPath, toolHidden(q)),
	}

	switch {
	case !toolHasData(snap):
		p.Empty = toolEmptyMessage(q)
	case q.View == ToolsViewModels && q.ChatSet:
		p.Empty = "Model attribution is not kept per chat: clear the chat selection to compare generation models."
	case q.View == ToolsViewModels:
		p.Figures = append(p.Figures, toolModelsFigure(snap))
	default:
		p.Figures = append(p.Figures, toolTurnsFigure(snap), toolsFigure(snap, q))
	}

	return p
}

func toolSubTabs(q ToolQuery) []Tab {
	all, models := q, q
	all.View, models.View = ToolsViewAll, ToolsViewModels

	return []Tab{
		{Key: "all", Label: "All tools", Href: all.href(), Active: q.View == ToolsViewAll},
		{Key: "models", Label: "By model and mode", Href: models.href(), Active: q.View == ToolsViewModels},
	}
}

func modeLabel(mode string) string {
	if mode == "" {
		return ""
	}

	return strings.ToUpper(mode[:1]) + mode[1:]
}

// toolTurnsFigure is the turn-level context: how many turns, in how many of
// them a tool was called, and how the generation ended.
func toolTurnsFigure(snap statistics.ToolSnapshot) Figure {
	table := Table{
		Head: []string{"Mode", "Turns", "With tool calls", "Timed out", "Cancelled", "Generation failed"},
		Note: "Rates are shares of the mode's turns. A failed turn keeps its tool statistics. Final delivery failures are not counted here: the interaction statistics own them.",
	}

	for _, t := range snap.Turns {
		table.Rows = append(table.Rows, []string{
			modeLabel(t.Mode), num(t.Turns), ratio(t.TurnsWithCalls, t.Turns),
			ratio(t.RunFailures.Timeout, t.Turns), ratio(t.RunFailures.Cancelled, t.Turns), ratio(t.RunFailures.Generation, t.Turns),
		})
	}

	return Figure{
		ID: "turns", Title: "Turns", Note: "A turn is one conversation turn: explicit when someone addressed the bot, proactive when the bot joined in.",
		Table: &table,
	}.Seal()
}

// toolRowLabel is the name of a row; the overflow rows are tags, not tools.
func toolRowLabel(r statistics.ToolRowView) string {
	switch {
	case r.Tool != nil:
		return *r.Tool
	case r.Overflow == "unregistered":
		return "(unregistered names)"
	default:
		return "(other registered tools)"
	}
}

// toolFlags is the flags cell of a row. Under a chat selection the first two
// describe that selection only, and say so.
func toolFlags(r statistics.ToolRowView, scoped bool) string {
	var flags []string

	suffix := ""
	if scoped {
		suffix = " in this selection"
	}

	if r.NeverAdvertised {
		flags = append(flags, "never advertised"+suffix)
	}

	if r.AdvertisedUnused {
		flags = append(flags, "advertised, unused"+suffix)
	}

	if r.Tool != nil && !r.Registered {
		flags = append(flags, "no longer registered")
	}

	if len(flags) == 0 {
		return dash
	}

	return strings.Join(flags, ", ")
}

// toolStatCells are the columns the tools table and the per-model table
// share: advertised turns, utilization, attempts, the outcomes, recovery and
// two latency percentiles.
func toolStatCells(s statistics.ToolStats) []string {
	return []string{
		num(s.Counters.AdvertisedTurns),
		ratio(s.Counters.AdvertisedInvokedTurns, s.Counters.AdvertisedTurns),
		num(s.Counters.Attempts),
		num(s.Counters.Succeeded), num(s.Counters.Failed), num(s.Counters.Rejected),
		ratio(s.Counters.RecoveredIdentityTurns, s.Counters.FailureIdentityTurns),
		percentileCell(s.Percentiles.P50), percentileCell(s.Percentiles.P90),
	}
}

// toolsFigure is the sortable table of every tool and, above it, the
// attempts of the tools that had any.
func toolsFigure(snap statistics.ToolSnapshot, q ToolQuery) Figure {
	rows := sortToolRows(snap.Tools, q)

	table := Table{
		Caption: "One row per tool",
		Note: "Succeeded counts valid empty results. Rejected calls never reached the tool: a name that is not registered, not advertised in the turn, or unavailable. " +
			"Recovery is the share of turns with an error in this tool in which a later call of it succeeded. " +
			"Latency covers executed calls and is approximated from a histogram; ≥ marks the open-ended last bin. " +
			"“—” means there is nothing to divide by.",
	}

	for _, c := range toolColumns {
		table.Head = append(table.Head, c.label)
		table.Sorts = append(table.Sorts, toolSortLink(c, q))
	}

	for _, r := range rows {
		cells := append([]string{toolRowLabel(r)}, toolStatCells(r.ToolStats)...)
		cells = append(cells, toolFlags(r, q.ChatSet))

		link := ""
		if r.Tool != nil {
			link = q.detailHref(*r.Tool)
		}

		if toolNeverUsed(r) {
			table.Folded = append(table.Folded, cells)
			table.FoldedLinks = append(table.FoldedLinks, link)

			continue
		}

		table.Rows = append(table.Rows, cells)
		table.RowLinks = append(table.RowLinks, link)
	}

	if n := len(table.Folded); n > 0 {
		table.FoldedTitle = strconv.Itoa(n) + " " + pluralTools(n) + " never used in this selection"
	}

	fig := Figure{
		ID: "tools", Title: "Tools",
		Note:  "Every registered tool is listed; the ones never advertised and never called in this selection are folded below the table. The bar splits a tool's attempts, scaled to its own total; the table has the numbers.",
		Table: &table,
	}

	var stacked []StackedInput

	for _, r := range snap.Tools { // the chart keeps the default order: most attempts first
		if r.Counters.Attempts == 0 || len(stacked) == toolChartRows {
			continue
		}

		stacked = append(stacked, StackedInput{
			Label: toolRowLabel(r), Detail: attemptsText(r.Counters.Attempts),
			Segments: []SegmentInput{
				{Label: "Succeeded", Count: r.Counters.Succeeded, Class: classSucceeded},
				{Label: "Failed", Count: r.Counters.Failed, Class: classFailed},
				{Label: "Rejected", Count: r.Counters.Rejected, Class: classRejected},
			},
		})
	}

	if len(stacked) > 0 {
		s := NewStackedBars(stacked)
		fig.Stacked = &s
	}

	if used := countUsed(snap.Tools); used > toolChartRows {
		fig.Caveats = append(fig.Caveats, "The chart shows the "+num(toolChartRows)+" tools with the most attempts; the table lists all of them.")
	}

	return fig.Seal()
}

// toolNeverUsed marks a row without any advertised turn and any attempt: it
// has nothing to compare, so the page folds it away. A tool that was
// advertised but never called stays in the table: that is the finding.
func toolNeverUsed(r statistics.ToolRowView) bool {
	return r.Counters.AdvertisedTurns == 0 && r.Counters.Attempts == 0
}

func pluralTools(n int) string {
	if n == 1 {
		return "tool"
	}

	return "tools"
}

func attemptsText(n uint64) string {
	if n == 1 {
		return "1 attempt"
	}

	return num(n) + " attempts"
}

func countUsed(rows []statistics.ToolRowView) int {
	n := 0

	for _, r := range rows {
		if r.Counters.Attempts > 0 {
			n++
		}
	}

	return n
}

// toolSortLink is a header's link: a column starts in its natural direction,
// and a click on the column the table is sorted by reverses it.
func toolSortLink(c toolColumn, q ToolQuery) SortLink {
	if !c.sortable {
		return SortLink{}
	}

	link := q
	link.Sort = c.key
	link.Dir = "asc"

	if c.defaultDesc {
		link.Dir = "desc"
	}

	var state SortLink

	if q.Sort == c.key {
		desc := c.effectiveDesc(q.Dir)

		state.Dir = "ascending"
		link.Dir = "desc"

		if desc {
			state.Dir = "descending"
			link.Dir = "asc"
		}
	}

	state.Href = link.href() + "#tools"

	return state
}

// toolModelsFigure compares the generation models: turns, attempts and how
// the attempts ended, per model and mode.
func toolModelsFigure(snap statistics.ToolSnapshot) Figure {
	table := Table{
		Caption: "One row per generation model and mode",
		Head:    []string{"Model and mode", "Turns", "Attempts", "Succeeded", "Unsuccessful"},
		Note:    "Unsuccessful is failed plus rejected. Rates are shares of the row's attempts. The model is the one that generated the turn: the chat's override, otherwise the global generation model.",
	}

	var stacked []StackedInput

	for _, m := range snap.Models {
		label := modelRowLabel(m.Model) + " · " + m.Mode

		table.Rows = append(table.Rows, []string{
			label, num(m.Turns), num(m.Attempts), ratio(m.Succeeded, m.Attempts), ratio(m.Unsuccessful, m.Attempts),
		})

		stacked = append(stacked, StackedInput{
			Label: label, Detail: attemptsText(m.Attempts),
			Segments: []SegmentInput{
				{Label: "Succeeded", Count: m.Succeeded, Class: classSucceeded},
				{Label: "Unsuccessful", Count: m.Unsuccessful, Class: classFailed},
			},
		})
	}

	s := NewStackedBars(stacked)
	fig := Figure{
		ID: "models", Title: "Tool use by generation model",
		Note:  "The bars split each row's attempts, scaled to its own total. A turn without tool calls has no attempts: its row shows “—”.",
		Table: &table, Stacked: &s,
	}

	if !snap.ModelAttributionComplete {
		fig.Caveats = append(fig.Caveats, "The overflow row combines the models the collector folded together because it tracks a bounded number of models; it is not one model.")
	}

	return fig.Seal()
}

func modelRowLabel(model *string) string {
	if model == nil {
		return "Other models (overflow)"
	}

	if *model == "" {
		return "(not set)"
	}

	return *model
}
