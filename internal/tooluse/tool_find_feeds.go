package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"

	"telegram-ollama-reply-bot/internal/content/feed"
	"telegram-ollama-reply-bot/internal/content/fetch"
	"telegram-ollama-reply-bot/internal/support/urlredact"
)

// feedProbePaths are tried in this order on the page's origin when the page
// advertises no feed: the common locations of WordPress (/feed), static site
// generators (/rss.xml, /atom.xml, /feed.xml) and Hugo (/index.xml). The first
// one that parses as a feed ends the search, so the list caps the extra
// requests.
var feedProbePaths = []string{"/feed", "/rss.xml", "/atom.xml", "/feed.xml", "/index.xml"}

type foundFeed struct {
	URL   string `json:"url"`
	Type  string `json:"type,omitempty"`
	Title string `json:"title,omitempty"`
}

// findFeeds lists the feeds a page advertises. A URL that is itself a feed is
// returned as the only result. A page that advertises none gets at most
// len(feedProbePaths) probe requests on its origin, and the first probe that
// parses as a feed is the result.
func (r *Runtime) findFeeds(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if err := r.feedToolUnavailable(); err != nil {
		return toolResult{}, err
	}

	var payload struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(args, &payload); err != nil {
		return toolResult{}, invalidArguments("Provide a JSON object matching the tool schema.")
	}

	target, err := r.feedURLArg(ctx, callCtx, payload.URL)
	if err != nil {
		return toolResult{}, err
	}

	limits := feedFetchLimits(callCtx)
	page, err := r.feeds.FetchPageOrFeed(ctx, target, limits)
	if err != nil {
		return toolResult{}, feedFetchError(callCtx, target, err)
	}

	var (
		found []foundFeed
		via   string
	)
	if page.IsFeed {
		// The URL is itself a feed, if its content really parses as one.
		parsed, parseErr := feed.Parse(page.Body, feedOptions(page))
		if parseErr != nil {
			return toolResult{}, NewToolError("not_a_page", ErrorPermanent,
				"The URL returned neither a web page nor a feed.", false,
				"Use the address of the web page itself.")
		}
		found, via = []foundFeed{{URL: page.URL, Type: parsed.Format, Title: parsed.Title}}, "itself"
	} else {
		for _, link := range feed.Discover(page.Body, page.URL, maxFeedsFound) {
			found = append(found, foundFeed{URL: link.URL, Type: link.Format, Title: link.Title})
		}
		via = "advertised"
		if len(found) == 0 {
			var probeErr error
			if found, probeErr = r.probeFeeds(ctx, page.URL, limits); probeErr != nil {
				return toolResult{}, probeErr
			}
			via = "probed"
		}
	}

	summary := "Feeds found"
	if len(found) == 0 {
		summary, via = "No feeds found on this page", "none"
	}
	result, kept := fitToBudget(len(found), findFeedsResultCharBudget, "feeds", func(keep int) toolResult {
		return toolResult{
			Status:  "ok",
			Summary: summary,
			Data: map[string]any{
				"page_url": page.URL,
				"found_by": via,
				"count":    keep,
				"feeds":    found[:keep],
			},
		}
	})
	found = found[:kept]

	urls := make([]string, 0, len(found))
	for _, item := range found {
		urls = append(urls, item.URL)
	}
	r.rememberToolURLs(ctx, callCtx, urls)

	logToolResult(callCtx, result, "url_host", urlredact.Host(page.URL), "feeds_found", kept, "found_by", via)

	return result, nil
}

// probeFeeds tries the well-known feed paths on the origin of pageURL, one
// request each, and stops at the first that parses as a feed. Only a
// cancelled or expired context stops the search with an error: every other
// failure just means there is no feed there.
func (r *Runtime) probeFeeds(ctx context.Context, pageURL string, limits fetch.Limits) ([]foundFeed, error) {
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil, nil //nolint:nilerr // an unparseable final URL has no origin to probe
	}

	for _, path := range feedProbePaths {
		probe := url.URL{Scheme: base.Scheme, Host: base.Host, Path: path}
		page, err := r.feeds.FetchFeed(ctx, probe.String(), limits)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}

			continue
		}
		parsed, err := feed.Parse(page.Body, feedOptions(page))
		if err != nil {
			continue
		}

		return []foundFeed{{URL: page.URL, Type: parsed.Format, Title: parsed.Title}}, nil
	}

	return nil, nil
}
