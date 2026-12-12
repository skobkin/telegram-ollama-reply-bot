package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/content/feed"
	"telegram-ollama-reply-bot/internal/content/fetch"
	"telegram-ollama-reply-bot/internal/support/urlredact"
)

// This file holds what the two feed tools share: the fetch dependency, the
// settings-derived limits, error mapping, the presentation hook and result
// fitting. read_feed is in tool_read_feed.go, find_feeds in tool_find_feeds.go.

const (
	readFeedToolName  = "read_feed"
	findFeedsToolName = "find_feeds"

	defaultFeedItemLimit = 10
	maxFeedItemLimit     = 30
	// maxFeedsFound caps what find_feeds returns.
	maxFeedsFound = 10

	feedTitleRuneLimit   = 160
	feedSummaryRuneLimit = 300
)

// FeedFetcher is the download dependency of the feed tools; *fetch.Fetcher
// satisfies it, tests can inject stubs. Both methods go through the same
// SSRF policy, redirect checks, timeout and body limit as article fetching.
type FeedFetcher interface {
	// FetchFeed downloads a feed document, failing with fetch.ErrNotFeed for
	// anything else.
	FetchFeed(ctx context.Context, rawURL string, limits fetch.Limits) (*fetch.Page, error)
	// FetchPageOrFeed downloads an HTML page (decoded) or a feed document.
	FetchPageOrFeed(ctx context.Context, rawURL string, limits fetch.Limits) (*fetch.Page, error)
}

// AttachFeedFetcher wires the fetcher behind the feed tools and registers
// read_feed and find_feeds. It is a no-op when f is nil. Like the other Attach
// methods it runs after construction; re-calling replaces the fetcher.
func (r *Runtime) AttachFeedFetcher(f FeedFetcher) {
	if f == nil {
		return
	}
	r.feeds = f

	r.registry.Register(Definition{
		Name:             readFeedToolName,
		Description:      "Read an RSS, Atom or JSON feed and list its newest items first: title, link, publication time and a short summary. Use it to follow a blog, news source or release feed, or to see what is new since a time (pass since). Do not guess what a feed contains from its URL.",
		Parameters:       json.RawMessage(`{"type":"object","properties":{"url":{"type":"string","description":"HTTP or HTTPS URL of the feed itself, not of a web page."},"since":{"type":"string","description":"Optional RFC3339 timestamp: only items published after it are returned."},"limit":{"type":"integer","minimum":1,"maximum":30,"description":"Maximum number of items to return (default 10)."}},"required":["url"],"additionalProperties":false}`),
		InvocationPolicy: InvocationPolicyDiscretionary,
		Visibility:       VisibilityStandard,
		ResultCharBudget: readFeedResultCharBudget,
		Handler:          r.readFeed,
		Resolve:          feedPresentation,
	})
	r.registry.Register(Definition{
		Name:             findFeedsToolName,
		Description:      "Find the RSS, Atom or JSON feeds a web page offers. Give the page's address; the result lists feed URLs to pass to read_feed. Use it when a user asks to follow or check a site and you do not have its feed URL.",
		Parameters:       json.RawMessage(`{"type":"object","properties":{"url":{"type":"string","description":"HTTP or HTTPS URL of a web page (or of a feed)."}},"required":["url"],"additionalProperties":false}`),
		InvocationPolicy: InvocationPolicyDiscretionary,
		Visibility:       VisibilityStandard,
		ResultCharBudget: findFeedsResultCharBudget,
		Handler:          r.findFeeds,
		Resolve:          feedPresentation,
	})
}

// knownOnlyFeedRule is the known_only restriction as it applies to the feed
// tools.
const knownOnlyFeedRule = "Only a URL that a user posted in this chat, or that a web search or find_feeds returned, can be used: pass it exactly as it appears there, and never compose, guess or edit one."

// feedPresentation hides a feed tool when URL fetching is off and describes
// the restriction when only known URLs may be opened, as fetchURLPresentation
// does for the fetch tool.
func feedPresentation(call CallContext, p Presentation) (Presentation, bool) {
	switch call.urlFetchPolicy() {
	case adminconfig.URLFetchOff:
		return p, false
	case adminconfig.URLFetchKnownOnly:
		p.Description += " " + knownOnlyFeedRule
	}

	return p, true
}

