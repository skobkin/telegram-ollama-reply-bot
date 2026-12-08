package config

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadUsesFeatureDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.LLM.Features.Chat.Model != "gemma4:e4b" {
		t.Fatalf("unexpected chat model: %q", cfg.LLM.Features.Chat.Model)
	}
	if cfg.LLM.Features.Summarize.Model != "gemma4:e4b" {
		t.Fatalf("expected summarize model to inherit chat model, got %q", cfg.LLM.Features.Summarize.Model)
	}
	if cfg.LLM.Features.ImageRecognition.Model != "gemma4:e4b" {
		t.Fatalf("expected image recognition model to inherit chat model, got %q", cfg.LLM.Features.ImageRecognition.Model)
	}

	if cfg.LLM.ToolLoopMaxIterations != 6 {
		t.Fatalf("expected tool loop max iterations default to be 6, got %d", cfg.LLM.ToolLoopMaxIterations)
	}
}

func TestLoadUsesFeatureDefaultsForEmptyOptionalModels(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("LLM__FEATURES__SUMMARIZE__MODEL", "")
	t.Setenv("LLM__FEATURES__IMAGE_RECOGNITION__MODEL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.LLM.Features.Summarize.Model != "gemma4:e4b" {
		t.Fatalf("expected empty summarize model to inherit chat model, got %q", cfg.LLM.Features.Summarize.Model)
	}
	if cfg.LLM.Features.ImageRecognition.Model != "gemma4:e4b" {
		t.Fatalf("expected empty image recognition model to inherit chat model, got %q", cfg.LLM.Features.ImageRecognition.Model)
	}
}

func TestLoadUsesExplicitFeatureModels(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__FEATURES__SUMMARIZE__MODEL", "summary-model")
	t.Setenv("LLM__FEATURES__IMAGE_RECOGNITION__MODEL", "vision-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN", "secret")
	t.Setenv("LLM__TOOL_LOOP_MAX_ITERATIONS", "9")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.LLM.Backends.OpenAICompat.BaseURL != "http://openai-compat.internal/v1" {
		t.Fatalf("unexpected openai-compatible base url: %q", cfg.LLM.Backends.OpenAICompat.BaseURL)
	}

	if cfg.LLM.Features.Chat.Model != "chat-model" {
		t.Fatalf("unexpected chat model: %q", cfg.LLM.Features.Chat.Model)
	}
	if cfg.LLM.Features.Summarize.Model != "summary-model" {
		t.Fatalf("unexpected summarize model: %q", cfg.LLM.Features.Summarize.Model)
	}
	if cfg.LLM.Features.ImageRecognition.Model != "vision-model" {
		t.Fatalf("unexpected image recognition model: %q", cfg.LLM.Features.ImageRecognition.Model)
	}

	if cfg.LLM.ToolLoopMaxIterations != 9 {
		t.Fatalf("unexpected tool loop max iterations: %d", cfg.LLM.ToolLoopMaxIterations)
	}
}

func TestDockerfileDoesNotBakeFeatureModelDefaults(t *testing.T) {
	data, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}

	for _, name := range []string{
		"LLM__FEATURES__CHAT__MODEL",
		"LLM__FEATURES__SUMMARIZE__MODEL",
		"LLM__FEATURES__IMAGE_RECOGNITION__MODEL",
	} {
		if strings.Contains(string(data), name+"=") {
			t.Fatalf("Dockerfile must not define %s default", name)
		}
	}
}

func TestLoadUsesStateDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.State.HistoryStreamsMax != 1024 {
		t.Fatalf("unexpected history streams max: %d", cfg.State.HistoryStreamsMax)
	}
	if cfg.State.ImageCacheTTL <= 0 {
		t.Fatalf("expected positive image cache ttl, got %s", cfg.State.ImageCacheTTL)
	}
}

func TestLoadUsesExplicitStateConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("STATE__MAX_BYTES", "123456")
	t.Setenv("STATE__HISTORY_MAX_BYTES", "45678")
	t.Setenv("STATE__HISTORY_STREAMS_MAX", "32")
	t.Setenv("STATE__IMAGE_CACHE_MAX_BYTES", "8192")
	t.Setenv("STATE__IMAGE_CACHE_TTL", "45m")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.State.MaxBytes != 123456 {
		t.Fatalf("unexpected state max bytes: %d", cfg.State.MaxBytes)
	}
	if cfg.State.HistoryMaxBytes != 45678 {
		t.Fatalf("unexpected history max bytes: %d", cfg.State.HistoryMaxBytes)
	}
	if cfg.State.HistoryStreamsMax != 32 {
		t.Fatalf("unexpected history streams max: %d", cfg.State.HistoryStreamsMax)
	}
	if cfg.State.ImageCacheMaxBytes != 8192 {
		t.Fatalf("unexpected image cache max bytes: %d", cfg.State.ImageCacheMaxBytes)
	}
	if cfg.State.ImageCacheTTL.Minutes() != 45 {
		t.Fatalf("unexpected image cache ttl: %s", cfg.State.ImageCacheTTL)
	}
}

func TestLoadUsesPersistentStorePath(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("PERSISTENT__STORE_PATH", "/data/db.sqlite")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Persistence.StorePath != "/data/db.sqlite" {
		t.Fatalf("unexpected persistent store path: %q", cfg.Persistence.StorePath)
	}
}

func TestLoadUsesDefaultPersistentStorePath(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Persistence.StorePath != "/data/db.sqlite" {
		t.Fatalf("unexpected default persistent store path: %q", cfg.Persistence.StorePath)
	}
}

func TestLoadDefaultsSearchBackendToNone(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Search.Backend != SearchBackendNone {
		t.Fatalf("unexpected search backend: %q", cfg.Search.Backend)
	}
	if len(cfg.Search.Chain) != 0 {
		t.Fatalf("expected empty search chain, got %v", cfg.Search.Chain)
	}
}

func TestLoadUsesProviderOrientedSearchConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("SEARCH__BACKEND", SearchBackendChain)
	t.Setenv("SEARCH__CHAIN", " tavily , kagi ")
	t.Setenv("PROVIDERS__TAVILY__API_KEY", "tavily-secret")
	t.Setenv("PROVIDERS__KAGI__API_KEY", "kagi-secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Search.Backend != SearchBackendChain {
		t.Fatalf("unexpected search backend: %q", cfg.Search.Backend)
	}
	if got, want := len(cfg.Search.Chain), 2; got != want {
		t.Fatalf("unexpected search chain length: got %d want %d", got, want)
	}
	if cfg.Search.Chain[0] != SearchBackendTavily || cfg.Search.Chain[1] != SearchBackendKagi {
		t.Fatalf("unexpected search chain: %v", cfg.Search.Chain)
	}
	if cfg.Providers.Tavily.APIKey != "tavily-secret" {
		t.Fatalf("unexpected tavily api key")
	}
	if cfg.Providers.Kagi.APIKey != "kagi-secret" {
		t.Fatalf("unexpected kagi api key")
	}
}

