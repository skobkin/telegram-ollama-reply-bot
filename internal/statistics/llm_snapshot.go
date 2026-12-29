package statistics

import (
	"sort"
	"time"
)

// LLMFilter narrows an LLM request snapshot. Empty values mean no filter. A
// model filter never matches the overflow bucket: its attribution is unknown.
type LLMFilter struct {
	Kind   LLMKind
	Origin LLMOrigin
	Model  string
}

// Narrowed reports whether the filter selects a subset of the dataset.
func (f LLMFilter) Narrowed() bool {
	return f.Kind != "" || f.Origin != "" || f.Model != ""
}

func (f LLMFilter) matches(key llmKey) bool {
	if f.Kind != "" && key.kind != f.Kind {
		return false
	}
	if f.Origin != "" && key.origin != f.Origin {
		return false
	}
	if f.Model != "" && (key.model.overflow || key.model.name != f.Model) {
		return false
	}

	return true
}

// LLMPeriod is the observation period of the LLM request dataset.
type LLMPeriod struct {
	StartedAt time.Time `json:"started_at"`
	Resets    uint64    `json:"resets"`
}

// LLMOutcomes counts requests by result class.
type LLMOutcomes struct {
	OK       uint64 `json:"ok"`
	Timeout  uint64 `json:"timeout"`
	Canceled uint64 `json:"canceled"`
	Failed   uint64 `json:"failed"`
}

// LLMTokens are the token sums of the requests that reported usage. Averages
// divide by UsageRequests, never by all requests, and are nil (JSON null)
// when no request reported usage.
type LLMTokens struct {
	PromptTokens        uint64   `json:"prompt_tokens"`
	CompletionTokens    uint64   `json:"completion_tokens"`
	UsageRequests       uint64   `json:"usage_requests"`
	AvgPromptTokens     *float64 `json:"avg_prompt_tokens"`
	AvgCompletionTokens *float64 `json:"avg_completion_tokens"`
	// The prompt cache figures cover only the requests that reported a
	// cached count. CachedPromptShare is CachedPromptTokens over
	// CacheReportedPromptTokens, never over all PromptTokens; it is nil when
	// there is nothing to divide by.
	CachedPromptTokens        uint64   `json:"cached_prompt_tokens"`
	CacheReportedPromptTokens uint64   `json:"cache_reported_prompt_tokens"`
	CacheReportingRequests    uint64   `json:"cache_reporting_requests"`
	CachedPromptShare         *float64 `json:"cached_prompt_share"`
}

// LLMRates are derived shares of all requests; nil (JSON null) when there
// are no requests.
type LLMRates struct {
	SuccessRate *float64 `json:"success_rate"`
	TimeoutRate *float64 `json:"timeout_rate"`
	FailureRate *float64 `json:"failure_rate"`
}

// LLMStats is the full statistics block of one row, group or the total.
type LLMStats struct {
	Requests    uint64             `json:"requests"`
	Outcomes    LLMOutcomes        `json:"outcomes"`
	Rates       LLMRates           `json:"rates"`
	Latency     HistogramSnapshot  `json:"latency_ms"`
	Percentiles LatencyPercentiles `json:"latency_percentiles_approx"`
	Tokens      LLMTokens          `json:"tokens"`
}

// LLMRowView is one (kind, origin, model) row. Model is nil for the overflow
// bucket, which is tagged instead of being given an ID-shaped name.
type LLMRowView struct {
	Kind          string  `json:"kind"`
	Origin        string  `json:"origin"`
	Model         *string `json:"model"`
	ModelOverflow bool    `json:"model_overflow"`
	LLMStats
}

// LLMKindView, LLMOriginView and LLMModelView are the per-dimension
// roll-ups of the rows, so views never have to merge histograms themselves.
type LLMKindView struct {
	Kind string `json:"kind"`
	LLMStats
}

// LLMOriginView is the per-origin roll-up.
type LLMOriginView struct {
	Origin string `json:"origin"`
	LLMStats
}

// LLMModelView is the per-model roll-up; Model is nil for the overflow
// bucket.
type LLMModelView struct {
	Model         *string `json:"model"`
	ModelOverflow bool    `json:"model_overflow"`
	LLMStats
}

