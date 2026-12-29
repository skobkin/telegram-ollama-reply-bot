package stats

import (
	"math"

	"telegram-ollama-reply-bot/internal/statistics"
)

// Series classes of the request outcomes.
const (
	classLLMOK       = classReact   // green
	classLLMTimeout  = classEffect  // orange
	classLLMCanceled = classIgnore  // neutral
	classLLMFailed   = classFailure // red
)

// LLM answers "how fast and reliable are the model requests?" from the LLM
// request dataset: outcomes and failure rates by kind, latency by kind with
// p50/p90/p99, the tokens a request costs, and a comparison of the models.
// Latency covers every request, whatever its outcome; the figures say so.
func LLM(snap statistics.LLMSnapshot, q LLMQuery) Page {
	p := Page{
		Key:     "llm",
		Title:   "LLM requests",
		Heading: "How fast and reliable are the model requests?",
		Intro: "Every request the bot sent to a model, counted once, whatever its outcome. " +
			"Rates are shares of the row's requests, except the cached prompt share of tokens; “—” means there is nothing to divide by.",
		Notices: llmNotices(snap),
		Scope:   newLLMScopeBar(snap, q),
		Notes:   llmNotes(),
	}

	if snap.Totals.Requests == 0 {
		p.Empty = llmEmptyMessage(q)

		return p
	}

	kinds := llmKindRows(snap, q)

	p.Figures = append(p.Figures,
		llmOutcomesFigure(kinds),
		llmLatencyFigure(kinds),
		llmTokensFigure(kinds),
		llmModelsFigure(snap),
	)

	return p
}

func llmEmptyMessage(q LLMQuery) string {
	if q.Narrowed() {
		return "No requests match this selection. Requests may exist outside it."
	}

	return "No model requests in this period yet. A request is recorded once it was sent to a model, whether it succeeded or not."
}

// llmNotes are what the page does not measure, and how to read what it does.
func llmNotes() []string {
	return []string{
		"Load and residency time of a model are not reported by this backend, so they are not measured.",
		"Image rows are the OpenAI-compatible recognizer only: the MiniMax image recognizer bypasses the LLM service and is not measured.",
		"Router rows are System One decisions. They carry the origin of the turn that asked: explicit inside an explicit turn, proactive from the interaction engine. " +
			"Summaries and image descriptions have no origin (none).",
		"A response that holds no choices counts as failed. Requests that never reached a model (none selected, capability unsupported) are not counted.",
		"The dataset is not kept per chat: there is no chat selection.",
	}
}

// llmKindRows lists the kinds the page shows: every kind this build knows
// (one without requests shows “—”), plus the kinds of a newer stored
// payload that carry data; a kind selection shows that kind only.
func llmKindRows(snap statistics.LLMSnapshot, q LLMQuery) []statistics.LLMKindView {
	byKind := map[string]statistics.LLMKindView{}
	for _, v := range snap.ByKind {
		byKind[v.Kind] = v
	}

	var rows []statistics.LLMKindView

	seen := map[string]bool{}

	add := func(kind string) {
		seen[kind] = true
		if q.Kind != "" && kind != string(q.Kind) {
			return
		}

		v, ok := byKind[kind]
		if !ok {
			v = statistics.LLMKindView{Kind: kind}
		}

		rows = append(rows, v)
	}

	for _, k := range statistics.LLMKinds() {
		add(string(k))
	}

	for _, v := range snap.ByKind {
		if !seen[v.Kind] {
			add(v.Kind)
		}
	}

	return rows
}

func requestsText(n uint64) string {
	if n == 1 {
		return "1 request"
	}

	return num(n) + " requests"
}

// llmOutcomesFigure is the share of each outcome per kind: one stacked bar
// per kind (every outcome, so the shares add up to the kind's requests) and
// the table with the counts and rates.
func llmOutcomesFigure(kinds []statistics.LLMKindView) Figure {
	table := Table{
		Caption: "Outcomes per kind",
		Head:    []string{"Kind", "Requests", "OK", "Timed out", "Canceled", "Failed"},
		Note:    "Each rate is a share of the kind's requests; the four outcomes add up to them. Timed out is a deadline exceeded; canceled is a request the bot gave up on; failed is any other error.",
	}

	var stacked []StackedInput

	for _, k := range kinds {
		o, n := k.Outcomes, k.Requests

		table.Rows = append(table.Rows, []string{
			kindLabel(k.Kind), num(n), ratio(o.OK, n), ratio(o.Timeout, n), ratio(o.Canceled, n), ratio(o.Failed, n),
		})

		stacked = append(stacked, StackedInput{
			Label: kindLabel(k.Kind), Detail: requestsText(n),
			Segments: []SegmentInput{
				{Label: "OK", Count: o.OK, Class: classLLMOK},
				{Label: "Timed out", Count: o.Timeout, Class: classLLMTimeout},
				{Label: "Canceled", Count: o.Canceled, Class: classLLMCanceled},
				{Label: "Failed", Count: o.Failed, Class: classLLMFailed},
			},
		})
	}

	s := NewStackedBars(stacked)

	return Figure{
		ID: "outcomes", Title: "Requests and failures by kind",
		Note: "Chat is the first request of a turn, tool turn a later request after tool results, router a System One decision. " +
			"The bars split each kind's requests, scaled to its own total.",
		Stacked: &s, Table: &table,
	}.Seal()
}