func TestLoadImageRecognitionEnabledDefaultsToTrue(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if !cfg.LLM.ImageRecognitionEnabled {
		t.Fatalf("expected image recognition to be enabled by default")
	}
}

func TestLoadImageRecognitionEnabledCanBeDisabled(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("LLM__IMAGE_RECOGNITION_ENABLED", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.LLM.ImageRecognitionEnabled {
		t.Fatalf("expected image recognition to be disabled")
	}
}

func TestLoadDMAdminsOnlyDefaultsToFalse(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.DMAdminsOnly {
		t.Fatalf("expected DM admins-only restriction to be disabled by default")
	}
}

func TestLoadDMAdminsOnlyCanBeEnabled(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("BOT__DM_ADMINS_ONLY", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if !cfg.Bot.DMAdminsOnly {
		t.Fatalf("expected DM admins-only restriction to be enabled")
	}
}

func TestLoadDMAdminsOnlyExplicitFalse(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("BOT__DM_ADMINS_ONLY", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.DMAdminsOnly {
		t.Fatalf("expected explicit false to keep DM admins-only restriction disabled")
	}
}

func TestLoadDMAdminsOnlyRejectsInvalidValue(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("BOT__DM_ADMINS_ONLY", "banana")

	if _, err := Load(); err == nil {
		t.Fatalf("expected invalid BOT__DM_ADMINS_ONLY value to fail the load")
	}
}

func TestLoadIgnoresPlainEnvVarsWithoutDelimiter(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	// Plain scalar variables whose lowercased names collide with top-level
	// config keys must not affect the config tree at all: `LOG=debug` used to
	// replace the whole log.* subtree and abort the boot with an unmarshal
	// error.
	t.Setenv("LOG", "debug")
	t.Setenv("BOT", "x")
	t.Setenv("STATE", "something")
	t.Setenv("FOO__BAR", "ignored-but-harmless")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Logging.Level != "info" {
		t.Fatalf("expected logging level default to survive plain env vars, got %q", cfg.Logging.Level)
	}
	if cfg.LLM.Features.Chat.Model != "gemma4:e4b" {
		t.Fatalf("unexpected chat model: %q", cfg.LLM.Features.Chat.Model)
	}
}

func TestLoadUsesBotHistoryLimitDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.UncompressedHistoryLimit != 15 {
		t.Fatalf("expected uncompressed history limit default of 15, got %d", cfg.Bot.UncompressedHistoryLimit)
	}
	if cfg.Bot.HistorySummaryThreshold != 5 {
		t.Fatalf("expected history summary threshold default of 5, got %d", cfg.Bot.HistorySummaryThreshold)
	}
}

func TestLoadUsesAutoSummaryDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.AutoSummary.MinTextLength != 2000 {
		t.Fatalf("expected min text length default of 2000, got %d", cfg.Bot.AutoSummary.MinTextLength)
	}
	if cfg.Bot.AutoSummary.URLCooldown != 12*time.Hour {
		t.Fatalf("expected url cooldown default of 12h, got %s", cfg.Bot.AutoSummary.URLCooldown)
	}
	if cfg.Bot.AutoSummary.MaxLinksPerMessage != 3 {
		t.Fatalf("expected max links per message default of 3, got %d", cfg.Bot.AutoSummary.MaxLinksPerMessage)
	}
}

func TestLoadUsesExplicitAutoSummaryConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH", "500")
	t.Setenv("BOT__AUTO_SUMMARY__URL_COOLDOWN", "30m")
	t.Setenv("BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE", "1")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.AutoSummary.MinTextLength != 500 {
		t.Fatalf("unexpected min text length: %d", cfg.Bot.AutoSummary.MinTextLength)
	}
	if cfg.Bot.AutoSummary.URLCooldown != 30*time.Minute {
		t.Fatalf("unexpected url cooldown: %s", cfg.Bot.AutoSummary.URLCooldown)
	}
	if cfg.Bot.AutoSummary.MaxLinksPerMessage != 1 {
		t.Fatalf("unexpected max links per message: %d", cfg.Bot.AutoSummary.MaxLinksPerMessage)
	}
}

func TestLoadRejectsInvalidAutoSummaryConfig(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "zero min text length",
			env:  map[string]string{"BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH": "0"},
		},
		{
			name: "negative min text length",
			env:  map[string]string{"BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH": "-5"},
		},
		{
			name: "zero url cooldown",
			env:  map[string]string{"BOT__AUTO_SUMMARY__URL_COOLDOWN": "0s"},
		},
		{
			name: "invalid url cooldown",
			env:  map[string]string{"BOT__AUTO_SUMMARY__URL_COOLDOWN": "soon"},
		},
		{
			name: "zero max links per message",
			env:  map[string]string{"BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE": "0"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if err == nil {
				t.Fatalf("expected load to fail for %s", tc.name)
			}
			// Validation errors name the env var; unmarshal errors (e.g. an
			// invalid duration) name the config path before Validate runs.
			if !strings.Contains(err.Error(), "BOT__AUTO_SUMMARY__") &&
				!strings.Contains(err.Error(), "bot.auto_summary.") {
				t.Fatalf("error should point at the auto-summary section, got: %v", err)
			}
		})
	}
}

func TestLoadUsesDocumentedLLMPrefixedHistoryLimitOverrides(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("LLM__UNCOMPRESSED_HISTORY_LIMIT", "20")
	t.Setenv("LLM__HISTORY_SUMMARY_THRESHOLD", "3")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.UncompressedHistoryLimit != 20 {
		t.Fatalf("expected uncompressed history limit override of 20, got %d", cfg.Bot.UncompressedHistoryLimit)
	}
	if cfg.Bot.HistorySummaryThreshold != 3 {
		t.Fatalf("expected history summary threshold override of 3, got %d", cfg.Bot.HistorySummaryThreshold)
	}
}

func TestLoadUsesBotPrefixedHistoryLimitOverrides(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("BOT__UNCOMPRESSED_HISTORY_LIMIT", "7")
	t.Setenv("BOT__HISTORY_SUMMARY_THRESHOLD", "2")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Bot.UncompressedHistoryLimit != 7 {
		t.Fatalf("expected uncompressed history limit override of 7, got %d", cfg.Bot.UncompressedHistoryLimit)
	}
	if cfg.Bot.HistorySummaryThreshold != 2 {
		t.Fatalf("expected history summary threshold override of 2, got %d", cfg.Bot.HistorySummaryThreshold)
	}
}