// LLMKindModelView is the per-(kind, model) roll-up over every origin, the
// grain the web page compares models at. It is not part of the JSON export
// (the export keeps its rows and the other roll-ups).
type LLMKindModelView struct {
	Kind          string
	Model         *string
	ModelOverflow bool
	LLMStats
}

// LLMSnapshot is the immutable LLM request view of one instant. The JSON
// export and the web views consume this one value.
type LLMSnapshot struct {
	GeneratedAt time.Time       `json:"generated_at"`
	Period      LLMPeriod       `json:"observation_period"`
	Persistence PersistenceInfo `json:"persistence"`

	Totals   LLMStats        `json:"totals"`
	ByKind   []LLMKindView   `json:"by_kind"`
	ByOrigin []LLMOriginView `json:"by_origin"`
	ByModel  []LLMModelView  `json:"by_model"`
	Rows     []LLMRowView    `json:"rows"`
	// ByKindModel merges the rows of every origin per kind and model; it is
	// served to the web views only.
	ByKindModel []LLMKindModelView `json:"-"`

	// ModelAttributionComplete is false when the view contains overflow
	// rows: observations folded into the overflow bucket cannot be
	// attributed to a model.
	ModelAttributionComplete bool   `json:"model_attribution_complete"`
	OversizedIDFolds         uint64 `json:"oversized_id_folds"`
}

func llmStatsOf(row *llmRow) LLMStats {
	requests := row.requests()
	o := row.outcomes

	stats := LLMStats{
		Requests: requests,
		Outcomes: LLMOutcomes{OK: o[0], Timeout: o[1], Canceled: o[2], Failed: o[3]},
		Rates: LLMRates{
			SuccessRate: ratio(o[0], requests),
			TimeoutRate: ratio(o[1], requests),
			FailureRate: ratio(o[3], requests),
		},
		Latency:     latencySnapshot(row.latency),
		Percentiles: percentilesOf(row.latency),
		Tokens: LLMTokens{
			PromptTokens:     row.promptTokens,
			CompletionTokens: row.completionTokens,
			UsageRequests:    row.usageRequests,

			CachedPromptTokens:        row.cachedPromptTokens,
			CacheReportedPromptTokens: row.cacheReportedPromptTokens,
			CacheReportingRequests:    row.cacheReportingRequests,
			CachedPromptShare:         ratio(row.cachedPromptTokens, row.cacheReportedPromptTokens),
		},
	}
	if row.usageRequests > 0 {
		avgPrompt := float64(row.promptTokens) / float64(row.usageRequests)
		avgCompletion := float64(row.completionTokens) / float64(row.usageRequests)
		stats.Tokens.AvgPromptTokens, stats.Tokens.AvgCompletionTokens = &avgPrompt, &avgCompletion
	}

	return stats
}

// labelRank orders a label by its position in the known list; labels the
// build does not know (from a newer payload) sort after the known ones.
func labelRank[T ~string](known []T, label T) int {
	for i, k := range known {
		if k == label {
			return i
		}
	}

	return len(known)
}

// sortedLabels returns the map's keys in display order.
func sortedLabels[T ~string](rows map[T]*llmRow, known []T) []T {
	labels := make([]T, 0, len(rows))
	for label := range rows {
		labels = append(labels, label)
	}
	sort.Slice(labels, func(i, j int) bool {
		if ri, rj := labelRank(known, labels[i]), labelRank(known, labels[j]); ri != rj {
			return ri < rj
		}

		return labels[i] < labels[j]
	})

	return labels
}

// addLLMRow folds a row into the roll-up of one dimension value.
func addLLMRow[K comparable](rollup map[K]*llmRow, key K, row *llmRow) {
	dst, ok := rollup[key]
	if !ok {
		dst = newLLMRow()
		rollup[key] = dst
	}
	dst.add(row)
}

