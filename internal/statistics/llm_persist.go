package statistics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"
)

const (
	// LLMDatasetName is the storage key of the LLM request dataset.
	LLMDatasetName = "llm_requests"

	// llmFormatVersion 2 added the prompt cache sums. Version 1 is still
	// read; the bump keeps an older build from quarantining a row for its
	// unknown fields: it leaves a newer row untouched instead.
	llmFormatVersion = 2
)

// llmDataset adapts the collector's LLM request group to the persister.
type llmDataset struct{ c *Collector }

var _ Dataset = llmDataset{}

// LLMDataset returns the persistable view of the LLM request statistics.
func (c *Collector) LLMDataset() Dataset { return llmDataset{c: c} }

func (d llmDataset) Name() string       { return LLMDatasetName }
func (d llmDataset) FormatVersion() int { return llmFormatVersion }

func (d llmDataset) Capture() (PersistPair, func() ([]byte, error), bool) {
	d.c.mu.Lock()
	pair := d.c.llmPersist.current
	if !d.c.llmPersist.dirty() {
		d.c.mu.Unlock()

		return pair, nil, false
	}
	payload := d.c.llmPayloadLocked()
	d.c.mu.Unlock()

	return pair, func() ([]byte, error) { return json.Marshal(payload) }, true
}

func (d llmDataset) Acknowledge(pair PersistPair) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	d.c.llmPersist.ack(pair)
}

func (d llmDataset) SetPersistenceInfo(info PersistenceInfo) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	d.c.llmPersist.info = info
}

func (d llmDataset) Restore(version int, pair PersistPair, payload []byte) error {
	if version < 1 || version > llmFormatVersion {
		return fmt.Errorf("%w: unsupported LLM request format version %d", ErrMalformedSnapshot, version)
	}
	state, resets, err := decodeLLMPayload(version, payload)
	if err != nil {
		return err
	}

	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	d.c.llm = state
	d.c.llmResets = resets
	d.c.llmPersist.install(pair)

	return nil
}

// --- payload (format version 2) ---

// llmPayload carries aggregates only. Kind and origin are persisted as
// strings (not ordinals) so a payload written by a build that knows more
// kinds or origins still restores.
type llmPayload struct {
	PeriodStartedAt  time.Time       `json:"period_started_at"`
	Resets           uint64          `json:"resets"`
	Models           []string        `json:"models"`
	OversizedIDFolds uint64          `json:"oversized_id_folds"`
	Rows             []llmRowPayload `json:"rows"`
}

type llmRowPayload struct {
	Kind             string                  `json:"kind"`
	Origin           string                  `json:"origin"`
	Model            int                     `json:"model"` // dictionary index, or -1 for the overflow bucket
	Outcomes         [llmOutcomeCount]uint64 `json:"outcomes"`
	Latency          []uint64                `json:"latency"`
	PromptTokens     uint64                  `json:"prompt_tokens"`
	CompletionTokens uint64                  `json:"completion_tokens"`
	UsageRequests    uint64                  `json:"usage_requests"`
	// Added in format version 2.
	CachedPromptTokens        uint64 `json:"cached_prompt_tokens"`
	CacheReportedPromptTokens uint64 `json:"cache_reported_prompt_tokens"`
	CacheReportingRequests    uint64 `json:"cache_reporting_requests"`
}

// llmPayloadLocked deep-copies the dataset with deterministic order. The
// caller holds c.mu.
func (c *Collector) llmPayloadLocked() llmPayload {
	l := &c.llm
	models, modelIdx := sortedDictionary(l.trackedModels)

	p := llmPayload{
		PeriodStartedAt:  l.periodStartedAt,
		Resets:           c.llmResets,
		Models:           models,
		OversizedIDFolds: l.oversizedIDFolds,
		Rows:             []llmRowPayload{},
	}
	keys := make([]llmKey, 0, len(l.rows))
	for key := range l.rows {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return llmKeyLess(keys[i], keys[j]) })
	for _, key := range keys {
		row := l.rows[key]
		ref := overflowRef
		if !key.model.overflow {
			ref = modelIdx[key.model.name]
		}
		p.Rows = append(p.Rows, llmRowPayload{
			Kind: string(key.kind), Origin: string(key.origin), Model: ref,
			Outcomes:         row.outcomes,
			Latency:          append([]uint64(nil), row.latency.counts...),
			PromptTokens:     row.promptTokens,
			CompletionTokens: row.completionTokens,
			UsageRequests:    row.usageRequests,

			CachedPromptTokens:        row.cachedPromptTokens,
			CacheReportedPromptTokens: row.cacheReportedPromptTokens,
			CacheReportingRequests:    row.cacheReportingRequests,
		})
	}

	return p
}

// --- decode and validate ---

