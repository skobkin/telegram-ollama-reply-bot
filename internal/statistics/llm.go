package statistics

import "time"

// The LLM request metrics dataset (#194) measures every request the bot
// sends to a language model, split by request kind and origin: how often it
// succeeded, timed out, was canceled or failed, how long it took and how many
// tokens it used.
//
// Persistence decision (explicit by design, see docs/specs/llm_request_metrics.md):
// the dataset holds AGGREGATES ONLY — counters, latency histogram bins and
// token sums (including the prompt tokens served from the backend's cache) per (kind, origin, model) key, plus the observation-period start
// and the reset count. It never holds prompts, model output, message text,
// error text, chat or user identifiers, request IDs or per-request
// timestamps. Model names are deployment configuration and are kept (bounded
// by a cap with an overflow bucket). Like the interaction and tool datasets
// it is persisted as one whole-row snapshot (`llm_requests`) and survives
// restarts; it is reset only by an explicit administrator reset, which is
// global within the dataset and independent of every other dataset.

// LLMKind classifies a model request by purpose.
type LLMKind string

const (
	// LLMKindChat is the first generation request of a conversation turn.
	LLMKindChat LLMKind = "chat"
	// LLMKindToolTurn is a later generation request of the same turn, sent
	// after tool results were returned to the model.
	LLMKindToolTurn LLMKind = "tool_turn"
	// LLMKindSummary is a conversation summary request.
	LLMKindSummary LLMKind = "summary"
	// LLMKindImage is an image-recognition request.
	LLMKindImage LLMKind = "image"
	// LLMKindRouter is a System One decision request.
	LLMKindRouter LLMKind = "router"
)

// LLMOrigin says what triggered the request.
type LLMOrigin string

const (
	// LLMOriginExplicit: a user addressed the bot.
	LLMOriginExplicit LLMOrigin = "explicit"
	// LLMOriginProactive: the bot chose to join in by itself.
	LLMOriginProactive LLMOrigin = "proactive"
	// LLMOriginScheduled: a scheduled task ran its stored prompt.
	LLMOriginScheduled LLMOrigin = "scheduled"
	// LLMOriginNone: no conversational trigger (for example a summary).
	LLMOriginNone LLMOrigin = "none"
)

// LLMOutcome is the closed result class of one request.
type LLMOutcome string

const (
	LLMOutcomeOK       LLMOutcome = "ok"
	LLMOutcomeTimeout  LLMOutcome = "timeout"  // context.DeadlineExceeded
	LLMOutcomeCanceled LLMOutcome = "canceled" // context.Canceled
	LLMOutcomeFailed   LLMOutcome = "failed"   // any other error
)

// Known kind and origin sets. They are the ONLY place a new kind or origin
// has to be added: recording accepts exactly these values, rendering orders
// by these lists, and the persisted payload carries the values as strings, so
// a payload written by a build that knows more values still restores.
var (
	llmKinds   = []LLMKind{LLMKindChat, LLMKindToolTurn, LLMKindSummary, LLMKindImage, LLMKindRouter}
	llmOrigins = []LLMOrigin{LLMOriginExplicit, LLMOriginProactive, LLMOriginScheduled, LLMOriginNone}
)

// LLMKinds returns the known request kinds in display order.
func LLMKinds() []LLMKind { return append([]LLMKind(nil), llmKinds...) }

// LLMOrigins returns the known request origins in display order.
func LLMOrigins() []LLMOrigin { return append([]LLMOrigin(nil), llmOrigins...) }

const (
	// maxLLMKinds and maxLLMOrigins bound the DISTINCT kind and origin values
	// a restored payload may carry. They sit above the known sets so a newer
	// build's payload restores, while the dataset stays bounded.
	maxLLMKinds   = 16
	maxLLMOrigins = 16
	// maxLLMLabelBytes bounds one persisted kind or origin value.
	maxLLMLabelBytes = 32
)

// llmOutcomeCount is the length of the positional outcome counter array.
const llmOutcomeCount = 4

var llmOutcomeOrder = [llmOutcomeCount]LLMOutcome{LLMOutcomeOK, LLMOutcomeTimeout, LLMOutcomeCanceled, LLMOutcomeFailed}

func llmOutcomeIndex(o LLMOutcome) (int, bool) {
	for i, known := range llmOutcomeOrder {
		if known == o {
			return i, true
		}
	}

	return 0, false
}

// LLMObservation is one completed (or failed) model request. It carries no
// prompt, output, error text or identifiers.
type LLMObservation struct {
	Kind     LLMKind
	Origin   LLMOrigin
	Model    string
	Duration time.Duration
	Outcome  LLMOutcome
	// PromptTokens and CompletionTokens are meaningful only when HasUsage is
	// set: a backend that reports no usage must not drag token averages down.
	PromptTokens     int64
	CompletionTokens int64
	HasUsage         bool
	// CachedPromptTokens is the part of PromptTokens the backend served from
	// its prompt cache, meaningful only with HasCachedPromptTokens and
	// HasUsage: "not reported" is not 0.
	CachedPromptTokens    int64
	HasCachedPromptTokens bool
	// BackendUnavailable marks a failure that says the backend cannot serve
	// requests. It is not aggregated: the admin alert reads it (#230).
	BackendUnavailable bool
}