func TestMCPConfigValidateRejectsNegativeResultCharBudget(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {URL: "https://mcp.example.com", ResultCharBudget: -1},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for negative result char budget")
	}
	if !strings.Contains(err.Error(), "browser") || !strings.Contains(err.Error(), "result_char_budget") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadRejectsNegativeMCPResultCharBudget(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "https://mcp.example.com")
	t.Setenv("MCP__SERVERS__BROWSER__RESULT_CHAR_BUDGET", "-5")

	_, err := Load()
	if err == nil {
		t.Fatalf("expected load to fail on negative MCP result char budget")
	}
	if !strings.Contains(err.Error(), "browser") {
		t.Fatalf("expected error to mention the server name, got: %v", err)
	}
}

func TestLoadJoinsMCPHeaderSegmentsWithHyphens(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "https://mcp.example.com")
	t.Setenv("MCP__SERVERS__BROWSER__HEADERS__X__API__KEY", "api-key-value")
	t.Setenv("MCP__SERVERS__BROWSER__HEADERS__ACCEPT__LANGUAGE", "en-US")
	t.Setenv("MCP__SERVERS__BROWSER__HEADERS__X_CUSTOM", "underscore-value")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	browser, ok := cfg.MCP.Servers["browser"]
	if !ok {
		t.Fatalf("missing browser server")
	}

	// Multiple `__`-separated segments are joined with "-": HTTP header names
	// are case-insensitive and Go canonicalizes them on send.
	if got, want := browser.Headers["x-api-key"], "api-key-value"; got != want {
		t.Fatalf("unexpected x-api-key header: got %q want %q", got, want)
	}
	if got, want := browser.Headers["accept-language"], "en-US"; got != want {
		t.Fatalf("unexpected accept-language header: got %q want %q", got, want)
	}
	// A single segment keeps its literal underscores.
	if got, want := browser.Headers["x_custom"], "underscore-value"; got != want {
		t.Fatalf("unexpected x_custom header: got %q want %q", got, want)
	}
	if len(browser.Headers) != 3 {
		t.Fatalf("unexpected headers: %v", browser.Headers)
	}
}

func TestLoadKeepsPathPrefixRelatedMCPHeaders(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "https://mcp.example.com")
	t.Setenv("MCP__SERVERS__BROWSER__HEADERS__X__API", "v1")
	t.Setenv("MCP__SERVERS__BROWSER__HEADERS__X__API__KEY", "v2")

	// In the Koanf tree these spell a scalar (x.api) and a nested map
	// (x.api.key) that are path-prefixes of each other; the merge used to
	// lose one of the two depending on environ order, so loop enough runs
	// to catch nondeterminism instead of pinning a lucky ordering.
	for run := 0; run < 10; run++ {
		cfg, err := Load()
		if err != nil {
			t.Fatalf("run %d: load: %v", run, err)
		}
		browser, ok := cfg.MCP.Servers["browser"]
		if !ok {
			t.Fatalf("run %d: missing browser server", run)
		}
		if got, want := browser.Headers["x-api"], "v1"; got != want {
			t.Fatalf("run %d: unexpected x-api header: got %q want %q (headers: %v)", run, got, want, browser.Headers)
		}
		if got, want := browser.Headers["x-api-key"], "v2"; got != want {
			t.Fatalf("run %d: unexpected x-api-key header: got %q want %q (headers: %v)", run, got, want, browser.Headers)
		}
		if len(browser.Headers) != 2 {
			t.Fatalf("run %d: unexpected headers: %v", run, browser.Headers)
		}
	}
}

func TestLoadTrimsMCPServerURL(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "  https://mcp.example.com  ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	browser, ok := cfg.MCP.Servers["browser"]
	if !ok {
		t.Fatalf("missing browser server")
	}
	if browser.URL != "https://mcp.example.com" {
		t.Fatalf("expected stored URL to be trimmed, got %q", browser.URL)
	}
	if err := cfg.MCP.Validate(); err != nil {
		t.Fatalf("expected trimmed URL to validate: %v", err)
	}
}