// feedFetchLimits are the run's fetch limits, the ones article fetching uses.
func feedFetchLimits(callCtx CallContext) fetch.Limits {
	settings := adminconfig.DefaultRuntimeSettings()
	if callCtx.run != nil {
		settings = callCtx.run.runtime
	}

	return extractor.OptionsFor(settings).Fetch
}

// urlInText matches URLs quoted inside an error message. Fetcher errors are
// sanitized sentinels, but a logged error must never carry a full URL (path
// and query can hold private values), so any that slips through is replaced.
var urlInText = regexp.MustCompile(`(?i)https?://[^\s"<>]+`)

// feedFetchError turns a fetch failure into a model-safe tool error. Context
// errors pass through for ClassifyError; nothing of the cause (addresses,
// redirect targets, URL) reaches the model.
func feedFetchError(callCtx CallContext, rawURL string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	if callCtx.Logger != nil {
		callCtx.Logger.Warn("feed fetch failed", "url_host", urlredact.Host(rawURL), "error", urlInText.ReplaceAllString(err.Error(), "[url]"))
	}

	switch {
	case errors.Is(err, fetch.ErrNotFeed):
		return NewToolError("not_a_feed", ErrorPermanent,
			"The URL does not return an RSS, Atom or JSON feed.", false,
			"If it is a web page, call find_feeds with it to get the feed URL.")
	case errors.Is(err, fetch.ErrBlocked):
		return NewToolError("url_blocked", ErrorPermanent,
			"The network policy does not allow this address.", false, "")
	case errors.Is(err, fetch.ErrBodyTooLarge):
		return NewToolError("document_too_large", ErrorPermanent,
			"The document is larger than the download limit.", false, "")
	case errors.Is(err, fetch.ErrRedirectLimit):
		return NewToolError("too_many_redirects", ErrorPermanent,
			"The address redirects too many times.", false, "")
	case errors.Is(err, fetch.ErrUnsupported):
		return NewToolError("unsupported_url", ErrorPermanent,
			"The address is not a supported web page or feed.", false, "")
	default:
		return NewToolError("fetch_failed", ErrorTransient,
			"The address could not be fetched.", true, "Retry at most once.")
	}
}

// feedURLArg decodes the url argument shared by both tools, checks it is an
// http(s) URL and applies the run's URL fetch policy. It returns the URL to
// request.
func (r *Runtime) feedURLArg(ctx context.Context, callCtx CallContext, raw string) (string, error) {
	if !isValidToolURL(raw) {
		return "", invalidArguments("url must use http or https")
	}

	return r.permittedFetchURL(ctx, callCtx, raw)
}

// feedToolUnavailable is the error of a call that reaches a feed tool without
// a fetcher. Attach registers the tools only with one, so this is a guard.
func (r *Runtime) feedToolUnavailable() error {
	if r.feeds == nil {
		return NewToolError("tool_unavailable", ErrorUnavailable, "Feed reading is unavailable.", false, "")
	}

	return nil
}

// fitToBudget renders the result with as many leading entries of
// data.<listKey> as fit the budget, dropping whole trailing entries instead of
// cutting text. Each candidate is measured as the generic serializer will see
// it, Truncated and Reductions included, and is accepted only when the
// serializer would deliver it unchanged: the caller remembers the URLs of the
// entries kept, so none of them may be removed after this. It returns the
// rendered result and how many entries it kept. Only when not even zero
// entries fit does the serializer reduce the result further, and then no
// entry URL is left to remember.
func fitToBudget(total, budget int, listKey string, render func(keep int) toolResult) (toolResult, int) {
	for keep := total; ; keep-- {
		result := render(keep)
		if keep < total {
			result.Truncated = true
			result.Reductions = map[string]int{"data." + listKey: total - keep}
		}
		if keep == 0 {
			return result, keep
		}
		if _, preparation := prepareResult(result, budget); preparation == ResultPreparationComplete {
			return result, keep
		}
	}
}

// formatFeedTime renders a feed time as RFC3339 UTC; the zero time is "".
func formatFeedTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.UTC().Format(time.RFC3339)
}

// feedOptions bound the text taken from a feed document.
func feedOptions(page *fetch.Page) feed.Options {
	return feed.Options{
		BaseURL:         page.URL,
		MaxTitleRunes:   feedTitleRuneLimit,
		MaxSummaryRunes: feedSummaryRuneLimit,
		ContentType:     page.ContentType,
	}
}