// llmKey is one aggregation identity.
type llmKey struct {
	kind   LLMKind
	origin LLMOrigin
	model  modelKey
}

// llmRow is one aggregation row.
type llmRow struct {
	outcomes         [llmOutcomeCount]uint64
	latency          latencyHistogram
	promptTokens     uint64
	completionTokens uint64
	usageRequests    uint64
	// The prompt cache sums cover only the requests that reported a cached
	// count, so the cached share has its own denominator.
	cachedPromptTokens        uint64
	cacheReportedPromptTokens uint64
	cacheReportingRequests    uint64
}

func newLLMRow() *llmRow {
	return &llmRow{latency: newLatencyHistogram(latencyEdges)}
}

func (r *llmRow) requests() uint64 {
	total, _ := sliceTotal(r.outcomes[:])

	return total
}

func (r *llmRow) add(o *llmRow) {
	for i := range r.outcomes {
		r.outcomes[i] += o.outcomes[i]
	}
	r.latency.add(o.latency)
	r.promptTokens += o.promptTokens
	r.completionTokens += o.completionTokens
	r.usageRequests += o.usageRequests
	r.cachedPromptTokens += o.cachedPromptTokens
	r.cacheReportedPromptTokens += o.cacheReportedPromptTokens
	r.cacheReportingRequests += o.cacheReportingRequests
}

// llmState is the LLM request dataset, guarded by the collector mutex.
type llmState struct {
	periodStartedAt  time.Time
	trackedModels    map[string]struct{}
	oversizedIDFolds uint64
	rows             map[llmKey]*llmRow
}

func initLLM(started time.Time) llmState {
	return llmState{
		periodStartedAt: started,
		trackedModels:   map[string]struct{}{},
		rows:            map[llmKey]*llmRow{},
	}
}

func knownLLMKind(k LLMKind) bool {
	for _, known := range llmKinds {
		if known == k {
			return true
		}
	}

	return false
}

func knownLLMOrigin(o LLMOrigin) bool {
	for _, known := range llmOrigins {
		if known == o {
			return true
		}
	}

	return false
}

// resolveLLMModelLocked maps a model name to its tracked identity, or to the
// overflow key at the cap or for an oversized identifier (folded WITHOUT
// truncation). The caller holds c.mu.
func (c *Collector) resolveLLMModelLocked(name string) modelKey {
	if len(name) > maxModelIDBytes {
		c.llm.oversizedIDFolds++

		return modelKey{overflow: true}
	}
	if _, ok := c.llm.trackedModels[name]; ok {
		return modelKey{name: name}
	}
	if len(c.llm.trackedModels) < MaxTrackedModels {
		c.llm.trackedModels[name] = struct{}{}

		return modelKey{name: name}
	}

	return modelKey{overflow: true}
}

// UnknownLLMModel is the label an observation without a model name is
// recorded under. An empty name would take a real model slot under an
// unselectable "" key.
const UnknownLLMModel = "(unknown model)"

// ObserveLLM records one model request and reports whether it was recorded.
// Observations with an unknown kind, origin or outcome are dropped (false):
// the closed sets keep the dataset bounded, and the result lets a caller's
// tests prove that an instrumentation point's rows are not silently lost.
// An empty model name is recorded as UnknownLLMModel.
func (c *Collector) ObserveLLM(obs LLMObservation) bool {
	outcome, ok := llmOutcomeIndex(obs.Outcome)
	if !ok || !knownLLMKind(obs.Kind) || !knownLLMOrigin(obs.Origin) {
		return false
	}
	if obs.Model == "" {
		obs.Model = UnknownLLMModel
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := llmKey{kind: obs.Kind, origin: obs.Origin, model: c.resolveLLMModelLocked(obs.Model)}
	row, ok := c.llm.rows[key]
	if !ok {
		row = newLLMRow()
		c.llm.rows[key] = row
	}
	row.outcomes[outcome]++
	row.latency.record(max(obs.Duration, 0).Seconds() * 1000)
	if obs.HasUsage {
		row.usageRequests++
		prompt := uint64(max(obs.PromptTokens, 0))
		row.promptTokens += prompt
		if obs.HasCachedPromptTokens {
			// A backend cannot serve more from its cache than the prompt holds.
			row.cacheReportingRequests++
			row.cacheReportedPromptTokens += prompt
			row.cachedPromptTokens += min(uint64(max(obs.CachedPromptTokens, 0)), prompt)
		}
		row.completionTokens += uint64(max(obs.CompletionTokens, 0))
	}
	c.llmPersist.touch()

	return true
}

// ResetLLM resets the LLM request dataset (global within the dataset),
// starting a new generation. Every other dataset is untouched. It returns the
// new generation for durable acknowledgement.
func (c *Collector) ResetLLM() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.llm = initLLM(c.now())
	c.llmResets++

	return c.llmPersist.reset()
}
