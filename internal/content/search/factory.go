package search

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
)

// Source picks the searcher for a request's provider list. The list comes
// from the caller's settings snapshot, so an admin change applies to the
// next search.
type Source interface {
	// For returns the searcher for providers, in their order, or nil when
	// none of them can be used: search is off for that request.
	For(providers []string) Searcher
}

// Router is the Source of a deployment: it holds every provider whose API
// key is configured and builds each request's searcher from them.
type Router struct {
	providers []namedSearcher
	logger    *slog.Logger
	observer  Observer
}

// Observer is told how each provider call of a search ended: the providers
// the request selected, the one called, and its error (nil for a success).
type Observer func(selected []string, provider string, err error)

// SetObserver sets the observer of the provider calls, for the searchers For
// returns from now on. Like Remove it is meant for boot-time wiring and is
// not safe to call concurrently with For.
func (r *Router) SetObserver(observer Observer) {
	r.observer = observer
}

// NewRouter builds every provider that has an API key, in the order the
// search_providers setting lists them. Providers without a key are left out:
// the admin menu shows them as unavailable and requests skip them.
func NewRouter(cfg config.ProvidersConfig, client *http.Client, logger *slog.Logger) *Router {
	if logger == nil {
		logger = slog.Default()
	}

	router := &Router{logger: logger}
	if key := strings.TrimSpace(cfg.Tavily.APIKey); key != "" {
		router.providers = append(router.providers, namedSearcher{
			name:     adminconfig.SearchProviderTavily,
			searcher: NewTavilySearcher(client, key, logger.With("provider", adminconfig.SearchProviderTavily)),
		})
	}
	if key := strings.TrimSpace(cfg.Kagi.APIKey); key != "" {
		router.providers = append(router.providers, namedSearcher{
			name:     adminconfig.SearchProviderKagi,
			searcher: NewKagiSearcher(client, key, logger.With("provider", adminconfig.SearchProviderKagi)),
		})
	}

	return router
}

// Available lists the providers that have an API key.
func (r *Router) Available() []string {
	names := make([]string, 0, len(r.providers))
	for _, p := range r.providers {
		names = append(names, p.name)
	}

	return names
}

// Remove drops a provider, e.g. one whose key the boot probe rejected: it
// is no longer available and serves no request. It is meant for boot-time
// wiring, before the router serves requests, and is not safe to call
// concurrently with For or Available.
func (r *Router) Remove(name string) {
	r.providers = slices.DeleteFunc(r.providers, func(p namedSearcher) bool { return p.name == name })
}

// For returns the searcher for the named providers that have a key, in the
// given order: one is called directly, several fall back through a chain.
// Names without a key are skipped; with none left, For returns nil.
func (r *Router) For(providers []string) Searcher {
	selected := make([]namedSearcher, 0, len(providers))
	for _, name := range providers {
		for _, p := range r.providers {
			if p.name == name {
				selected = append(selected, p)

				break
			}
		}
	}

	r.observe(selected)

	switch len(selected) {
	case 0:
		return nil
	case 1:
		return selected[0].searcher
	default:
		return &ChainSearcher{searchers: selected, logger: r.logger.With("provider", "chain")}
	}
}

// observe wraps each selected searcher, so that a single provider and a
// chain report alike.
func (r *Router) observe(selected []namedSearcher) {
	if r.observer == nil {
		return
	}
	names := make([]string, 0, len(selected))
	for _, p := range selected {
		names = append(names, p.name)
	}
	for i, p := range selected {
		selected[i].searcher = observedSearcher{namedSearcher: p, selected: names, observer: r.observer}
	}
}

type observedSearcher struct {
	namedSearcher

	selected []string
	observer Observer
}

func (s observedSearcher) Search(ctx context.Context, req Request) (Result, error) {
	result, err := s.searcher.Search(ctx, req)
	s.observer(s.selected, s.name, err)

	return result, err
}

// ValidateAuth forwards the startup probe to a provider that has one.
func (s observedSearcher) ValidateAuth(ctx context.Context) error {
	if validator, ok := s.searcher.(AuthValidator); ok {
		return validator.ValidateAuth(ctx)
	}

	return nil
}

// Static returns a Source that always uses searcher, whatever the provider
// list; nil when searcher is nil. It serves fixed setups such as tests.
func Static(searcher Searcher) Source {
	if searcher == nil {
		return nil
	}

	return staticSource{searcher: searcher}
}

type staticSource struct{ searcher Searcher }

func (s staticSource) For([]string) Searcher { return s.searcher }
