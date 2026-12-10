package app

import (
	"slices"

	"telegram-ollama-reply-bot/internal/adminconfig"
	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/content/search"
)

// searchProviderKeyVars names the variable that enables each provider.
var searchProviderKeyVars = map[string]string{
	adminconfig.SearchProviderTavily: "PROVIDERS__TAVILY__API_KEY",
	adminconfig.SearchProviderKagi:   "PROVIDERS__KAGI__API_KEY",
}

// searchWiring returns the tool's search source and the admin menu options
// for the providers that have an API key. A provider without one is shown
// as unavailable with the variable that enables it; with no key at all the
// web search settings are hidden and the tool is not registered (nil
// source, as an untyped interface value).
func searchWiring(router *search.Router) (search.Source, []core.ControllerOption) {
	available := router.Available()
	if len(available) == 0 {
		return nil, []core.ControllerOption{core.WithHiddenWebSearch()}
	}

	var opts []core.ControllerOption
	for _, option := range adminconfig.SearchProviderEnumOptions() {
		if slices.Contains(available, option.Value) {
			continue
		}
		opts = append(opts, core.WithUnavailableOption("search_providers", option.Value,
			"no API key, set "+searchProviderKeyVars[option.Value]))
	}

	return router, opts
}
