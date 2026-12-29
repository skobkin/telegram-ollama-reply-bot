package statistics

import (
	"encoding/json"
	"fmt"
	"time"
)

// Schema and version of the LLM request statistics export. Any shape change
// bumps the version.
const (
	LLMSchemaName    = "tg-llm-bot/llm-request-statistics"
	LLMSchemaVersion = 2
)

// LLMJSON renders the versioned LLM request export for one snapshot and the
// filter it was taken under. It is a presenter: callers snapshot first, then
// render the same immutable value (the observation period start and the
// reset count travel in the snapshot's observation_period).
func LLMJSON(snapshot LLMSnapshot, filter LLMFilter) ([]byte, error) {
	envelope := llmExport{
		Schema:         LLMSchemaName,
		Version:        LLMSchemaVersion,
		GeneratedAt:    snapshot.GeneratedAt,
		FiltersApplied: llmFiltersOf(filter),
		LLMSnapshot:    snapshot,
		Notes:          llmNotes(),
	}

	data, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("serialize LLM request export: %w", err)
	}

	return data, nil
}

type llmExport struct {
	Schema         string     `json:"schema"`
	Version        int        `json:"version"`
	GeneratedAt    time.Time  `json:"generated_at"`
	FiltersApplied llmFilters `json:"filters_applied"`
	LLMSnapshot
	Notes llmExportNotes `json:"notes"`
}

// llmFilters documents the active filters (empty = unfiltered).
type llmFilters struct {
	Kind   string `json:"kind,omitempty"`
	Origin string `json:"origin,omitempty"`
	Model  string `json:"model,omitempty"`
}

func llmFiltersOf(f LLMFilter) llmFilters {
	return llmFilters{Kind: string(f.Kind), Origin: string(f.Origin), Model: f.Model}
}

type llmExportNotes struct {
	Percentiles string `json:"percentiles"`
	Latency     string `json:"latency"`
	Outcomes    string `json:"outcomes"`
	Tokens      string `json:"tokens"`
	Kinds       string `json:"kinds"`
	Overflow    string `json:"overflow"`
	Persistence string `json:"persistence"`
	Privacy     string `json:"privacy"`
}

func llmNotes() llmExportNotes {
	return llmExportNotes{
		Percentiles: "percentiles are histogram approximations; at_least_ms is the terminal open-bin lower bound; null = no data",
		Latency:     "wall-clock duration of the whole request as seen by the bot, for every outcome including timeouts and failures",
		Outcomes:    "ok, timeout (deadline exceeded), canceled (context canceled), failed (any other error); timeout_rate and failure_rate are shares of all requests",
		Tokens:      "token sums and averages cover only requests whose backend reported usage (usage_requests); null = none reported. cached_prompt_share is cached_prompt_tokens over cache_reported_prompt_tokens, the prompt tokens of the requests that reported a cached count (cache_reporting_requests); null = none reported",
		Kinds:       "chat = first generation request of a turn, tool_turn = later requests after tool results, summary, image, router = System One decisions; image recognizers that bypass the LLM service are not measured",
		Overflow:    "models beyond the tracked set (or with an oversized identifier) share the overflow bucket (model null, model_overflow true); their attribution is unknown",
		Persistence: "statistics are persistent aggregates; recently collected observations can be lost after an abrupt termination",
		Privacy:     "aggregates only: no prompts, model output, message text, error text, chat or user identifiers, request IDs or per-request timestamps",
	}
}
