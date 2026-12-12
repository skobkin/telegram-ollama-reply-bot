package stats

import (
	"net/url"

	"telegram-ollama-reply-bot/internal/statistics"
)

// ToolDetail is the page of one tool: how its attempts ended, why they
// failed, whether it recovered, how long it took, and how the models
// compare. global is the unfiltered snapshot (a tool exists if it has a row
// there: a usage row, or a catalog entry), scoped the snapshot under the
// selection. ok is false for a tool that is not in global.
func ToolDetail(global, scoped statistics.ToolSnapshot, chats []int64, q ToolQuery, name string) (page Page, ok bool) {
	globalRow, found := findToolRow(global, name)
	if !found {
		return Page{}, false
	}

	row, inScope := findToolRow(scoped, name)

	// Whether the tool is registered is a fact about the catalog, not the
	// selection: a tool without a row in the selection is no "unregistered"
	// zero row.
	row.Registered = globalRow.Registered

	p := Page{
		Key:     "tools",
		Title:   "Tool " + name,
		Heading: "How is the tool “" + name + "” doing?",
		Notices: toolNotices(scoped, q),
		Scope:   newToolScopeBar(scoped, chats, q, toolsPath+"/"+url.PathEscape(name), nil),
		Links:   []Link{{Label: "All tools", Href: ToolQuery{Chat: q.Chat, ChatSet: q.ChatSet}.href()}},
	}

	if !inScope {
		// Nothing was observed in the selection, so its flags say nothing.
		row.NeverAdvertised, row.AdvertisedUnused = false, false
	}

	p.Notices = append(p.Notices, toolFlagNotices(row, q.ChatSet)...)

	if !inScope {
		p.Empty = "This tool has no calls or advertisements in the selected chat."

		return p, true
	}

	p.Figures = toolDetailFigures(row, q)

	return p, true
}

func findToolRow(snap statistics.ToolSnapshot, name string) (statistics.ToolRowView, bool) {
	if name == "" {
		return statistics.ToolRowView{}, false
	}

	for _, r := range snap.Tools {
		if r.Tool != nil && *r.Tool == name {
			return r, true
		}
	}

	return statistics.ToolRowView{}, false
}

// toolFlagNotices explains a row's flags. Under a chat selection they
// describe that selection only, so they say so.
func toolFlagNotices(r statistics.ToolRowView, scoped bool) []string {
	var notes []string

	where := "in the observation period"
	if scoped {
		where = "in this selection"
	}

	if r.NeverAdvertised {
		notes = append(notes, "This tool was never advertised "+where+" (for example, a decision tool without System One).")
	}

	if r.AdvertisedUnused {
		notes = append(notes, "This tool was advertised but never called "+where+".")
	}

	if !r.Registered {
		notes = append(notes, "This tool is no longer registered; its statistics stay until the next reset.")
	}

	return notes
}

func toolDetailFigures(r statistics.ToolRowView, q ToolQuery) []Figure {
	c := r.Counters
	failedOrRejected := c.Failed + c.Rejected

	var figs []Figure

	figs = append(figs,
		RateFigure("advertising", "Advertised and invoked",
			"Utilization is the share of the turns that advertised the tool in which it was also called. A call to a tool that was not advertised is an attempt but does not count towards it.",
			[]RateRow{
				{Label: "Turns advertising the tool", Count: c.AdvertisedTurns, Class: classNeutral},
				{Label: "Advertised and invoked", Count: c.AdvertisedInvokedTurns, Of: "turns advertising the tool", Den: c.AdvertisedTurns, Class: classSucceeded},
				{Label: "Turns invoking the tool", Count: c.InvokedTurns, Class: classNeutral},
			}),
		RateFigure("outcomes", "How did the attempts end?",
			"Each rate is a share of the attempts. Rejected calls never reached the tool; failed ones ran and returned an error.",
			[]RateRow{
				{Label: "Succeeded", Count: c.Succeeded, Of: "attempts", Den: c.Attempts, Class: classSucceeded},
				{Label: "Failed", Count: c.Failed, Of: "attempts", Den: c.Attempts, Class: classFailed},
				{Label: "Rejected before running", Count: c.Rejected, Of: "attempts", Den: c.Attempts, Class: classRejected},
				{Label: "Succeeded with an empty result", Count: c.SucceededEmpty, Of: "succeeded", Den: c.Succeeded, Class: classSucceeded},
			}),
	)

	if c.Rejected > 0 {
		figs = append(figs, RateFigure("rejections", "Why were calls rejected?",
			"Each rate is a share of the rejected calls.",
			[]RateRow{
				{Label: "Name not registered", Count: r.Rejections.NotRegistered, Of: "rejected calls", Den: c.Rejected, Class: classRejected},
				{Label: "Not advertised in the turn", Count: r.Rejections.NotAdvertised, Of: "rejected calls", Den: c.Rejected, Class: classRejected},
				{Label: "Unavailable", Count: r.Rejections.Unavailable, Of: "rejected calls", Den: c.Rejected, Class: classRejected},
			}))
	}

	if failedOrRejected > 0 {
		figs = append(figs, toolErrorFigures(r, failedOrRejected)...)
	}

	if c.FailureIdentityTurns > 0 || c.Retries > 0 {
		figs = append(figs, RateFigure("recovery", "Did the tool recover after an error?",
			"Observable later calls of the same tool in the same turn; this makes no claim about the model's reasoning.",
			[]RateRow{
				{Label: "Turns with an error", Count: c.FailureIdentityTurns, Class: classFailed},
				{Label: "Recovered after an error", Count: c.RecoveredIdentityTurns, Of: "turns with an error", Den: c.FailureIdentityTurns, Class: classSucceeded},
				{Label: "Calls repeated after an error", Count: c.Retries, Class: classNeutral},
				{Label: "Repeated calls that succeeded", Count: c.RecoveredCalls, Of: "repeated calls", Den: c.Retries, Class: classSucceeded},
			}))
	}

	if e := r.SideEffects; e.Confirmed+e.NotApplied+e.Unknown > 0 {
		total := e.Confirmed + e.NotApplied + e.Unknown

		figs = append(figs, RateFigure("effects", "Side effects",
			"For tools that change something. A confirmed effect is never erased by a later failure of the turn.",
			[]RateRow{
				{Label: "Confirmed", Count: e.Confirmed, Of: "side-effecting calls", Den: total, Class: classSucceeded},
				{Label: "Not applied", Count: e.NotApplied, Of: "side-effecting calls", Den: total, Class: classNeutral},
				{Label: "Unknown", Count: e.Unknown, Of: "side-effecting calls", Den: total, Class: classRejected},
			}))
	}

	if c.PreparationReduced+c.PreparationFailed+c.RepeatsAfterPrepFailure+c.StatusUnrecognized > 0 {
		figs = append(figs, RateFigure("preparation", "Results handed to the model",
			"Preparing the result for the model is counted apart from how the call ended, and does not claim it was delivered.",
			[]RateRow{
				{Label: "Result reduced to fit", Count: c.PreparationReduced, Class: classRejected},
				{Label: "Result preparation failed", Count: c.PreparationFailed, Class: classFailed},
				{Label: "Calls repeated after a preparation failure", Count: c.RepeatsAfterPrepFailure, Class: classNeutral},
				{Label: "Unrecognized result status (counted as failed)", Count: c.StatusUnrecognized, Class: classFailed},
			}))
	}

	if r.Counters.Attempts > 0 || r.Counters.AdvertisedTurns > 0 {
		figs = append(figs, toolModesFigure(r))
	}

	if c.Executed > 0 {
		hist := NewLatencyHist("Latency of executed calls", r.Latency)
		table := PercentileTable("Latency of executed calls", r.Percentiles, hist.Total)

		figs = append(figs, Figure{
			ID: "latency", Title: "How long does a call take?",
			Note:  "Executed calls only: a rejected call never ran. Percentiles are approximated from the histogram.",
			Hists: []Hist{hist}, Table: &table,
		}.Seal())
	}

	if !q.ChatSet && len(r.ByModel) > 0 {
		figs = append(figs, toolByModelFigure(r))
	}

	return figs
}