func decodeLLMPayload(version int, raw []byte) (llmState, uint64, error) {
	var p llmPayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return llmState{}, 0, malformed("decode: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return llmState{}, 0, malformed("trailing data after the payload")
	}

	// No build wrote prompt cache sums as version 1, so a payload that holds
	// any is not what its version says.
	if version == 1 {
		for i := range p.Rows {
			e := &p.Rows[i]
			if e.CachedPromptTokens != 0 || e.CacheReportedPromptTokens != 0 || e.CacheReportingRequests != 0 {
				return llmState{}, 0, malformed("LLM request format version 1 with prompt cache sums")
			}
		}
	}

	state, err := buildLLMState(&p)
	if err != nil {
		return llmState{}, 0, err
	}

	return state, p.Resets, nil
}

// validLLMLabel accepts a persisted kind or origin: lower-case letters,
// digits and underscores, never empty. Values this build does not know are
// accepted (a newer build may have written them).
func validLLMLabel(s string) bool {
	if s == "" || len(s) > maxLLMLabelBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '_' {
			return false
		}
	}

	return true
}

// validateLLMRow checks one row's internal invariants.
func validateLLMRow(r *llmRow) error {
	requests, ok := sliceTotal(r.outcomes[:])
	if !ok {
		return malformed("LLM request outcome counters overflow")
	}
	if total, ok := sliceTotal(r.latency.counts); !ok || total != requests {
		return malformed("LLM request latency histogram total differs from the requests")
	}
	if r.usageRequests > requests {
		return malformed("more LLM requests with usage than requests")
	}
	if r.usageRequests == 0 && (r.promptTokens != 0 || r.completionTokens != 0) {
		return malformed("LLM request tokens without a request that reported usage")
	}
	if r.cacheReportingRequests > r.usageRequests {
		return malformed("more LLM requests with a cached token count than with usage")
	}
	if r.cachedPromptTokens > r.cacheReportedPromptTokens || r.cacheReportedPromptTokens > r.promptTokens {
		return malformed("LLM request cached tokens exceed the prompt tokens")
	}
	if r.cacheReportingRequests == 0 && r.cacheReportedPromptTokens != 0 {
		return malformed("LLM request cache sums without a request that reported a cached token count")
	}

	return nil
}

func buildLLMState(p *llmPayload) (llmState, error) {
	if err := validateDictionary("model", p.Models, MaxTrackedModels); err != nil {
		return llmState{}, err
	}
	if err := validateIDs("model", p.Models, maxModelIDBytes); err != nil {
		return llmState{}, err
	}

	st := initLLM(p.PeriodStartedAt)
	for _, name := range p.Models {
		st.trackedModels[name] = struct{}{}
	}
	st.oversizedIDFolds = p.OversizedIDFolds

	// The cap counts the distinct labels of the payload together with this
	// build's own known sets: whatever this build writes (any subset of the
	// known values plus values a newer build added) must restore, so a
	// payload can never fail its own restore.
	kinds, origins := map[string]struct{}{}, map[string]struct{}{}
	for _, k := range llmKinds {
		kinds[string(k)] = struct{}{}
	}
	for _, o := range llmOrigins {
		origins[string(o)] = struct{}{}
	}
	for i := range p.Rows {
		e := &p.Rows[i]
		if !validLLMLabel(e.Kind) || !validLLMLabel(e.Origin) {
			return llmState{}, malformed("LLM request row has an invalid kind or origin")
		}
		kinds[e.Kind], origins[e.Origin] = struct{}{}, struct{}{}
		if len(kinds) > maxLLMKinds || len(origins) > maxLLMOrigins {
			return llmState{}, malformed("LLM request rows exceed the kind or origin cap")
		}
		model, err := modelKeyOf(p.Models, e.Model)
		if err != nil {
			return llmState{}, err
		}
		row, err := llmRowFromPayload(e)
		if err != nil {
			return llmState{}, err
		}
		if err := validateLLMRow(row); err != nil {
			return llmState{}, err
		}
		key := llmKey{kind: LLMKind(e.Kind), origin: LLMOrigin(e.Origin), model: model}
		if _, dup := st.rows[key]; dup {
			return llmState{}, malformed("duplicate LLM request row")
		}
		st.rows[key] = row
	}

	return st, nil
}

func llmRowFromPayload(e *llmRowPayload) (*llmRow, error) {
	if len(e.Latency) != len(latencyEdges)+1 {
		return nil, malformed("LLM request latency histogram has %d bins, expected %d", len(e.Latency), len(latencyEdges)+1)
	}
	r := newLLMRow()
	r.outcomes = e.Outcomes
	copy(r.latency.counts, e.Latency)
	r.promptTokens, r.completionTokens, r.usageRequests = e.PromptTokens, e.CompletionTokens, e.UsageRequests
	r.cachedPromptTokens, r.cacheReportedPromptTokens = e.CachedPromptTokens, e.CacheReportedPromptTokens
	r.cacheReportingRequests = e.CacheReportingRequests

	return r, nil
}
