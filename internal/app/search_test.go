package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/provider"
)

func applyControllerOptions(opts []core.ControllerOption) core.ControllerOptions {
	var o core.ControllerOptions
	for _, opt := range opts {
		opt(&o)
	}

	return o
}

// A provider without an API key is shown but cannot be picked, with the
// variable that would enable it; with no key at all, the web search settings
// are hidden and the tool gets no source.
func TestSearchWiringFollowsTheConfiguredKeys(t *testing.T) {
	t.Parallel()

	kagiOnly := search.NewRouter(config.ProvidersConfig{Kagi: config.KagiProviderConfig{APIKey: "k"}}, http.DefaultClient, nil)
	source, opts := searchWiring(kagiOnly, nil)
	if source == nil {
		t.Fatal("a provider with a key must give the tool a source")
	}
	o := applyControllerOptions(opts)
	if o.HideWebSearch {
		t.Fatal("web search must stay visible while a provider has a key")
	}
	if reason := o.Unavailable["search_providers"]["tavily"]; !strings.Contains(reason, "PROVIDERS__TAVILY__API_KEY") {
		t.Fatalf("tavily must name its missing key, got %q", reason)
	}
	if _, marked := o.Unavailable["search_providers"]["kagi"]; marked {
		t.Fatal("kagi has a key and must be selectable")
	}

	none := search.NewRouter(config.ProvidersConfig{}, http.DefaultClient, nil)
	source, opts = searchWiring(none, nil)
	if source != nil {
		t.Fatal("no provider key means no search source")
	}
	if !applyControllerOptions(opts).HideWebSearch {
		t.Fatal("web search settings must be hidden without any provider key")
	}
}

// fakeSearchProviders is a provider set whose searchers are stubs.
type fakeSearchProviders struct {
	searchers map[string]*stubValidatingSearcher
	removed   []string
}

func (f *fakeSearchProviders) For(providers []string) search.Searcher {
	if len(providers) != 1 {
		panic("the boot probe checks one provider at a time")
	}
	if s, ok := f.searchers[providers[0]]; ok && !slices.Contains(f.removed, providers[0]) {
		return s
	}

	return nil
}

func (f *fakeSearchProviders) Remove(name string) { f.removed = append(f.removed, name) }

// A provider that rejects its key at boot is skipped with a warning instead
// of stopping the bot; a provider that merely fails the probe is kept, and a
// provider the settings do not select is not probed.
func TestProbeSearchProvidersSkipsARejectedKey(t *testing.T) {
	t.Parallel()

	tavily := &stubValidatingSearcher{validateErr: provider.NewError("tavily", provider.ErrorKindCreditsExhausted)}
	kagi := &stubValidatingSearcher{validateErr: provider.NewError("kagi", provider.ErrorKindUpstreamUnavailable)}
	providers := &fakeSearchProviders{searchers: map[string]*stubValidatingSearcher{"tavily": tavily, "kagi": kagi}}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	rejected := probeSearchProviders(context.Background(), providers, []string{"tavily", "kagi", "unknown"}, logger)

	if len(providers.removed) != 1 || providers.removed[0] != "tavily" {
		t.Fatalf("removed = %v, want [tavily]", providers.removed)
	}
	if reason := rejected["tavily"]; !strings.Contains(reason, "PROVIDERS__TAVILY__API_KEY") {
		t.Fatalf("the reason must name the key variable, got %q", reason)
	}
	if _, ok := rejected["kagi"]; ok {
		t.Fatal("a transient probe failure must keep the provider")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "provider=tavily") {
		t.Fatalf("want a warning naming the provider, got:\n%s", logs.String())
	}

	unselected := &stubValidatingSearcher{}
	providers = &fakeSearchProviders{searchers: map[string]*stubValidatingSearcher{"kagi": unselected}}
	probeSearchProviders(context.Background(), providers, []string{"tavily"}, logger)
	if unselected.probes.Load() != 0 {
		t.Fatal("a provider the settings do not select must not be probed")
	}
}

// A provider whose key was rejected is shown with that reason. When every
// key was rejected, the web search settings stay visible so the admin sees
// why search is off.
func TestSearchWiringShowsARejectedKey(t *testing.T) {
	t.Parallel()

	router := search.NewRouter(config.ProvidersConfig{Tavily: config.TavilyProviderConfig{APIKey: "t"}}, http.DefaultClient, nil)
	router.Remove("tavily")
	_, opts := searchWiring(router, map[string]string{"tavily": searchProviderRejectedReason("tavily")})

	o := applyControllerOptions(opts)
	if o.HideWebSearch {
		t.Fatal("web search must stay visible when keys were rejected")
	}
	if reason := o.Unavailable["search_providers"]["tavily"]; !strings.Contains(reason, "rejected") {
		t.Fatalf("tavily must say its key was rejected, got %q", reason)
	}
	if reason := o.Unavailable["search_providers"]["kagi"]; !strings.Contains(reason, "PROVIDERS__KAGI__API_KEY") {
		t.Fatalf("kagi must name its missing key, got %q", reason)
	}
}