func TestMCPConfigValidateAcceptsHTTPSServer(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {
				URL: "https://mcp.example.com",
			},
		},
	}

	if err := c.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsEmptyServerName(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"": {URL: "https://mcp.example.com"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for empty server name")
	}
	if !strings.Contains(err.Error(), "server name must not be empty") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsEmptyURL(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for empty URL")
	}
	if !strings.Contains(err.Error(), `mcp.servers.browser.url is required`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsHTTPWithoutInsecure(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"local": {URL: "http://localhost:8765/mcp"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for http:// without insecure=true")
	}
	if !strings.Contains(err.Error(), "insecure=true") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateAllowsHTTPWithInsecure(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"local": {URL: "http://localhost:8765/mcp", Insecure: true},
		},
	}

	if err := c.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsUnsupportedScheme(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"weird": {URL: "ftp://mcp.example.com"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for unsupported scheme")
	}
	if !strings.Contains(err.Error(), "unsupported scheme") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsInvalidURL(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"bad": {URL: "ht!tp://broken"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for malformed URL")
	}
	if !strings.Contains(err.Error(), "is not a valid URL") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateHTTPErrorRedactsQuery(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"probe": {URL: "http://mcp.example.invalid/mcp?api_key=secret-value"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for http:// without insecure=true")
	}
	msg := err.Error()
	if strings.Contains(msg, "secret-value") {
		t.Fatalf("error message leaks query credentials: %v", err)
	}
	if !strings.Contains(msg, `mcp.servers.probe.url "http://mcp.example.invalid/mcp"`) {
		t.Fatalf("error message lost redacted endpoint: %v", err)
	}
	if !strings.Contains(msg, "set mcp.servers.probe.insecure=true to allow it") {
		t.Fatalf("error message lost insecure=true guidance: %v", err)
	}
}

func TestMCPConfigValidateInvalidURLErrorRedactsQuery(t *testing.T) {
	// A control character makes url.ParseRequestURI fail while the query
	// string is still present in the raw value; the error must not echo it.
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"probe": {URL: "http://mcp.example.invalid/mcp\x7f?api_key=secret-value"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for malformed URL")
	}
	msg := err.Error()
	if strings.Contains(msg, "secret-value") {
		t.Fatalf("error message leaks query credentials: %v", err)
	}
	if !strings.Contains(msg, "probe") || !strings.Contains(msg, "is not a valid URL") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateUnsupportedSchemeErrorRedactsQuery(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"probe": {URL: "ftp://mcp.example.invalid/mcp?api_key=secret-value"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for unsupported scheme")
	}
	msg := err.Error()
	if strings.Contains(msg, "secret-value") {
		t.Fatalf("error message leaks query credentials: %v", err)
	}
	if !strings.Contains(msg, `has unsupported scheme "ftp"`) {
		t.Fatalf("error message lost scheme detail: %v", err)
	}
}

func TestMCPConfigValidateUnsupportedSchemeErrorRedactsUserinfo(t *testing.T) {
	// ftp:// has no query string, so before RedactOne it fell through
	// redaction entirely and the userinfo credentials were echoed verbatim
	// into stderr and container logs.
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			//nolint:gosec // test fixture: redaction must drop userinfo credentials
			"probe": {URL: "ftp://user:secretpass@host/mcp"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for unsupported scheme")
	}
	msg := err.Error()
	if strings.Contains(msg, "secretpass") || strings.Contains(msg, "user:") {
		t.Fatalf("error message leaks userinfo credentials: %v", err)
	}
	if !strings.Contains(msg, `has unsupported scheme "ftp"`) {
		t.Fatalf("error message lost scheme detail: %v", err)
	}
}

func TestMCPConfigValidateInvalidURLErrorRedactsUserinfo(t *testing.T) {
	// An invalid percent-escape makes url.ParseRequestURI fail; the credential
	// would appear twice without redaction — in the echoed URL and in the
	// rebuilt *url.Error — so both are checked via the whole error string.
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			//nolint:gosec // test fixture: redaction must drop userinfo credentials
			"probe": {URL: "https://user:secretpass@host/%zz"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for malformed URL")
	}
	msg := err.Error()
	if strings.Contains(msg, "secretpass") || strings.Contains(msg, "user:") {
		t.Fatalf("error message leaks userinfo credentials: %v", err)
	}
	if !strings.Contains(msg, "is not a valid URL") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsNegativeTimeout(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"slow": {URL: "https://mcp.example.com", Timeout: -1 * time.Second},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for negative timeout")
	}
	if !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateAcceptsAnyPositiveTimeout(t *testing.T) {
	// Timeout is a per-tool-call timeout: any positive duration is valid.
	// Slow tools such as browser automation legitimately need 120s+.
	for _, timeout := range []time.Duration{
		500 * time.Millisecond,
		15 * time.Second,
		2 * time.Minute,
	} {
		t.Run(timeout.String(), func(t *testing.T) {
			c := MCPConfig{
				Enabled: true,
				Servers: map[string]MCPServerConfig{
					"slow": {URL: "https://mcp.example.com", Timeout: timeout},
				},
			}

			if err := c.Validate(); err != nil {
				t.Fatalf("unexpected error for timeout %s: %v", timeout, err)
			}
		})
	}
}

func TestLoadAcceptsLongMCPTimeout(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "https://mcp.example.com")
	t.Setenv("MCP__SERVERS__BROWSER__TIMEOUT", "150s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	browser, ok := cfg.MCP.Servers["browser"]
	if !ok {
		t.Fatalf("missing browser server")
	}
	if browser.Timeout != 150*time.Second {
		t.Fatalf("unexpected timeout: %s", browser.Timeout)
	}
}

func TestMCPConfigValidateRejectsUnknownInvocationPolicy(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {URL: "https://mcp.example.com", InvocationPolicy: "sometimes"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for unknown invocation policy")
	}
	if !strings.Contains(err.Error(), "invocation_policy") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateAcceptsKnownInvocationPolicies(t *testing.T) {
	for _, policy := range []string{
		InvocationPolicyExplicitRequestOnly,
		InvocationPolicyDiscretionary,
		InvocationPolicyDiscretionaryPaid,
		"  " + InvocationPolicyDiscretionary + "  ",
	} {
		t.Run(policy, func(t *testing.T) {
			c := MCPConfig{
				Enabled: true,
				Servers: map[string]MCPServerConfig{
					"browser": {URL: "https://mcp.example.com", InvocationPolicy: policy},
				},
			}

			if err := c.Validate(); err != nil {
				t.Fatalf("unexpected error for policy %q: %v", policy, err)
			}
		})
	}
}

func TestLoadDecodesIntegerEnvVarsInBase10(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	// Leading zeros must not flip into octal parsing.
	t.Setenv("LLM__TOOL_LOOP_MAX_ITERATIONS", "010")
	t.Setenv("STATE__MAX_BYTES", "010")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load 010: %v", err)
	}
	if cfg.LLM.ToolLoopMaxIterations != 10 {
		t.Fatalf("expected 010 to decode as 10, got %d", cfg.LLM.ToolLoopMaxIterations)
	}
	if cfg.State.MaxBytes != 10 {
		t.Fatalf("expected 010 to decode as 10 for int64 fields, got %d", cfg.State.MaxBytes)
	}

	t.Setenv("LLM__TOOL_LOOP_MAX_ITERATIONS", "08")
	t.Setenv("STATE__MAX_BYTES", "08")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("load 08: %v", err)
	}
	if cfg.LLM.ToolLoopMaxIterations != 8 {
		t.Fatalf("expected 08 to decode as 8, got %d", cfg.LLM.ToolLoopMaxIterations)
	}

	t.Setenv("LLM__TOOL_LOOP_MAX_ITERATIONS", "abc")
	if _, err = Load(); err == nil {
		t.Fatalf("expected load to fail on a non-numeric integer value")
	}
}

func TestMCPConfigValidateRejectsProtocolManagedHeader(t *testing.T) {
	for _, headerName := range []string{
		"Accept",
		"CONTENT-TYPE",
		"Mcp-Session-Id",
		"mcp-protocol-version",
	} {
		t.Run(headerName, func(t *testing.T) {
			c := MCPConfig{
				Enabled: true,
				Servers: map[string]MCPServerConfig{
					"browser": {
						URL:     "https://mcp.example.com",
						Headers: map[string]string{headerName: "operator-value"},
					},
				},
			}

			err := c.Validate()
			if err == nil {
				t.Fatalf("expected error for protocol-managed header %q", headerName)
			}
			msg := err.Error()
			if !strings.Contains(msg, "managed by the MCP protocol") {
				t.Fatalf("unexpected error: %v", err)
			}
			// Only the header NAME may be echoed: values are secrets.
			if strings.Contains(msg, "operator-value") {
				t.Fatalf("error message leaks header value: %v", err)
			}
		})
	}
}

func TestMCPConfigValidateAllowsAuthorizationHeader(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {
				URL:     "https://mcp.example.com",
				Headers: map[string]string{"Authorization": "Bearer secret"},
			},
		},
	}

	if err := c.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateRejectsEmptyHeaderName(t *testing.T) {
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {
				URL:     "https://mcp.example.com",
				Headers: map[string]string{"": "value"},
			},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatalf("expected error for empty header name")
	}
	if !strings.Contains(err.Error(), "empty header name") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestMCPConfigValidateHappyPath(t *testing.T) {
	sideEffecting := false
	c := MCPConfig{
		Enabled: true,
		Servers: map[string]MCPServerConfig{
			"browser": {
				URL:              "https://mcp.example.com",
				Headers:          map[string]string{"Authorization": "Bearer secret"},
				Timeout:          15 * time.Second,
				InvocationPolicy: InvocationPolicyDiscretionary,
				SideEffecting:    &sideEffecting,
				ResultCharBudget: 4200,
				AllowedTools:     []string{"fetch", " Summarize ", "fetch"},
				RestrictedTools:  []string{"delete_history"},
				Optional:         true,
			},
			"local": {
				URL:      "http://localhost:8765/mcp",
				Insecure: true,
			},
		},
	}

	if err := c.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInvocationPolicyFor(t *testing.T) {
	cases := map[string]string{
		"":                                   "",
		"  ":                                 "",
		"unknown":                            "",
		InvocationPolicyExplicitRequestOnly:  InvocationPolicyExplicitRequestOnly,
		"  " + InvocationPolicyDiscretionary: InvocationPolicyDiscretionary,
		InvocationPolicyDiscretionaryPaid:    InvocationPolicyDiscretionaryPaid,
	}

	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			if got := InvocationPolicyFor(in); got != want {
				t.Fatalf("InvocationPolicyFor(%q) = %q, want %q", in, got, want)
			}
		})
	}
}

func TestLoadUsesMCPConfigFromEnv(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "https://mcp.example.com")
	t.Setenv("MCP__SERVERS__BROWSER__TIMEOUT", "20s")
	t.Setenv("MCP__SERVERS__BROWSER__INVOCATION_POLICY", InvocationPolicyDiscretionary)
	t.Setenv("MCP__SERVERS__BROWSER__RESULT_CHAR_BUDGET", "5000")
	t.Setenv("MCP__SERVERS__BROWSER__ALLOWED_TOOLS", "fetch, summarize , fetch")
	t.Setenv("MCP__SERVERS__BROWSER__HEADERS__AUTHORIZATION", "Bearer secret")
	t.Setenv("MCP__SERVERS__LOCAL__URL", "http://localhost:8765/mcp")
	t.Setenv("MCP__SERVERS__LOCAL__INSECURE", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if !cfg.MCP.Enabled {
		t.Fatalf("expected mcp.enabled=true")
	}

	browser, ok := cfg.MCP.Servers["browser"]
	if !ok {
		t.Fatalf("missing browser server")
	}
	if browser.URL != "https://mcp.example.com" {
		t.Fatalf("unexpected browser url: %q", browser.URL)
	}
	if browser.Timeout != 20*time.Second {
		t.Fatalf("unexpected timeout: %s", browser.Timeout)
	}
	if browser.InvocationPolicy != InvocationPolicyDiscretionary {
		t.Fatalf("unexpected invocation policy: %q", browser.InvocationPolicy)
	}
	if browser.ResultCharBudget != 5000 {
		t.Fatalf("unexpected result char budget: %d", browser.ResultCharBudget)
	}
	if got, want := browser.Headers["authorization"], "Bearer secret"; got != want {
		t.Fatalf("unexpected header: %q", got)
	}

	local, ok := cfg.MCP.Servers["local"]
	if !ok {
		t.Fatalf("missing local server")
	}
	if !local.Insecure {
		t.Fatalf("expected local server to be insecure")
	}
}

func TestLoadRejectsInvalidMCPFromEnv(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__ENABLED", "true")
	t.Setenv("MCP__SERVERS__BROWSER__URL", "ftp://mcp.example.com")

	_, err := Load()
	if err == nil {
		t.Fatalf("expected load to fail on invalid MCP URL scheme")
	}
	if !strings.Contains(err.Error(), "unsupported scheme") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestLoadSucceedsWithInvalidMCPServersWhenDisabled(t *testing.T) {
	// An operator who set MCP variables but forgot MCP__ENABLED=true gets a
	// booting bot: the manager short-circuits on Enabled, so the invalid
	// per-server values are never used.
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("MCP__SERVERS__BROKEN__URL", "ftp://mcp.example.com")
	t.Setenv("MCP__SERVERS__BROKEN__RESULT_CHAR_BUDGET", "-5")
	t.Setenv("MCP__SERVERS__BROKEN__TIMEOUT", "-1s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected load to succeed with MCP disabled, got: %v", err)
	}
	if cfg.MCP.Enabled {
		t.Fatalf("expected mcp.enabled to default to false")
	}
}

func TestLoadImageRecognitionDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	ir := cfg.LLM.ImageRecognition
	if ir.Recognizer != ImageRecognizerOpenAICompat {
		t.Fatalf("unexpected default recognizer: %q", ir.Recognizer)
	}
	if ir.MaxImageBytes != 10<<20 {
		t.Fatalf("unexpected default max image bytes: %d", ir.MaxImageBytes)
	}
	if ir.MiniMaxVLM.BaseURL != DefaultMiniMaxVLMBaseURL {
		t.Fatalf("unexpected default minimax base url: %q", ir.MiniMaxVLM.BaseURL)
	}
	if ir.MiniMaxVLM.Timeout != 60*time.Second {
		t.Fatalf("unexpected default minimax timeout: %s", ir.MiniMaxVLM.Timeout)
	}
	if ir.OpenAICompat.BaseURL != "" || ir.OpenAICompat.APIToken != "" {
		t.Fatalf("expected empty separate openai connection by default, got %+v", ir.OpenAICompat)
	}
	if !cfg.LLM.ImageRecognitionEnabled {
		t.Fatalf("image recognition must stay enabled by default")
	}
}

func TestLoadImageRecognitionExplicitConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
	t.Setenv("LLM__IMAGE_RECOGNITION__RECOGNIZER", "minimax_vlm")
	t.Setenv("LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY", "mm-key")
	t.Setenv("LLM__IMAGE_RECOGNITION__MINIMAX_VLM__BASE_URL", "https://api.minimaxi.com")
	t.Setenv("LLM__IMAGE_RECOGNITION__MINIMAX_VLM__TIMEOUT", "45s")
	t.Setenv("LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES", "2048")
	t.Setenv("LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__BASE_URL", "http://image-llm.internal/v1")
	t.Setenv("LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__API_TOKEN", "image-token")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	ir := cfg.LLM.ImageRecognition
	if ir.Recognizer != ImageRecognizerMiniMaxVLM {
		t.Fatalf("unexpected recognizer: %q", ir.Recognizer)
	}
	if ir.MaxImageBytes != 2048 {
		t.Fatalf("unexpected max image bytes: %d", ir.MaxImageBytes)
	}
	if ir.MiniMaxVLM.BaseURL != "https://api.minimaxi.com" {
		t.Fatalf("unexpected minimax base url: %q", ir.MiniMaxVLM.BaseURL)
	}
	if ir.MiniMaxVLM.Timeout != 45*time.Second {
		t.Fatalf("unexpected minimax timeout: %s", ir.MiniMaxVLM.Timeout)
	}
	if ir.MiniMaxVLM.APIKey != "mm-key" {
		t.Fatalf("unexpected minimax api key")
	}
	if ir.OpenAICompat.BaseURL != "http://image-llm.internal/v1" || ir.OpenAICompat.APIToken != "image-token" {
		t.Fatalf("unexpected separate openai config: %+v", ir.OpenAICompat)
	}
}

