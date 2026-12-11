package extractor

import (
	"context"
	"errors"
	"log/slog"
	"math"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/fetch"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/support/errreport"
	"telegram-ollama-reply-bot/internal/support/urlredact"

	"github.com/getsentry/sentry-go"
)

// ErrExtractFailed is returned when the pipeline could not produce any
// usable article.
var ErrExtractFailed = errors.New("extraction failed")

// Fetcher is the fetch dependency of the pipeline; *fetch.Fetcher satisfies
// it, tests can inject stubs.
type Fetcher interface {
	Fetch(ctx context.Context, rawURL string, limits fetch.Limits) (*fetch.Page, error)
}

// Options shapes one extraction. They come from the caller's settings
// snapshot, so an admin change applies to the next request.
type Options struct {
	// Backends names the extractors to run, in preferred order. Names the
	// pipeline was not built with are skipped; empty means every built
	// backend in build order.
	Backends []string
	// Fetch bounds the page download.
	Fetch fetch.Limits
}

// OptionsFor builds the extraction options from a settings snapshot.
func OptionsFor(settings adminconfig.RuntimeSettings) Options {
	return Options{
		Backends: settings.ContentExtractors,
		Fetch: fetch.Limits{
			Timeout:      settings.FetchTimeout,
			MaxBodyBytes: settings.FetchMaxBodyBytes,
			MaxRedirects: settings.FetchMaxRedirects,
			UserAgent:    settings.FetchUserAgent,
		},
	}
}

// Article is the extraction result delivered to consumers.
//
// Text is the plain rendering (kept for compatibility); Markdown carries the
// structure-preserving rendering derived from the winning extraction and is
// the preferred content for LLM consumption. URL is the final URL the page
// was fetched from (post-redirect); Backend names the engine that won.
type Article struct {
	Title    string
	Text     string
	Markdown string
	URL      string
	Backend  string
}

// Extractor is the consumer-facing extraction API: it takes a URL and does
// everything needed to return the article — fetching (via the shared SSRF
// policy fetcher) and content extraction (via the configured backends).
type Extractor interface {
	GetArticleFromURL(ctx context.Context, url string, opts Options) (Article, error)
}

// Pipeline fetches once and runs the requested extraction backends in order
// over the fetched page. The requested order is the candidate set, the base
// order, and the tiebreak: built-in evaluators re-rank it per page from
// cheap post-fetch signals (selector.go). The first result passing the
// quality gate wins; when none does, the highest-scoring non-empty result is
// delivered as a rescue instead of failing, with exact score ties resolved
// in the per-page voted order.
type Pipeline struct {
	fetcher  Fetcher
	backends []Backend
	selector *selector
	logger   *slog.Logger
}

// NewPipeline composes the extraction stack.
func NewPipeline(fetcher Fetcher, backends []Backend, logger *slog.Logger) *Pipeline {
	if logger == nil {
		logger = slog.Default().With("pkg", "content/extractor")
	}

	return &Pipeline{
		fetcher:  fetcher,
		backends: backends,
		selector: newSelector(),
		logger:   logger,
	}
}