func toolErrorFigures(r statistics.ToolRowView, total uint64) []Figure {
	e := r.ErrorClasses
	classes := []RateRow{}

	for _, c := range []struct {
		label string
		n     uint64
	}{
		{"invalid_arguments", e.InvalidArguments}, {"not_found", e.NotFound}, {"unavailable", e.Unavailable},
		{"rate_limited", e.RateLimited}, {"permanent", e.Permanent}, {"transient", e.Transient},
		{"cancelled", e.Cancelled}, {"ambiguous_outcome", e.AmbiguousOutcome}, {"other", e.Other},
	} {
		classes = append(classes, RateRow{Label: c.label, Count: c.n, Of: "failed and rejected calls", Den: total, Class: classFailed})
	}

	figs := []Figure{RateFigure("classes", "Which error classes?",
		"Failed and rejected calls by stable error class; the rates add up to 100%.", classes)}

	var codes []RateRow

	for _, c := range r.ErrorCodes {
		label := "(other codes, folded)"
		if c.Code != nil {
			label = *c.Code
		}

		codes = append(codes, RateRow{Label: label, Count: c.Count, Of: "failed and rejected calls", Den: total, Class: classFailed})
	}

	if len(codes) > 0 {
		figs = append(figs, RateFigure("codes", "Which error codes?",
			"The tool's own error codes, a bounded set per tool; codes beyond the bound are folded into one row.", codes))
	}

	return figs
}

// toolModesFigure splits a tool between explicit, proactive and scheduled turns.
func toolModesFigure(r statistics.ToolRowView) Figure {
	table := Table{
		Head: []string{"Mode", "Advertised turns", "Attempts", "Succeeded", "Unsuccessful"},
		Note: "Unsuccessful is failed plus rejected. Rates are shares of the mode's attempts.",
	}

	for _, m := range []struct {
		label  string
		counts statistics.ToolModeCounts
	}{{"Explicit", r.Modes.Explicit}, {"Proactive", r.Modes.Proactive}, {"Scheduled", r.Modes.Scheduled}} {
		table.Rows = append(table.Rows, []string{
			m.label, num(m.counts.AdvertisedTurns), num(m.counts.Attempts),
			ratio(m.counts.Succeeded, m.counts.Attempts), ratio(m.counts.Unsuccessful, m.counts.Attempts),
		})
	}

	return Figure{
		ID: "modes", Title: "Explicit, proactive and scheduled turns",
		Note: "Explicit: someone addressed the bot. Proactive: the bot joined in. Scheduled: a scheduled task ran.", Table: &table,
	}.Seal()
}

// toolByModelFigure compares the generation models for this one tool.
func toolByModelFigure(r statistics.ToolRowView) Figure {
	table := Table{
		Caption: "One row per generation model and mode",
		Head:    []string{"Model and mode", "Advertised turns", "Utilization", "Attempts", "Succeeded", "Failed", "Rejected", "Recovery", "p50", "p90"},
		Note:    "Compare utilization (is the tool used when offered), failures and recovery between models.",
	}

	for _, m := range r.ByModel {
		cells := append([]string{modelRowLabel(m.Model) + " · " + m.Mode}, toolStatCells(m.ToolStats)...)
		table.Rows = append(table.Rows, cells)
	}

	return Figure{ID: "by-model", Title: "By generation model", Table: &table}.Seal()
}