func TestLoadRejectsUnknownImageRecognizer(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
	t.Setenv("LLM__IMAGE_RECOGNITION__RECOGNIZER", "google_vision")

	_, err := Load()
	if err == nil {
		t.Fatalf("expected load to fail for unknown recognizer")
	}
	if !strings.Contains(err.Error(), "LLM__IMAGE_RECOGNITION__RECOGNIZER") {
		t.Fatalf("expected error to name the env var, got %q", err.Error())
	}
}

func TestLoadRequiresMiniMaxKeyWhenSelected(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN", "conversational-token")
	t.Setenv("LLM__IMAGE_RECOGNITION__RECOGNIZER", "minimax_vlm")

	_, err := Load()
	if err == nil {
		t.Fatalf("expected load to fail without a minimax key")
	}
	msg := err.Error()
	if !strings.Contains(msg, "LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY") ||
		!strings.Contains(msg, "LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN") {
		t.Fatalf("expected error to name both variables (no silent inheritance), got %q", msg)
	}
}

func TestLoadMiniMaxWithoutKeyOKWhenDisabled(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
	t.Setenv("LLM__IMAGE_RECOGNITION_ENABLED", "false")
	t.Setenv("LLM__IMAGE_RECOGNITION__RECOGNIZER", "minimax_vlm")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("disabled recognition must not require a minimax key: %v", err)
	}
	if cfg.LLM.ImageRecognitionEnabled {
		t.Fatalf("expected recognition disabled")
	}
}

