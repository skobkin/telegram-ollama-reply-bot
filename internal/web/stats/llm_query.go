package stats

import (
	"net/url"
	"strings"

	"telegram-ollama-reply-bot/internal/statistics"
)

// llmPath is the LLM request statistics page.
const llmPath = "/statistics/llm"

// LLMQuery is the selection of an LLM statistics URL: a request kind and an
// origin, either of them empty for all. The dataset has no chat dimension.
type LLMQuery struct {
	Kind   statistics.LLMKind
	Origin statistics.LLMOrigin
}

// ParseLLMQuery reads the selection from URL parameters. Only the kinds and
// origins this build knows are accepted: anything else (a malformed or
// hand-edited value) falls back to All.
func ParseLLMQuery(v url.Values) LLMQuery {
	var q LLMQuery

	if kind := statistics.LLMKind(v.Get("kind")); kind != "" && containsLabel(statistics.LLMKinds(), kind) {
		q.Kind = kind
	}

	if origin := statistics.LLMOrigin(v.Get("origin")); origin != "" && containsLabel(statistics.LLMOrigins(), origin) {
		q.Origin = origin
	}

	return q
}

func containsLabel[T comparable](labels []T, label T) bool {
	for _, l := range labels {
		if l == label {
			return true
		}
	}

	return false
}

// Filter is the snapshot filter of the selection.
func (q LLMQuery) Filter() statistics.LLMFilter {
	return statistics.LLMFilter{Kind: q.Kind, Origin: q.Origin}
}

// Narrowed reports whether the selection is a subset of the dataset.
func (q LLMQuery) Narrowed() bool { return q.Kind != "" || q.Origin != "" }

// Suffix is the query string (with its "?") that carries the selection to
// another link, or empty for no selection.
func (q LLMQuery) Suffix() string {
	v := url.Values{}

	if q.Kind != "" {
		v.Set("kind", string(q.Kind))
	}

	if q.Origin != "" {
		v.Set("origin", string(q.Origin))
	}

	if enc := v.Encode(); enc != "" {
		return "?" + enc
	}

	return ""
}

// kindLabels and originLabels are the words the page uses; a label this
// build does not know (from a newer stored payload) is shown as it is.
var kindLabels = map[string]string{
	string(statistics.LLMKindChat):     "Chat",
	string(statistics.LLMKindToolTurn): "Tool turn",
	string(statistics.LLMKindSummary):  "Summary",
	string(statistics.LLMKindImage):    "Image",
	string(statistics.LLMKindRouter):   "Router",
}

var originLabels = map[string]string{
	string(statistics.LLMOriginExplicit):  "Explicit",
	string(statistics.LLMOriginProactive): "Proactive",
	string(statistics.LLMOriginScheduled): "Scheduled",
	string(statistics.LLMOriginNone):      "None",
}

func kindLabel(kind string) string {
	if l, ok := kindLabels[kind]; ok {
		return l
	}

	return kind
}

func originLabel(origin string) string {
	if l, ok := originLabels[origin]; ok {
		return l
	}

	return origin
}

// newLLMScopeBar builds the filter bar: request kind and origin. There is no
// chat select, as the dataset is not kept per chat.
func newLLMScopeBar(snap statistics.LLMSnapshot, q LLMQuery) *ScopeBar {
	bar := &ScopeBar{
		Action: llmPath, Resets: snap.Period.Resets,
		PeriodStart: formatTime(snap.Period.StartedAt), Narrowed: q.Narrowed(), ClearHref: llmPath,
	}

	bar.Kinds = []Choice{{Value: "", Label: "All kinds", Selected: q.Kind == ""}}
	for _, k := range statistics.LLMKinds() {
		bar.Kinds = append(bar.Kinds, Choice{Value: string(k), Label: kindLabel(string(k)), Selected: q.Kind == k})
	}

	bar.Origins = []Choice{{Value: "", Label: "All origins", Selected: q.Origin == ""}}
	for _, o := range statistics.LLMOrigins() {
		bar.Origins = append(bar.Origins, Choice{Value: string(o), Label: originLabel(string(o)), Selected: q.Origin == o})
	}

	var parts []string

	if q.Kind != "" {
		parts = append(parts, "kind "+kindLabel(string(q.Kind)))
	}

	if q.Origin != "" {
		parts = append(parts, "origin "+originLabel(string(q.Origin)))
	}

	bar.Label = "All requests"
	if len(parts) > 0 {
		bar.Label = strings.Join(parts, ", ")
	}

	return bar
}

// llmNotices are the warnings that belong to a whole LLM selection: the same
// facts the JSON export discloses.
func llmNotices(snap statistics.LLMSnapshot) []string {
	var notes []string

	if !snap.ModelAttributionComplete {
		notes = append(notes, "Some requests were folded into the overflow model: the collector tracks a bounded number of models, so the per-model numbers are incomplete; the overflow row is not one model.")
	}

	if snap.OversizedIDFolds > 0 {
		notes = append(notes, "Some model identifiers were over the size bound and were folded into the overflow row.")
	}

	switch snap.Persistence.State {
	case statistics.PersistWriteFailing:
		notes = append(notes, "Saving statistics is failing; recent data is held in memory and retried.")
	case statistics.PersistDisabledNewerFormat:
		notes = append(notes, "Persistence is disabled (the stored data uses a newer format); statistics are memory-only.")
	case statistics.PersistDisabledQuarantineFailed:
		notes = append(notes, "Persistence is disabled (the stored data was unreadable and could not be set aside); statistics are memory-only.")
	case statistics.PersistEnabled, statistics.PersistNotConfigured:
	}

	return notes
}