// llmLatencyFigure is a latency histogram per kind with traffic, and one
// table with the approximate percentiles of every kind.
func llmLatencyFigure(kinds []statistics.LLMKindView) Figure {
	table := Table{
		Caption: "Latency per kind, approximated from the histograms",
		Head:    []string{"Kind", "Requests", "p50", "p90", "p99"},
		Note:    "≈ marks a value interpolated inside a bin; ≥ marks the open-ended last bin, where only a lower bound exists.",
	}

	var hists []Hist

	for _, k := range kinds {
		table.Rows = append(table.Rows, []string{
			kindLabel(k.Kind), num(k.Requests),
			percentileCell(k.Percentiles.P50), percentileCell(k.Percentiles.P90), percentileCell(k.Percentiles.P99),
		})

		if k.Requests > 0 {
			hists = append(hists, NewLatencyHist(kindLabel(k.Kind), k.Latency))
		}
	}

	return Figure{
		ID: "latency", Title: "Latency by kind",
		Note: "All requests, including timeouts, failures and cancellations: a request that timed out counts at about its deadline, " +
			"so a kind with many timeouts shows a heavy tail.",
		Hists: hists, Grid: true, Table: &table,
	}.Seal()
}

// roundTokens is the one rounding of an average token count (half away from
// zero), used by the bars, the tables and the text blocks alike.
func roundTokens(v float64) uint64 { return uint64(math.Round(v)) }

// avgTokens renders an average token count, “—” when no request reported
// usage.
func avgTokens(v *float64) string {
	if v == nil {
		return dash
	}

	return num(roundTokens(*v))
}

// cachedPromptNote names the denominator of the "Cached prompt" column.
const cachedPromptNote = "Cached prompt is the tokens the backend took from its prompt cache, as a share of the prompt tokens of the requests that reported that count; “—” means none did."

// cachedPrompt renders the cached prompt share: "—" when not reported, which
// is not the same as 0.0%.
func cachedPrompt(t statistics.LLMTokens) string {
	return ratio(t.CachedPromptTokens, t.CacheReportedPromptTokens)
}

// llmTokensFigure is the average prompt and completion tokens per request,
// over the requests that reported usage; the count of those is shown, as a
// share of the kind's requests.
func llmTokensFigure(kinds []statistics.LLMKindView) Figure {
	table := Table{
		Caption: "Tokens per request",
		Head:    []string{"Kind", "Requests", "With usage", "Avg prompt", "Avg completion", "Cached prompt"},
		Note: "Averages cover only the requests that reported usage (the With usage column); a request without usage is not counted as zero tokens. Router decisions report none. " +
			cachedPromptNote,
	}

	var bars []BarInput

	for _, k := range kinds {
		t := k.Tokens

		table.Rows = append(table.Rows, []string{
			kindLabel(k.Kind), num(k.Requests), ratio(t.UsageRequests, k.Requests),
			avgTokens(t.AvgPromptTokens), avgTokens(t.AvgCompletionTokens), cachedPrompt(t),
		})

		if t.AvgPromptTokens == nil || t.AvgCompletionTokens == nil {
			continue
		}

		over := "avg over " + requestsText(t.UsageRequests) + " with usage"

		bars = append(bars,
			BarInput{Label: kindLabel(k.Kind) + ", prompt", Count: roundTokens(*t.AvgPromptTokens), Detail: over, Class: classNeutral},
			BarInput{Label: kindLabel(k.Kind) + ", completion", Count: roundTokens(*t.AvgCompletionTokens), Detail: over, Class: classReply},
		)
	}

	fig := Figure{
		ID: "tokens", Title: "Tokens per request by kind",
		Note:  "The bars show the average tokens of a request that reported usage; the table adds how many did and the cached prompt share.",
		Table: &table,
	}

	if len(bars) > 0 {
		b := NewBars(bars)
		fig.Bars = &b
	} else {
		fig.Caveats = append(fig.Caveats, "No request in this selection reported token usage.")
	}

	return fig.Seal()
}

// llmModelsFigure compares the models: one row per kind and model, with the
// outcomes, the p50 and p90 latency and the average tokens.
func llmModelsFigure(snap statistics.LLMSnapshot) Figure {
	table := Table{
		Caption: "One row per kind and model",
		Head: []string{
			"Kind · model", "Requests", "OK", "Timed out", "Canceled", "Failed", "p50", "p90", "Avg prompt", "Avg completion", "Cached prompt",
		},
		Note: "Rates are shares of the row's requests. Latency covers all requests; averages cover only requests that reported usage. " +
			cachedPromptNote,
	}

	for _, m := range snap.ByKindModel {
		o, n := m.Outcomes, m.Requests

		table.Rows = append(table.Rows, []string{
			kindLabel(m.Kind) + " · " + modelRowLabel(m.Model), num(n),
			ratio(o.OK, n), ratio(o.Timeout, n), ratio(o.Canceled, n), ratio(o.Failed, n),
			percentileCell(m.Percentiles.P50), percentileCell(m.Percentiles.P90),
			avgTokens(m.Tokens.AvgPromptTokens), avgTokens(m.Tokens.AvgCompletionTokens), cachedPrompt(m.Tokens),
		})
	}

	fig := Figure{
		ID: "models", Title: "Models by kind",
		Note:  "A model that served several kinds has one row per kind. Models are the ones the bot asked, as configured.",
		Table: &table,
	}

	if !snap.ModelAttributionComplete {
		fig.Caveats = append(fig.Caveats, "The overflow row combines the models the collector folded together because it tracks a bounded number of models; it is not one model.")
	}

	return fig.Seal()
}