func llmKeyLess(a, b llmKey) bool {
	if ra, rb := labelRank(llmKinds, a.kind), labelRank(llmKinds, b.kind); ra != rb {
		return ra < rb
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	if ra, rb := labelRank(llmOrigins, a.origin), labelRank(llmOrigins, b.origin); ra != rb {
		return ra < rb
	}
	if a.origin != b.origin {
		return a.origin < b.origin
	}

	return modelKeyLess(a.model, b.model)
}

// modelKeyLess orders tracked models by name with the overflow bucket last.
func modelKeyLess(a, b modelKey) bool {
	if a.overflow != b.overflow {
		return b.overflow
	}

	return a.name < b.name
}

// LLMSnapshot builds the immutable LLM request view for a filter,
// deep-copying under the collector lock.
func (c *Collector) LLMSnapshot(filter LLMFilter) LLMSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	l := &c.llm
	snap := LLMSnapshot{
		GeneratedAt:              c.now(),
		Period:                   LLMPeriod{StartedAt: l.periodStartedAt, Resets: c.llmResets},
		Persistence:              c.llmPersist.info,
		ModelAttributionComplete: true,
		OversizedIDFolds:         l.oversizedIDFolds,
		ByKind:                   []LLMKindView{},
		ByOrigin:                 []LLMOriginView{},
		ByModel:                  []LLMModelView{},
		Rows:                     []LLMRowView{},
		ByKindModel:              []LLMKindModelView{},
	}

	keys := make([]llmKey, 0, len(l.rows))
	for key := range l.rows {
		if filter.matches(key) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return llmKeyLess(keys[i], keys[j]) })

	total := newLLMRow()
	byKind := map[LLMKind]*llmRow{}
	byOrigin := map[LLMOrigin]*llmRow{}
	byModel := map[modelKey]*llmRow{}
	byKindModel := map[llmKindModelKey]*llmRow{}
	for _, key := range keys {
		row := l.rows[key]
		total.add(row)
		addLLMRow(byKind, key.kind, row)
		addLLMRow(byOrigin, key.origin, row)
		addLLMRow(byModel, key.model, row)
		addLLMRow(byKindModel, llmKindModelKey{kind: key.kind, model: key.model}, row)
		if key.model.overflow {
			snap.ModelAttributionComplete = false
		}
		snap.Rows = append(snap.Rows, LLMRowView{
			Kind: string(key.kind), Origin: string(key.origin),
			Model: modelPointer(key.model), ModelOverflow: key.model.overflow,
			LLMStats: llmStatsOf(row),
		})
	}
	snap.Totals = llmStatsOf(total)

	for _, kind := range sortedLabels(byKind, llmKinds) {
		snap.ByKind = append(snap.ByKind, LLMKindView{Kind: string(kind), LLMStats: llmStatsOf(byKind[kind])})
	}
	for _, origin := range sortedLabels(byOrigin, llmOrigins) {
		snap.ByOrigin = append(snap.ByOrigin, LLMOriginView{Origin: string(origin), LLMStats: llmStatsOf(byOrigin[origin])})
	}
	models := make([]modelKey, 0, len(byModel))
	for model := range byModel {
		models = append(models, model)
	}
	sort.Slice(models, func(i, j int) bool { return modelKeyLess(models[i], models[j]) })
	for _, model := range models {
		snap.ByModel = append(snap.ByModel, LLMModelView{
			Model: modelPointer(model), ModelOverflow: model.overflow, LLMStats: llmStatsOf(byModel[model]),
		})
	}

	pairs := make([]llmKindModelKey, 0, len(byKindModel))
	for pair := range byKindModel {
		pairs = append(pairs, pair)
	}
	sort.Slice(pairs, func(i, j int) bool {
		a, b := pairs[i], pairs[j]
		if ra, rb := labelRank(llmKinds, a.kind), labelRank(llmKinds, b.kind); ra != rb {
			return ra < rb
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}

		return modelKeyLess(a.model, b.model)
	})
	for _, pair := range pairs {
		snap.ByKindModel = append(snap.ByKindModel, LLMKindModelView{
			Kind: string(pair.kind), Model: modelPointer(pair.model), ModelOverflow: pair.model.overflow,
			LLMStats: llmStatsOf(byKindModel[pair]),
		})
	}

	return snap
}

// llmKindModelKey identifies one (kind, model) roll-up.
type llmKindModelKey struct {
	kind  LLMKind
	model modelKey
}
