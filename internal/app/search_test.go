package app

import (
	"net/http"
	"strings"
	"testing"

	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/search"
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
	source, opts := searchWiring(kagiOnly)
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
	source, opts = searchWiring(none)
	if source != nil {
		t.Fatal("no provider key means no search source")
	}
	if !applyControllerOptions(opts).HideWebSearch {
		t.Fatal("web search settings must be hidden without any provider key")
	}
}