func TestLoadRejectsImageTokenWithoutBaseURL(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
	t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
	t.Setenv("LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__API_TOKEN", "orphan-token")

	_, err := Load()
	if err == nil {
		t.Fatalf("expected load to fail for token without base url")
	}
	if !strings.Contains(err.Error(), "llm.image_recognition.openai_compat.api_token") {
		t.Fatalf("expected error to name the config path, got %q", err.Error())
	}
}

func TestLoadRejectsBadImageRecognitionValues(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "zero max image bytes",
			env:  map[string]string{"LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES": "0"},
		},
		{
			name: "negative max image bytes",
			env:  map[string]string{"LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES": "-5"},
		},
		{
			name: "zero minimax timeout",
			env:  map[string]string{"LLM__IMAGE_RECOGNITION__MINIMAX_VLM__TIMEOUT": "0s"},
		},
		{
			name: "non-http minimax base url",
			env:  map[string]string{"LLM__IMAGE_RECOGNITION__MINIMAX_VLM__BASE_URL": "ftp://api.minimax.io"},
		},
		{
			name: "garbage minimax base url",
			env:  map[string]string{"LLM__IMAGE_RECOGNITION__MINIMAX_VLM__BASE_URL": "not a url"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "chat-model")
			t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://openai-compat.internal/v1")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if err == nil {
				t.Fatalf("expected load to fail")
			}
		})
	}
}

func TestLoadUsesContentDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Content.Fetch.Timeout != 10*time.Second {
		t.Fatalf("unexpected fetch timeout: %s", cfg.Content.Fetch.Timeout)
	}
	if cfg.Content.Fetch.MaxBodyBytes != int64(2<<20) {
		t.Fatalf("unexpected fetch max body bytes: %d", cfg.Content.Fetch.MaxBodyBytes)
	}
	if cfg.Content.Fetch.MaxRedirects != 5 {
		t.Fatalf("unexpected fetch max redirects: %d", cfg.Content.Fetch.MaxRedirects)
	}
	if cfg.Content.Fetch.UserAgent == "" {
		t.Fatal("expected non-empty default user agent")
	}
	if len(cfg.Content.Extract.Backends) != 3 {
		t.Fatalf("unexpected default backends: %v", cfg.Content.Extract.Backends)
	}
	if cfg.Content.Extract.Backends[0] != ExtractionBackendReadability ||
		cfg.Content.Extract.Backends[1] != ExtractionBackendTrafilatura ||
		cfg.Content.Extract.Backends[2] != ExtractionBackendDomDistiller {
		t.Fatalf("unexpected default backend order: %v", cfg.Content.Extract.Backends)
	}
}

func TestLoadUsesExplicitContentConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("CONTENT__FETCH__TIMEOUT", "15s")
	t.Setenv("CONTENT__FETCH__MAX_BODY_BYTES", "5242880")
	t.Setenv("CONTENT__FETCH__MAX_REDIRECTS", "3")
	t.Setenv("CONTENT__FETCH__USER_AGENT", "custom-agent/2.0")
	t.Setenv("CONTENT__FETCH__DENY_DOMAINS", "example.org, internal.example.com")
	t.Setenv("CONTENT__FETCH__DENY_CIDRS", "203.0.113.0/24,2001:db8::/32")
	t.Setenv("CONTENT__EXTRACT__BACKENDS", "domdistiller,readability")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.Content.Fetch.Timeout != 15*time.Second {
		t.Fatalf("unexpected fetch timeout: %s", cfg.Content.Fetch.Timeout)
	}
	if cfg.Content.Fetch.MaxBodyBytes != 5242880 {
		t.Fatalf("unexpected fetch max body bytes: %d", cfg.Content.Fetch.MaxBodyBytes)
	}
	if cfg.Content.Fetch.MaxRedirects != 3 {
		t.Fatalf("unexpected fetch max redirects: %d", cfg.Content.Fetch.MaxRedirects)
	}
	if cfg.Content.Fetch.UserAgent != "custom-agent/2.0" {
		t.Fatalf("unexpected user agent: %q", cfg.Content.Fetch.UserAgent)
	}
	wantDomains := []string{"example.org", "internal.example.com"}
	if !slices.Equal(cfg.Content.Fetch.DenyDomains, wantDomains) {
		t.Fatalf("unexpected deny domains: %v", cfg.Content.Fetch.DenyDomains)
	}
	wantCIDRs := []string{"203.0.113.0/24", "2001:db8::/32"}
	if !slices.Equal(cfg.Content.Fetch.DenyCIDRs, wantCIDRs) {
		t.Fatalf("unexpected deny CIDRs: %v", cfg.Content.Fetch.DenyCIDRs)
	}
	wantBackends := []string{"domdistiller", "readability"}
	if !slices.Equal(cfg.Content.Extract.Backends, wantBackends) {
		t.Fatalf("unexpected backends: %v", cfg.Content.Extract.Backends)
	}
}

