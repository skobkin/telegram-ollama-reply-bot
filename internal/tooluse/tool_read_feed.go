package tooluse

import (
	"context"
	"encoding/json"
	"time"

	"telegram-ollama-reply-bot/internal/content/feed"
	"telegram-ollama-reply-bot/internal/support/urlredact"
)

type readFeedItem struct {
	Title     string `json:"title,omitempty"`
	Link      string `json:"link,omitempty"`
	Published string `json:"published,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// readFeed returns the newest items of one feed. Items come newest first;
// entries without any date follow the dated ones and, since their age is
// unknown, are left out whenever since is set.
func (r *Runtime) readFeed(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if err := r.feedToolUnavailable(); err != nil {
		return toolResult{}, err
	}

	var payload struct {
		URL   string `json:"url"`
		Since string `json:"since"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &payload); err != nil {
		return toolResult{}, invalidArguments("Provide a JSON object matching the tool schema.")
	}

	var since time.Time
	if payload.Since != "" {
		parsed, err := time.Parse(time.RFC3339, payload.Since)
		if err != nil {
			return toolResult{}, invalidArguments("since must be an RFC3339 timestamp such as 2024-01-31T10:00:00Z")
		}
		since = parsed
	}

	limit := payload.Limit
	switch {
	case limit < 0:
		return toolResult{}, invalidArguments("limit must be a positive number")
	case limit == 0:
		limit = defaultFeedItemLimit
	case limit > maxFeedItemLimit:
		limit = maxFeedItemLimit
	}

	target, err := r.feedURLArg(ctx, callCtx, payload.URL)
	if err != nil {
		return toolResult{}, err
	}

	page, err := r.feeds.FetchFeed(ctx, target, feedFetchLimits(callCtx))
	if err != nil {
		return toolResult{}, feedFetchError(callCtx, target, err)
	}

	parsed, err := feed.Parse(page.Body, feedOptions(page))
	if err != nil {
		if callCtx.Logger != nil {
			callCtx.Logger.Warn("feed parse failed", "url_host", urlredact.Host(target))
		}

		return toolResult{}, NewToolError("invalid_feed", ErrorPermanent,
			"The document could not be read as a feed.", false,
			"If the URL is a web page, call find_feeds with it to get the feed URL.")
	}

	matched := make([]readFeedItem, 0, limit)
	total := 0
	for _, item := range parsed.Items {
		if !since.IsZero() && !item.Time.After(since) {
			continue
		}
		total++
		if len(matched) < limit {
			matched = append(matched, readFeedItem{
				Title:     item.Title,
				Link:      item.Link,
				Published: formatFeedTime(item.Time),
				Summary:   item.Summary,
			})
		}
	}

	summary := "Feed read"
	if total == 0 {
		summary = "No matching items in the feed"
	}
	result, kept := fitToBudget(len(matched), readFeedResultCharBudget, "items", func(keep int) toolResult {
		return toolResult{
			Status:  "ok",
			Summary: summary,
			Data: map[string]any{
				"feed_url":   page.URL,
				"feed_title": parsed.Title,
				"matched":    total,
				"returned":   keep,
				"items":      matched[:keep],
			},
		}
	})
	matched = matched[:kept]

	// The links the model was just shown are the only item links it may open
	// under known_only; the ones dropped above were never shown.
	links := make([]string, 0, len(matched))
	for _, item := range matched {
		if item.Link != "" {
			links = append(links, item.Link)
		}
	}
	r.rememberToolURLs(ctx, callCtx, links)

	logToolResult(callCtx, result,
		"url_host", urlredact.Host(page.URL),
		"items_total", len(parsed.Items),
		"items_returned", kept,
	)

	return result, nil
}
