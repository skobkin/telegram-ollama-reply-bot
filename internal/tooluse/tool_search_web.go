package tooluse

import (
	"context"
	"encoding/json"
	"strings"

	"telegram-ollama-reply-bot/internal/content/search"
)

func (r *Runtime) searchWeb(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	searcher := r.runSearcher(callCtx.run)
	if searcher == nil {
		return toolResult{}, NewToolError("tool_unavailable", ErrorUnavailable, "Web search is unavailable.", false, "")
	}

	var payload struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(args, &payload); err != nil {
		return toolResult{}, invalidArguments("Provide a JSON object matching the tool schema.")
	}

	payload.Query = strings.TrimSpace(payload.Query)
	if payload.Query == "" {
		return toolResult{}, invalidArguments("query is required")
	}

	searchResult, err := searcher.Search(ctx, search.Request{
		Query:      payload.Query,
		MaxResults: payload.MaxResults,
	})
	if err != nil {
		return toolResult{}, err
	}

	r.rememberSearchURLs(ctx, callCtx, searchResult)

	result := toolResult{
		Status:  "ok",
		Summary: "Web search completed",
		Data:    searchResult,
	}
	logToolResult(callCtx, result, "results_count", len(searchResult.Results))

	return result, nil
}

// rememberSearchURLs records the result URLs as ones the model may open under
// known_only; see rememberToolURLs.
func (r *Runtime) rememberSearchURLs(ctx context.Context, callCtx CallContext, result search.Result) {
	urls := make([]string, 0, len(result.Results))
	for _, item := range result.Results {
		urls = append(urls, item.URL)
	}
	r.rememberToolURLs(ctx, callCtx, urls)
}

// webSearchPresentation gates search_web on the run's web search permission.
// The permission can only narrow availability: the run must also have a
// searcher, i.e. at least one selected provider with an API key.
func (r *Runtime) webSearchPresentation(call CallContext, p Presentation) (Presentation, bool) {
	if call.run == nil || !call.run.webSearchEnabled || r.runSearcher(call.run) == nil {
		return p, false
	}

	return p, true
}

// runSearcher returns the searcher for the run's provider list (its settings
// snapshot), or nil when search is off for the run: no source, no run, or no
// listed provider with an API key.
func (r *Runtime) runSearcher(run *runState) search.Searcher {
	if r.searchSource == nil || run == nil {
		return nil
	}

	return r.searchSource.For(run.runtime.SearchProviders)
}