func TestLoadRejectsInvalidContentConfig(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "invalid deny cidr",
			env:  map[string]string{"CONTENT__FETCH__DENY_CIDRS": "203.0.113.0/24,not-a-cidr"},
		},
		{
			name: "unknown backend",
			env:  map[string]string{"CONTENT__EXTRACT__BACKENDS": "readability,unknown"},
		},
		{
			// Goose was removed by #127; a configured list still naming it
			// must fail validation at startup.
			name: "removed goose backend",
			env:  map[string]string{"CONTENT__EXTRACT__BACKENDS": "readability,goose"},
		},
		{
			name: "zero max redirects",
			env:  map[string]string{"CONTENT__FETCH__MAX_REDIRECTS": "0"},
		},
		{
			name: "negative max body bytes",
			env:  map[string]string{"CONTENT__FETCH__MAX_BODY_BYTES": "-1"},
		},
		{
			name: "zero timeout",
			env:  map[string]string{"CONTENT__FETCH__TIMEOUT": "0s"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if err == nil {
				t.Fatalf("expected load to fail for %s", tc.name)
			}
		})
	}
}

func TestContentConfigValidateAcceptsValidValues(t *testing.T) {
	cfg := ContentConfig{
		Fetch: ContentFetchConfig{
			Timeout:      10 * time.Second,
			MaxBodyBytes: 2 << 20,
			MaxRedirects: 5,
			DenyDomains:  []string{"example.org"},
			DenyCIDRs:    []string{"203.0.113.0/24"},
		},
		Extract: ContentExtractConfig{
			Backends: []string{ExtractionBackendReadability},
		},
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected validation to pass, got %v", err)
	}
}

func TestContentConfigValidateRejectsEmptyBackends(t *testing.T) {
	// The zero-value struct has no backends; env cannot express this (blank
	// values mean "unset" and keep the defaults), so it is validated on the
	// struct level.
	cfg := ContentConfig{
		Fetch: ContentFetchConfig{
			Timeout:      10 * time.Second,
			MaxBodyBytes: 2 << 20,
			MaxRedirects: 5,
		},
	}

	if err := cfg.Validate(); err == nil {
		t.Fatal("expected empty backend list to fail validation")
	}
}

func TestLoadSystemOneDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.SystemOne.BaseURL != "" {
		t.Fatalf("expected System One to be unconfigured by default, got base url %q", cfg.SystemOne.BaseURL)
	}
	if cfg.SystemOne.Timeout != 60*time.Second {
		t.Fatalf("unexpected System One timeout default: %s", cfg.SystemOne.Timeout)
	}
	if cfg.SystemOne.MaxResponseBytes != 4<<20 {
		t.Fatalf("unexpected System One max response bytes default: %d", cfg.SystemOne.MaxResponseBytes)
	}
	if cfg.SystemOne.InputBudgetBytes != 96<<10 {
		t.Fatalf("unexpected System One input budget default: %d", cfg.SystemOne.InputBudgetBytes)
	}
}

func TestLoadUsesExplicitSystemOneConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("SYSTEMONE__BASE_URL", "http://llama-swap.internal:8080")
	t.Setenv("SYSTEMONE__API_KEY", "decision-token")
	t.Setenv("SYSTEMONE__TIMEOUT", "45s")
	t.Setenv("SYSTEMONE__MAX_RESPONSE_BYTES", "1048576")
	t.Setenv("SYSTEMONE__INPUT_BUDGET_BYTES", "49152")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.SystemOne.BaseURL != "http://llama-swap.internal:8080" {
		t.Fatalf("unexpected System One base url: %q", cfg.SystemOne.BaseURL)
	}
	if cfg.SystemOne.APIKey != "decision-token" {
		t.Fatalf("unexpected System One api key: %q", cfg.SystemOne.APIKey)
	}
	if cfg.SystemOne.Timeout != 45*time.Second {
		t.Fatalf("unexpected System One timeout: %s", cfg.SystemOne.Timeout)
	}
	if cfg.SystemOne.MaxResponseBytes != 1<<20 {
		t.Fatalf("unexpected System One max response bytes: %d", cfg.SystemOne.MaxResponseBytes)
	}
	if cfg.SystemOne.InputBudgetBytes != 48<<10 {
		t.Fatalf("unexpected System One input budget: %d", cfg.SystemOne.InputBudgetBytes)
	}
}

func TestLoadTrimsSystemOneBaseURL(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("SYSTEMONE__BASE_URL", "  http://llama-swap.internal:8080  ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.SystemOne.BaseURL != "http://llama-swap.internal:8080" {
		t.Fatalf("expected trimmed System One base url, got %q", cfg.SystemOne.BaseURL)
	}
}

func TestLoadRejectsInvalidSystemOneConfig(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "zero timeout",
			env:  map[string]string{"SYSTEMONE__TIMEOUT": "0s"},
		},
		{
			name: "negative timeout",
			env:  map[string]string{"SYSTEMONE__TIMEOUT": "-5s"},
		},
		{
			name: "zero max response bytes",
			env:  map[string]string{"SYSTEMONE__MAX_RESPONSE_BYTES": "0"},
		},
		{
			name: "zero input budget",
			env:  map[string]string{"SYSTEMONE__INPUT_BUDGET_BYTES": "0"},
		},
		{
			name: "invalid base url",
			env: map[string]string{
				"SYSTEMONE__BASE_URL": "ftp://nope.example",
			},
		},
		{
			name: "api key without base url",
			env: map[string]string{
				"SYSTEMONE__API_KEY": "orphan-token",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if err == nil {
				t.Fatalf("expected load to fail for %s", tc.name)
			}
			if !strings.Contains(err.Error(), "SYSTEMONE__") &&
				!strings.Contains(err.Error(), "systemone.") {
				t.Fatalf("error should point at the systemone section, got: %v", err)
			}
		})
	}
}

func TestLoadRejectsInvalidSystemOneBaseURLScheme(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("SYSTEMONE__BASE_URL", "http://ok.example")

	// Sanity: the plain http endpoint is accepted (llama.cpp deployments are
	// commonly plain-http on localhost), unlike unknown schemes.
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.SystemOne.BaseURL != "http://ok.example" {
		t.Fatalf("unexpected base url: %q", cfg.SystemOne.BaseURL)
	}
}

func TestSystemOneConfigValidateRejectsKeyWithoutBaseURL(t *testing.T) {
	// The zero-value struct (tests, direct construction) has no defaults, so
	// the numeric checks fire first; construct with the defaults applied to
	// isolate the key-without-url rule.
	cfg := SystemOneConfig{
		APIKey:           "orphan-token",
		Timeout:          60 * time.Second,
		MaxResponseBytes: 4 << 20,
		InputBudgetBytes: 96 << 10,
	}

	if err := cfg.Validate(); err == nil {
		t.Fatal("expected api key without base url to fail validation")
	}
}

func TestMCPResultBudgetMinimum(t *testing.T) {
	for _, budget := range []int{1, 511, 512, 0} {
		cfg := MCPConfig{Enabled: true, Servers: map[string]MCPServerConfig{"test": {URL: "https://mcp.example.com", ResultCharBudget: budget}}}
		err := cfg.Validate()
		if (err != nil) != (budget > 0 && budget < 512) {
			t.Fatalf("budget=%d err=%v", budget, err)
		}
	}
}

