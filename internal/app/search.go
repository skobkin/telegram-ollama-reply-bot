package app

import (
	"context"
	"log/slog"
	"slices"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/search"
)

// searchProviderKeyVars names the variable that enables each provider.
var searchProviderKeyVars = map[string]string{
	adminconfig.SearchProviderTavily: "PROVIDERS__TAVILY__API_KEY",
	adminconfig.SearchProviderKagi:   "PROVIDERS__KAGI__API_KEY",
}

// searchProviderRejectedReason explains in the admin menu why a provider
// with a key cannot be used. It names the variable, never its value.
func searchProviderRejectedReason(name string) string {
	return "its API key was rejected at start, check " + searchProviderKeyVars[name]
}

// searchProviderSet is the part of search.Router the boot probe needs.
type searchProviderSet interface {
	For(providers []string) search.Searcher
	Remove(name string)
}

// probeSearchProviders checks the key of each selected provider that has
// one, one provider at a time. A provider that rejects its key (or has no
// credits left) is removed with a warning instead of stopping the boot: the
// selection lives in the database, so a bot that cannot start could not be
// reconfigured. A probe that merely fails keeps the provider. It returns the
// removed providers with the reason the admin menu shows.
func probeSearchProviders(ctx context.Context, providers searchProviderSet, selected []string, logger *slog.Logger) map[string]string {
	rejected := map[string]string{}
	for _, name := range selected {
		searcher := providers.For([]string{name})
		if searcher == nil {
			continue
		}
		if err := verifySearcherAuth(ctx, searcher, logger); err != nil {
			logger.Warn("search provider rejected its API key, it is skipped until the key is fixed and the bot restarts",
				"provider", name, "error", err)
			providers.Remove(name)
			rejected[name] = searchProviderRejectedReason(name)
		}
	}

	return rejected
}

// searchWiring returns the tool's search source and records, in the
// deployment both admin UIs read, which providers have no API key. A provider
// without one is shown as unavailable with the variable that enables it, and
// one whose key was rejected at boot with that reason. With no key at all the
// web search settings are hidden and the tool is not registered (nil source,
// as an untyped interface value); when keys exist but all were rejected, the
// settings stay visible so the admin sees why search is off.
func searchWiring(router *search.Router, rejected map[string]string, deployment *adminconfig.Deployment) search.Source {
	available := router.Available()
	if len(available) == 0 && len(rejected) == 0 {
		deployment.HideWebSearch = true

		return nil
	}

	for _, option := range adminconfig.SearchProviderEnumOptions() {
		if slices.Contains(available, option.Value) {
			continue
		}
		reason, wasRejected := rejected[option.Value]
		if !wasRejected {
			reason = "no API key, set " + searchProviderKeyVars[option.Value]
		}
		deployment.MarkUnavailable("search_providers", option.Value, reason)
	}

	return router
}