// GetArticleFromURL fetches the URL once through the shared policy fetcher
// and extracts the article with the requested backends.
func (p *Pipeline) GetArticleFromURL(ctx context.Context, url string, opts Options) (Article, error) {
	logger := p.logger
	if ctx != nil {
		logger = logging.FromContext(ctx, p.logger).With("backend", "pipeline")
	}

	logger.Info("extracting article", "url_host", urlredact.Host(url))

	backends := p.requested(opts.Backends)
	if len(backends) == 0 {
		return Article{}, ErrExtractFailed
	}

	page, err := p.fetcher.Fetch(ctx, url, opts.Fetch)
	if err != nil {
		logger.Warn("page fetch failed", "url_host", urlredact.Host(url), "error", err)
		// A fetch failure is reported once, here, where its cause is known;
		// backends report their own parse errors, and callers log
		// ErrExtractFailed without capturing it again. Routine outcomes stay
		// log-only: a URL refused by the fetch policy (here) and a page every
		// backend abstains from (below) are expected behavior, not defects.
		if !errors.Is(err, fetch.ErrBlocked) {
			errreport.Capture(err)
		}

		return Article{}, ErrExtractFailed
	}

	var (
		best      Content
		bestScore = math.Inf(-1) // any non-empty result can be rescued
		bestName  string
	)

	order := p.selector.order(extractFeatures(page), backends)
	// Guarded: slog evaluates arguments before the level check, and
	// order.names() would otherwise allocate on every request.
	if logger.Enabled(ctx, slog.LevelDebug) {
		logger.Debug("backend order selected", "order", order.names(), "votes", order.Votes, "evaluators", order.Fired)
	}

	for _, backend := range order.Backends {
		// Cancellation surfaces between CPU stages; backends themselves do
		// not spawn goroutines, so there is nothing to leak.
		if err := ctx.Err(); err != nil {
			logger.Warn("extraction canceled", "url_host", urlredact.Host(url), "error", err)

			return Article{}, err
		}

		name := backend.Name()
		content, err := backend.Extract(ctx, page)
		if err != nil {
			// The backend already logged and reported the underlying cause;
			// the sentinel error carries no context, so capturing it here
			// would only duplicate the event.
			logger.Warn("backend extraction failed", "backend", name, "url_host", urlredact.Host(url), "error", err)

			continue
		}
		// Emptiness is the producing backend's call first (some engines render
		// wrapper markup even for empty pages); structure is the fallback
		// check for results that leave the flag unset.
		if content.Empty || !content.nonEmpty() {
			logger.Debug("backend produced empty content", "backend", name, "url", url)

			continue
		}

		score := contentScore(content)
		logger.Debug("backend scored", "backend", name, "score", score, "text_length", len(content.Text))

		if acceptable(content, score) {
			logger.Info("article extracted", "backend", name, "text_length", len(content.Text))

			return p.buildArticle(content, page.URL, name, logger)
		}

		if score > bestScore {
			best, bestScore, bestName = content, score, name
		}
	}

	// Rescue: nothing passed the gate, but a non-empty result exists — a
	// weak extraction still beats failing the request outright.
	if best.nonEmpty() {
		logger.Info("no backend passed the quality gate, using best result", "backend", bestName, "score", bestScore)

		return p.buildArticle(best, page.URL, bestName, logger)
	}

	// Every backend failed or abstained. A failure with a cause was already
	// reported by its backend; an abstention is routine for unextractable
	// pages, so this outcome is logged but deliberately not captured.
	logger.Error("all extractors failed", "url_host", urlredact.Host(url))

	return Article{}, ErrExtractFailed
}

// buildArticle renders the winning content into the consumer-facing Article.
// A Markdown rendering failure never fails the request: Text is still
// delivered and the error is logged.
func (p *Pipeline) buildArticle(
	content Content,
	finalURL string,
	backendName string,
	logger *slog.Logger,
) (Article, error) {
	markdown, err := renderMarkdown(content.HTML, finalURL)
	if err != nil {
		logger.Warn("markdown rendering failed", "backend", backendName, "url_host", urlredact.Host(finalURL), "error", err)
		sentry.CaptureException(err)
	}

	return Article{
		Title:    content.Title,
		Text:     content.Text,
		Markdown: markdown,
		URL:      finalURL,
		Backend:  backendName,
	}, nil
}

// requested returns the built backends named in names, in that order; empty
// names means every built backend.
func (p *Pipeline) requested(names []string) []Backend {
	if len(names) == 0 {
		return p.backends
	}

	selected := make([]Backend, 0, len(names))
	for _, name := range names {
		for _, backend := range p.backends {
			if backend.Name() == name {
				selected = append(selected, backend)

				break
			}
		}
	}

	return selected
}