func TestLoadImageGenerationDefaults(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	ig := cfg.ImageGeneration
	if ig.Enabled() || ig.Backend != "" {
		t.Fatalf("expected image generation disabled by default, got backend %q", ig.Backend)
	}
	if ig.Timeout != 60*time.Second {
		t.Fatalf("unexpected timeout default: %s", ig.Timeout)
	}
	if ig.MaxImageBytes != 10_000_000 {
		t.Fatalf("unexpected max image bytes default: %d", ig.MaxImageBytes)
	}
	if ig.MaxConcurrent != 2 {
		t.Fatalf("unexpected max concurrent default: %d", ig.MaxConcurrent)
	}
	if ig.ChatCooldown != 60*time.Second {
		t.Fatalf("unexpected chat cooldown default: %s", ig.ChatCooldown)
	}
}

func TestLoadUsesExplicitImageGenerationConfig(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("IMAGE_GENERATION__BACKEND", "openai_compat")
	t.Setenv("IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL", "https://api.minimax.io/v1")
	t.Setenv("IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN", "image-token")
	t.Setenv("IMAGE_GENERATION__TIMEOUT", "90s")
	t.Setenv("IMAGE_GENERATION__MAX_IMAGE_BYTES", "5242880")
	t.Setenv("IMAGE_GENERATION__MAX_CONCURRENT", "4")
	t.Setenv("IMAGE_GENERATION__CHAT_COOLDOWN", "0s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	ig := cfg.ImageGeneration
	if !ig.Enabled() || ig.Backend != ImageGenerationBackendOpenAICompat {
		t.Fatalf("unexpected backend: %q", ig.Backend)
	}
	if ig.OpenAICompat.BaseURL != "https://api.minimax.io/v1" || ig.OpenAICompat.APIToken != "image-token" {
		t.Fatalf("unexpected endpoint: %+v", ig.OpenAICompat)
	}
	if ig.Timeout != 90*time.Second || ig.MaxImageBytes != 5<<20 || ig.MaxConcurrent != 4 || ig.ChatCooldown != 0 {
		t.Fatalf("unexpected limits: %+v", ig)
	}
}

func TestLoadNormalizesImageGenerationBackendAndURL(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("IMAGE_GENERATION__BACKEND", "  OpenAI_Compat ")
	t.Setenv("IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL", "  https://images.example/v1  ")
	t.Setenv("IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN", "image-token")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if cfg.ImageGeneration.Backend != ImageGenerationBackendOpenAICompat {
		t.Fatalf("expected normalized backend, got %q", cfg.ImageGeneration.Backend)
	}
	if cfg.ImageGeneration.OpenAICompat.BaseURL != "https://images.example/v1" {
		t.Fatalf("expected trimmed base url, got %q", cfg.ImageGeneration.OpenAICompat.BaseURL)
	}
}

func TestLoadRejectsInvalidImageGenerationConfig(t *testing.T) {
	valid := map[string]string{
		"IMAGE_GENERATION__BACKEND":                  "openai_compat",
		"IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL":  "https://images.example/v1",
		"IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN": "image-token",
	}
	with := func(overrides map[string]string) map[string]string {
		env := map[string]string{}
		for k, v := range valid {
			env[k] = v
		}
		for k, v := range overrides {
			env[k] = v
		}

		return env
	}

	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "unknown backend", env: with(map[string]string{"IMAGE_GENERATION__BACKEND": "dalle9"})},
		{name: "missing base url", env: with(map[string]string{"IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL": " "})},
		{name: "missing api token", env: with(map[string]string{"IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN": ""})},
		{name: "unsupported scheme", env: with(map[string]string{"IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL": "ftp://images.example"})},
		{name: "zero timeout", env: map[string]string{"IMAGE_GENERATION__TIMEOUT": "0s"}},
		{name: "zero max image bytes", env: map[string]string{"IMAGE_GENERATION__MAX_IMAGE_BYTES": "0"}},
		{name: "zero max concurrent", env: map[string]string{"IMAGE_GENERATION__MAX_CONCURRENT": "0"}},
		{name: "negative chat cooldown", env: map[string]string{"IMAGE_GENERATION__CHAT_COOLDOWN": "-1s"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if err == nil {
				t.Fatalf("expected load to fail for %s", tc.name)
			}
			if !strings.Contains(err.Error(), "IMAGE_GENERATION__") && !strings.Contains(err.Error(), "image_generation.") {
				t.Fatalf("error should point at the image generation section, got: %v", err)
			}
			if strings.Contains(err.Error(), "image-token") {
				t.Fatalf("error leaked the api token: %v", err)
			}
		})
	}
}

func TestLoadImageGenerationInheritsMainConnector(t *testing.T) {
	for name, token := range map[string]string{"with token": "main-token", "without token": ""} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
			t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", "http://llama-swap.internal:8080/v1")
			t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN", token)
			t.Setenv("IMAGE_GENERATION__BACKEND", "openai_compat")

			cfg, err := Load()
			if err != nil {
				t.Fatalf("load: %v", err)
			}

			got := cfg.ImageGeneration.OpenAICompat
			if got.BaseURL != "http://llama-swap.internal:8080/v1" || got.APIToken != token {
				t.Fatalf("expected the main connector, got url %q token %q", got.BaseURL, got.APIToken)
			}
		})
	}
}

func TestLoadRejectsImageGenerationWithoutAnyConnector(t *testing.T) {
	for name, mainURL := range map[string]string{"no main url": "", "unusable main url": "ftp://llm.internal"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
			t.Setenv("LLM__BACKENDS__OPENAI_COMPAT__BASE_URL", mainURL)
			t.Setenv("IMAGE_GENERATION__BACKEND", "openai_compat")

			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "image_generation") {
				t.Fatalf("expected an image generation error, got %v", err)
			}
		})
	}
}

func TestImageGenerationDisabledIgnoresUnusedEndpointSettings(t *testing.T) {
	// A disabled feature demands nothing: leftover endpoint values without a
	// selected backend must not refuse the boot.
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")
	t.Setenv("IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN", "orphan-token")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.ImageGeneration.Enabled() {
		t.Fatal("expected image generation to stay disabled without a backend")
	}
}

func TestLoadTelegramReadAllGroupMessages(t *testing.T) {
	t.Setenv("LLM__FEATURES__CHAT__MODEL", "gemma4:e4b")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Bot.Telegram.ReadAllGroupMessages {
		t.Fatal("the bot must not change Telegram settings by default")
	}

	t.Setenv("BOT__TELEGRAM__READ_ALL_GROUP_MESSAGES", "true")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.Bot.Telegram.ReadAllGroupMessages {
		t.Fatal("expected the setting to be enabled")
	}
}
