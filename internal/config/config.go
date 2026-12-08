// Package config loads, validates, and exposes the bot's runtime configuration.
//
// Configuration is sourced from environment variables via the Koanf env provider
// (double-underscore path delimiter, lowercased keys). Sensible defaults for
// optional fields are baked in so the bot can boot in a development environment
// without any env wiring. Per-feature model selection allows the summarize and
// image-recognition routes to fall back to the chat model when not set.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/v2"

	"telegram-ollama-reply-bot/internal/support/toolbudget"
	"telegram-ollama-reply-bot/internal/support/urlredact"
)

// Config represents the root configuration structure.
type Config struct {
	LLM         LLMConfig         `koanf:"llm"`
	Sentry      SentryConfig      `koanf:"sentry"`
	Bot         BotConfig         `koanf:"bot"`
	State       StateConfig       `koanf:"state"`
	Logging     LoggingConfig     `koanf:"log"`
	Persistence PersistenceConfig `koanf:"persistent"`
	Providers   ProvidersConfig   `koanf:"providers"`
	Search      SearchConfig      `koanf:"search"`
	Content     ContentConfig     `koanf:"content"`
	MCP         MCPConfig         `koanf:"mcp"`
	SystemOne   SystemOneConfig   `koanf:"systemone"`

	ImageGeneration ImageGenerationConfig `koanf:"image_generation"`
}

const (
	LLMBackendOpenAICompat = "openai_compat"

	// Image-recognition recognizer selection values
	// (LLM__IMAGE_RECOGNITION__RECOGNIZER).
	ImageRecognizerOpenAICompat = "openai_compat"
	ImageRecognizerMiniMaxVLM   = "minimax_vlm"

	// DefaultMiniMaxVLMBaseURL is the MiniMax global endpoint; China-region
	// keys must use https://api.minimaxi.com instead.
	DefaultMiniMaxVLMBaseURL = "https://api.minimax.io"

	SearchBackendNone   = "none"
	SearchBackendTavily = "tavily"
	SearchBackendKagi   = "kagi"
	SearchBackendChain  = "chain"

	// Extraction backend selection values (CONTENT__EXTRACT__BACKENDS).
	ExtractionBackendReadability  = "readability"
	ExtractionBackendTrafilatura  = "trafilatura"
	ExtractionBackendDomDistiller = "domdistiller"

	// DefaultContentUserAgent is the User-Agent the content fetcher presents
	// to article sites. A desktop-browser-like string avoids the outright
	// blocks and cloaked responses some sites serve to non-browser agents;
	// it is configurable via CONTENT__FETCH__USER_AGENT.
	DefaultContentUserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
)

// LLMConfig contains configuration for the LLM service.
type LLMConfig struct {
	Backends                BackendConfig          `koanf:"backends"`
	Features                FeatureConfig          `koanf:"features"`
	ToolLoopMaxIterations   int                    `koanf:"tool_loop_max_iterations"`
	ImageRecognitionEnabled bool                   `koanf:"image_recognition_enabled"`
	ImageRecognition        ImageRecognitionConfig `koanf:"image_recognition"`
}

// SentryConfig contains configuration for Sentry error tracking.
type SentryConfig struct {
	DSN string `koanf:"dsn"`
}

// LoggingConfig contains configuration for structured logging.
type LoggingConfig struct {
	Level string `koanf:"level"`
}

// BotConfig contains configuration for bot settings.
type BotConfig struct {
	AdminIDs []int64 `koanf:"admin_ids"`
	// DMAdminsOnly (BOT__DM_ADMINS_ONLY) drops private-chat messages from
	// non-admin users before any side effect. Admins are identified solely by
	// AdminIDs; with an empty AdminIDs list the enabled flag drops all private
	// messages. Group chats are never affected.
	DMAdminsOnly             bool              `koanf:"dm_admins_only"`
	Telegram                 TelegramConfig    `koanf:"telegram"`
	UncompressedHistoryLimit int               `koanf:"uncompressed_history_limit"`
	HistorySummaryThreshold  int               `koanf:"history_summary_threshold"`
	ProcessingTimeout        time.Duration     `koanf:"processing_timeout"`
	AutoSummary              AutoSummaryConfig `koanf:"auto_summary"`
}

// AutoSummaryConfig is the BOT__AUTO_SUMMARY__* section: operational
// parameters of the auto-summarizer mode. The on/off switch itself is not
// configured here — it is the per-chat auto_summary_enabled setting (with a
// global default) managed through the admin UI and stored in SQLite.
type AutoSummaryConfig struct {
	// MinTextLength is the minimum extracted article length (in runes) for a
	// link to be worth an automatic summary. Shorter content is skipped
	// without calling the model.
	MinTextLength int `koanf:"min_text_length"`
	// URLCooldown is how long a URL stays suppressed in a chat after an
	// automatic summary (or a deliberate skip), so reposts do not re-trigger
	// work. The cooldown is in-memory and resets on restart.
	URLCooldown time.Duration `koanf:"url_cooldown"`
	// MaxLinksPerMessage caps how many distinct links of one message are
	// processed automatically.
	MaxLinksPerMessage int `koanf:"max_links_per_message"`
}

// Validate checks the section so a mistyped value refuses the boot instead
// of misbehaving at request time. Error messages name the environment
// variable of the offending parameter.
func (c AutoSummaryConfig) Validate() error {
	if c.MinTextLength <= 0 {
		return fmt.Errorf(
			"bot.auto_summary.min_text_length must be positive (env BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH), got %d",
			c.MinTextLength,
		)
	}
	if c.URLCooldown <= 0 {
		return fmt.Errorf(
			"bot.auto_summary.url_cooldown must be positive (env BOT__AUTO_SUMMARY__URL_COOLDOWN), got %s",
			c.URLCooldown,
		)
	}
	if c.MaxLinksPerMessage <= 0 {
		return fmt.Errorf(
			"bot.auto_summary.max_links_per_message must be positive (env BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE), got %d",
			c.MaxLinksPerMessage,
		)
	}

	return nil
}

// TelegramConfig contains configuration for the Telegram bot transport.
type TelegramConfig struct {
	Token string `koanf:"token"`
	// ReadAllGroupMessages turns the bot's privacy mode off at startup. False
	// leaves the setting as it is.
	ReadAllGroupMessages bool `koanf:"read_all_group_messages"`
}

// PersistenceConfig contains durable storage configuration.
type PersistenceConfig struct {
	StorePath string `koanf:"store_path"`
}

// ProvidersConfig contains credentials for external providers that may support multiple capabilities.
type ProvidersConfig struct {
	Tavily TavilyProviderConfig `koanf:"tavily"`
	Kagi   KagiProviderConfig   `koanf:"kagi"`
}

// TavilyProviderConfig contains Tavily credentials.
type TavilyProviderConfig struct {
	APIKey string `koanf:"api_key"`
}

// KagiProviderConfig contains Kagi credentials.
type KagiProviderConfig struct {
	APIKey string `koanf:"api_key"`
}

// SearchConfig contains search capability routing.
type SearchConfig struct {
	Backend string   `koanf:"backend"`
	Chain   []string `koanf:"chain"`
}

// ContentConfig contains web content fetching and extraction settings.
//
// Fetch controls the shared HTTP fetcher that downloads article pages for
// both the /summarize command and the fetch_url_content tool. Fetching is
// SSRF-protected by default: internal, link-local (including cloud metadata),
// and otherwise non-public destinations are refused in addition to anything
// matched by DenyDomains/DenyCIDRs — the deny lists extend the built-in
// policy, they never replace it, and there is no allow-list. Proxies come
// from the standard HTTP_PROXY/HTTPS_PROXY/NO_PROXY environment variables.
//
// Extract selects and orders the extraction backends that run over each
// fetched page.
type ContentConfig struct {
	Fetch   ContentFetchConfig   `koanf:"fetch"`
	Extract ContentExtractConfig `koanf:"extract"`
}

// ContentFetchConfig is the CONTENT__FETCH__* section.
type ContentFetchConfig struct {
	// Timeout is the whole-exchange budget per fetch (dial to last body byte).
	Timeout time.Duration `koanf:"timeout"`
	// MaxBodyBytes caps the decoded response body per fetched page.
	MaxBodyBytes int64 `koanf:"max_body_bytes"`
	// MaxRedirects caps redirect hops per fetch; exceeding it fails the fetch.
	MaxRedirects int `koanf:"max_redirects"`
	// UserAgent is sent with every fetch request.
	UserAgent string `koanf:"user_agent"`
	// DenyDomains blocks hosts (including their subdomains, case-insensitive,
	// IDN-normalized) in addition to the built-in policy.
	DenyDomains []string `koanf:"deny_domains"`
	// DenyCIDRs blocks IPv4/IPv6 addresses or ranges in addition to the
	// built-in policy.
	DenyCIDRs []string `koanf:"deny_cidrs"`
}

// ContentExtractConfig is the CONTENT__EXTRACT__* section.
type ContentExtractConfig struct {
	// Backends names the extraction backends. The configured order is the
	// registered set, the base order, and the tiebreak: built-in evaluators
	// may re-rank it per page before extraction (internal/content/extractor).
	Backends []string `koanf:"backends"`
}

// Validate checks the content section for semantic problems so a mistyped
// value refuses the boot instead of misbehaving at request time. Values are
// always populated here: Load() seeds defaults before validating, and the
// error messages name the config path and its environment variable.
func (c ContentConfig) Validate() error {
	if c.Fetch.Timeout <= 0 {
		return fmt.Errorf(
			"content.fetch.timeout must be positive (env CONTENT__FETCH__TIMEOUT), got %s",
			c.Fetch.Timeout,
		)
	}
	if c.Fetch.MaxBodyBytes <= 0 {
		return fmt.Errorf(
			"content.fetch.max_body_bytes must be positive (env CONTENT__FETCH__MAX_BODY_BYTES), got %d",
			c.Fetch.MaxBodyBytes,
		)
	}
	if c.Fetch.MaxRedirects <= 0 {
		return fmt.Errorf(
			"content.fetch.max_redirects must be positive (env CONTENT__FETCH__MAX_REDIRECTS), got %d",
			c.Fetch.MaxRedirects,
		)
	}

	for _, raw := range c.Fetch.DenyCIDRs {
		if _, _, err := net.ParseCIDR(strings.TrimSpace(raw)); err != nil {
			// The failing value is never echoed: configuration errors reach
			// plain stderr before the secret registry exists, and a
			// mispasted credential into this variable must stay out of the
			// output. The environment variable name keeps the failure
			// actionable.
			return fmt.Errorf(
				"content.fetch.deny_cidrs contains an entry that is not a valid CIDR or address (env CONTENT__FETCH__DENY_CIDRS)",
			)
		}
	}

	if len(c.Extract.Backends) == 0 {
		return fmt.Errorf(
			"content.extract.backends must list at least one backend (env CONTENT__EXTRACT__BACKENDS)",
		)
	}
	for _, backend := range c.Extract.Backends {
		switch backend {
		case ExtractionBackendReadability, ExtractionBackendTrafilatura, ExtractionBackendDomDistiller:
			// Known backend.
		default:
			return fmt.Errorf(
				"content.extract.backends contains an entry that is not a known backend (use %s, %s, or %s; env CONTENT__EXTRACT__BACKENDS)",
				ExtractionBackendReadability, ExtractionBackendTrafilatura, ExtractionBackendDomDistiller,
			)
		}
	}

	return nil
}

// MCPConfig contains configuration for Model Context Protocol (MCP) tool servers.
//
// Operators declare any number of MCP servers in `mcp.servers.<name>`. The bot
// connects to each over Streamable HTTP at startup, discovers its tools, and
// registers them on the existing tool registry. Each server's tools are scoped
// to the server: per-server `allowed_tools` and `restricted_tools` only filter
// tools advertised by that server, never the built-in tooluse tools.
type MCPConfig struct {
	Enabled bool                       `koanf:"enabled"`
	Servers map[string]MCPServerConfig `koanf:"servers"`
}

// Invocation policy values accepted by `MCPServerConfig.InvocationPolicy` and
// used by the bot when translating MCP tool annotations into the existing
// tooluse package policy constants.
const (
	InvocationPolicyExplicitRequestOnly = "explicit_request_only"
	InvocationPolicyDiscretionary       = "discretionary"
	InvocationPolicyDiscretionaryPaid   = "discretionary_paid"
)

// InvocationPolicyFor returns the canonical string form of an invocation
// policy, trimming surrounding whitespace. Unknown values return "" so callers
// can distinguish "valid" from "unset / unrecognized".
func InvocationPolicyFor(s string) string {
	s = strings.TrimSpace(s)
	switch s {
	case InvocationPolicyExplicitRequestOnly, InvocationPolicyDiscretionary, InvocationPolicyDiscretionaryPaid:
		return s
	default:
		return ""
	}
}

// MCPServerConfig contains configuration for one MCP server.
//
// `URL` is required and must be HTTPS unless `Insecure` is true. `Headers` are
// sent on every request; their values are never logged. Because environment
// variable names cannot contain "-", spell a hyphenated header as multiple
// `__`-separated segments after `HEADERS` (`...HEADERS__X__API__KEY` yields
// the header name "x-api-key"); a single segment keeps its literal
// underscores (`...HEADERS__X_API_KEY` yields "x_api_key"). `Timeout` is a
// per-tool-call timeout: when unset (zero) the client uses its default of 15s,
// and slow tools such as browser automation may set it far above that.
// `InvocationPolicy` and `SideEffecting` are operator overrides for
// the per-tool defaults derived from the MCP tool annotations (`readOnlyHint`
// and `destructiveHint` respectively). `AllowedTools` is a whitelist; setting
// it when none of the named tools exist on the server is a startup error
// (catches typos early). `RestrictedTools` is a deny-list applied after
// `AllowedTools`. `Optional` makes a server best-effort: on connection failure
// the bot logs a warning and registers zero tools from that server.
type MCPServerConfig struct {
	URL              string            `koanf:"url"`
	Headers          map[string]string `koanf:"headers"`
	Timeout          time.Duration     `koanf:"timeout"`
	Insecure         bool              `koanf:"insecure"`
	InvocationPolicy string            `koanf:"invocation_policy"`
	SideEffecting    *bool             `koanf:"side_effecting"`
	ResultCharBudget int               `koanf:"result_char_budget"`
	AllowedTools     []string          `koanf:"allowed_tools"`
	RestrictedTools  []string          `koanf:"restricted_tools"`
	Optional         bool              `koanf:"optional"`
}

// StateConfig contains limits for the in-memory state store.
type StateConfig struct {
	MaxBytes           int64         `koanf:"max_bytes"`
	HistoryMaxBytes    int64         `koanf:"history_max_bytes"`
	HistoryStreamsMax  int           `koanf:"history_streams_max"`
	ImageCacheMaxBytes int64         `koanf:"image_cache_max_bytes"`
	ImageCacheTTL      time.Duration `koanf:"image_cache_ttl"`
}

// BackendConfig contains configuration for all supported LLM backends.
type BackendConfig struct {
	OpenAICompat OpenAICompatBackendConfig `koanf:"openai_compat"`
}

// OpenAICompatBackendConfig contains configuration for OpenAI-compatible backends.
type OpenAICompatBackendConfig struct {
	BaseURL  string `koanf:"base_url"`
	APIToken string `koanf:"api_token"`
}

// FeatureConfig contains per-feature model selection.
type FeatureConfig struct {
	Chat             FeatureRouteConfig `koanf:"chat"`
	Summarize        FeatureRouteConfig `koanf:"summarize"`
	ImageRecognition FeatureRouteConfig `koanf:"image_recognition"`
}

// FeatureRouteConfig contains model selection for one feature.
type FeatureRouteConfig struct {
	Model string `koanf:"model"`
}

// ImageRecognitionConfig configures the image-recognition recognizer: which
// implementation answers, the client-side size bound for accepted image data,
// and per-recognizer connection settings. It sits beside the
// ImageRecognitionEnabled switch (LLM__IMAGE_RECOGNITION_ENABLED), which gates
// the whole feature unchanged. MaxImageBytes is this bot's own conservative
// bound — the MiniMax API documents no image size limit (its official client
// reads unbounded), so no provider limit is claimed.
type ImageRecognitionConfig struct {
	Recognizer    string                  `koanf:"recognizer"`
	MaxImageBytes int64                   `koanf:"max_image_bytes"`
	MiniMaxVLM    MiniMaxVLMConfig        `koanf:"minimax_vlm"`
	OpenAICompat  ImageOpenAICompatConfig `koanf:"openai_compat"`
}

// MiniMaxVLMConfig is the MiniMax Coding Plan VLM connection. APIKey is never
// inherited from the OpenAI-compatible backend token: sending conversational
// credentials to an unrelated optional endpoint must be impossible, and
// validation rejects the selection while the key is missing.
type MiniMaxVLMConfig struct {
	BaseURL string        `koanf:"base_url"`
	APIKey  string        `koanf:"api_key"`
	Timeout time.Duration `koanf:"timeout"`
}

// ImageOpenAICompatConfig optionally points image recognition at a dedicated
// OpenAI-compatible endpoint. Empty BaseURL means "reuse the conversational
// backend"; a token without a base URL is rejected as ambiguous.
type ImageOpenAICompatConfig struct {
	BaseURL  string `koanf:"base_url"`
	APIToken string `koanf:"api_token"`
}

// SystemOneConfig is the SYSTEMONE__* section: the connection to the System
// One decision backend (the Jev protocol, POST /v1/systemone as served by
// llama.cpp ≥ b11361 or llama-swap ≥ v262). Empty BaseURL means the main LLM
// connector (llm.backends.openai_compat) also serves decisions, with its
// token. Either way the interaction decision engine stays NoOp, decision tools
// are never advertised, and no decision request is sent until a decision model
// is selected. The endpoint is deployment configuration on purpose — runtime
// model selection lives in SQLite, but endpoint URLs and credentials never do.
type SystemOneConfig struct {
	// BaseURL is the decision API base, e.g. http://llama-swap.internal:8080/v1.
	// The client appends /systemone and /models, adding /v1 first only when the
	// URL has no path.
	BaseURL string `koanf:"base_url"`
	// APIKey is the optional bearer token. llama-swap deployments typically
	// require it; a llama.cpp server without --api-key accepts requests
	// without any Authorization header.
	APIKey string `koanf:"api_key"`
	// Timeout bounds a single /v1/systemone request. Decision models answer
	// in forward passes without token generation, but CPU-only deployments
	// still prefill a persona-sized state, so the default is generous.
	Timeout time.Duration `koanf:"timeout"`
	// MaxResponseBytes caps how much of an error or answer body the client is
	// willing to read. The protocol allows bodies up to 32 MiB; this bot never
	// needs more than a fraction of that.
	MaxResponseBytes int64 `koanf:"max_response_bytes"`
	// InputBudgetBytes bounds the serialized decision request (state +
	// questions + protocol overhead). It is a composition limit, not a
	// guarantee that the request fits the model's context window or the
	// server's batch limits — those are deployment concerns.
	InputBudgetBytes int64 `koanf:"input_budget_bytes"`
}

// Validate checks the System One section so a mistyped value refuses the boot
// instead of misbehaving at request time. Connection settings are only
// enforced while an endpoint is configured, so an unconfigured feature never
// demands anything. An API key without a base URL is rejected as ambiguous,
// mirroring the image-recognition endpoint rules: credentials must never
// silently attach to an unspecified destination.
func (c SystemOneConfig) Validate() error {
	if c.Timeout <= 0 {
		return fmt.Errorf(
			"systemone.timeout must be positive (env SYSTEMONE__TIMEOUT), got %s",
			c.Timeout,
		)
	}

	if c.MaxResponseBytes <= 0 {
		return fmt.Errorf(
			"systemone.max_response_bytes must be positive (env SYSTEMONE__MAX_RESPONSE_BYTES), got %d",
			c.MaxResponseBytes,
		)
	}

	if c.InputBudgetBytes <= 0 {
		return fmt.Errorf(
			"systemone.input_budget_bytes must be positive (env SYSTEMONE__INPUT_BUDGET_BYTES), got %d",
			c.InputBudgetBytes,
		)
	}

	if c.BaseURL == "" {
		if c.APIKey != "" {
			return fmt.Errorf(
				"systemone.api_key is set without base_url; set base_url to configure the decision backend or remove the key (env SYSTEMONE__{BASE_URL,API_KEY})",
			)
		}

		return nil
	}

	return validateHTTPSEndpoint("systemone.base_url", c.BaseURL)
}

// ImageGenerationBackendOpenAICompat selects the OpenAI-compatible images
// backend (IMAGE_GENERATION__BACKEND).
const ImageGenerationBackendOpenAICompat = "openai_compat"

// ImageGenerationConfig is the IMAGE_GENERATION__* section: deployment
// configuration for the generate_image tool. An empty Backend means the whole
// feature is off — the tool is never advertised and nothing is ever sent. The
// generation model and the per-chat switch are runtime settings in SQLite
// (admin UI), not environment variables; endpoints, credentials and budgets
// stay here.
//
// Image generation is deliberately not an LLM feature route: it has its own
// endpoint and credentials, and future backends need not be LLMs at all. The
// openai_compat backend with neither a URL nor a token set uses the main
// connector (llm.backends.openai_compat) instead; Load fills the values in.
type ImageGenerationConfig struct {
	// Backend selects the implementation: "" (disabled) or "openai_compat".
	Backend      string                            `koanf:"backend"`
	OpenAICompat ImageGenerationOpenAICompatConfig `koanf:"openai_compat"`
	// Timeout caps one generation request. The turn deadline
	// (BOT__PROCESSING_TIMEOUT) still applies on top; see the image
	// generation spec for sizing guidance.
	Timeout time.Duration `koanf:"timeout"`
	// MaxImageBytes bounds the decoded image. The default is Telegram's
	// sendPhoto limit ("10 MB"), read as the decimal 10,000,000 bytes so an
	// accepted image can never sit just above the limit.
	MaxImageBytes int64 `koanf:"max_image_bytes"`
	// MaxConcurrent caps simultaneous generation requests across all chats.
	MaxConcurrent int `koanf:"max_concurrent"`
	// ChatCooldown spaces generation attempts per chat. Zero disables it.
	// It is a spend budget, so it lives here and not in the database.
	ChatCooldown time.Duration `koanf:"chat_cooldown"`
}

// ImageGenerationOpenAICompatConfig is the OpenAI-compatible images endpoint.
// BaseURL is the OpenAI-style base including the version segment (for example
// https://api.minimax.io/v1). A dedicated endpoint needs both fields; leaving
// both empty uses the main connector's pair. They are never mixed, so a
// credential cannot reach a destination it was not configured for.
type ImageGenerationOpenAICompatConfig struct {
	BaseURL  string `koanf:"base_url"`
	APIToken string `koanf:"api_token"`
	// OmitResponseFormat stops sending response_format. Set it for OpenAI's
	// gpt-image models, which reject the parameter and always return base64.
	OmitResponseFormat bool `koanf:"omit_response_format"`
}

// Enabled reports whether a generation backend is selected.
func (c ImageGenerationConfig) Enabled() bool { return c.Backend != "" }

// usesMainConnector reports an openai_compat backend without any connection of
// its own.
func (c ImageGenerationConfig) usesMainConnector() bool {
	return c.Backend == ImageGenerationBackendOpenAICompat &&
		c.OpenAICompat.BaseURL == "" && c.OpenAICompat.APIToken == ""
}

// inheritImageGenerationConnector fills the main connector into an image
// generation backend that has none of its own.
func (c *Config) inheritImageGenerationConnector() error {
	if !c.ImageGeneration.usesMainConnector() {
		return nil
	}

	baseURL := strings.TrimSpace(c.LLM.Backends.OpenAICompat.BaseURL)
	if baseURL == "" {
		return fmt.Errorf(
			"image_generation has no endpoint: set image_generation.openai_compat.{base_url,api_token} or llm.backends.openai_compat.base_url (env IMAGE_GENERATION__OPENAI_COMPAT__* or LLM__BACKENDS__OPENAI_COMPAT__BASE_URL)",
		)
	}

	if err := validateHTTPSEndpoint("image_generation endpoint from llm.backends.openai_compat.base_url", baseURL); err != nil {
		return err
	}

	c.ImageGeneration.OpenAICompat.BaseURL = baseURL
	c.ImageGeneration.OpenAICompat.APIToken = c.LLM.Backends.OpenAICompat.APIToken

	return nil
}

// Validate checks the image generation section so a mistyped value refuses
// the boot instead of misbehaving at request time. Limits are always checked;
// connection settings only while a backend is selected, so an unconfigured
// feature never demands anything.
func (c ImageGenerationConfig) Validate() error {
	if c.Timeout <= 0 {
		return fmt.Errorf(
			"image_generation.timeout must be positive (env IMAGE_GENERATION__TIMEOUT), got %s",
			c.Timeout,
		)
	}

	if c.MaxImageBytes <= 0 {
		return fmt.Errorf(
			"image_generation.max_image_bytes must be positive (env IMAGE_GENERATION__MAX_IMAGE_BYTES), got %d",
			c.MaxImageBytes,
		)
	}

	if c.MaxConcurrent < 1 {
		return fmt.Errorf(
			"image_generation.max_concurrent must be at least 1 (env IMAGE_GENERATION__MAX_CONCURRENT), got %d",
			c.MaxConcurrent,
		)
	}

	if c.ChatCooldown < 0 {
		return fmt.Errorf(
			"image_generation.chat_cooldown must not be negative (env IMAGE_GENERATION__CHAT_COOLDOWN), got %s",
			c.ChatCooldown,
		)
	}

	switch c.Backend {
	case "":
		return nil
	case ImageGenerationBackendOpenAICompat:
	default:
		return fmt.Errorf(
			"image_generation.backend contains an unknown backend (use %s or leave empty; env IMAGE_GENERATION__BACKEND)",
			ImageGenerationBackendOpenAICompat,
		)
	}

	if c.usesMainConnector() {
		return nil
	}

	if c.OpenAICompat.BaseURL == "" {
		return fmt.Errorf(
			"image_generation.openai_compat.base_url is required with an api_token (env IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL); leave both empty to use llm.backends.openai_compat",
		)
	}

	if c.OpenAICompat.APIToken == "" {
		return fmt.Errorf(
			"image_generation.openai_compat.api_token is required with a base_url (env IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN); the llm.backends.openai_compat token is not sent to another endpoint",
		)
	}

	return validateHTTPSEndpoint("image_generation.openai_compat.base_url", c.OpenAICompat.BaseURL)
}

// Load reads configuration from environment variables, applies defaults,
// and returns a populated *Config. An error is returned when a value is
// present but cannot be parsed (e.g. an integer that fails to convert).
//
// Environment variables use a `__` path delimiter; the first path component
// is the top-level config field. Within a path component, snake_case is used.
// Example: `LLM__FEATURES__CHAT__MODEL`, `STATE__IMAGE_CACHE_TTL`,
// `BOT__ADMIN_IDS`, `LLM__BACKENDS__OPENAI_COMPAT__BASE_URL`.
//
// Empty values are treated as "unset": defaults remain in effect. A non-empty
// value that fails to parse is a hard error.
func Load() (*Config, error) {
	k := koanf.New(".")

	if err := applyDefaults(k); err != nil {
		return nil, fmt.Errorf("config: apply defaults: %w", err)
	}

	if err := k.Load(env.Provider("__", env.Opt{
		TransformFunc: func(key, value string) (string, any) {
			// The provider is created without a prefix, so it sees every
			// process environment variable. Only variables that contain the
			// `__` path delimiter can map onto the config tree; blanking the
			// key makes the provider drop the variable entirely. Without this
			// filter, a plain scalar variable whose lowercased name collides
			// with a top-level config key (e.g. LOG=debug replacing the
			// whole log.* subtree) breaks unmarshalling and refuses the boot.
			// Variables with an unknown top-level prefix but a `__`
			// delimiter (e.g. FOO__BAR=x) land on unmapped keys and are
			// ignored by the struct unmarshal, so they are harmless. The
			// strictness is deliberate, not universal: a variable whose
			// second path segment names an existing config section of a
			// different type aborts the boot. MCP__SERVERS=prod, for
			// example, places a string on the mcp.servers map, and the
			// struct unmarshal fails with a type error instead of quietly
			// discarding the mistyped value.
			//
			// MCP header variables are dropped here unconditionally: they are
			// parsed directly from the environment after the unmarshal (see
			// applyMCPHeaderEnv). Routing them through the Koanf tree makes
			// two header names that are path-prefixes of each other (x.api as
			// a scalar vs x.api.key as a nested map) race in the merge, and
			// one of the two headers is silently lost depending on environ
			// order.
			if !strings.Contains(key, "__") {
				return "", nil
			}
			if isMCPHeaderVar(key) {
				return "", nil
			}
			if strings.TrimSpace(value) == "" {
				return "", nil
			}

			return strings.ToLower(key), value
		},
	}), nil); err != nil {
		return nil, fmt.Errorf("config: load env: %w", err)
	}

	if err := applyHistoryLimitAliases(k); err != nil {
		return nil, fmt.Errorf("config: apply history limit aliases: %w", err)
	}

	var cfg Config
	if err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		DecoderConfig: &mapstructure.DecoderConfig{
			WeaklyTypedInput: true,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				csvInt64SliceHook(),
				csvStringSliceHook(),
				mapstructure.StringToTimeDurationHookFunc(),
				decimalIntHook(),
			),
		},
	}); err != nil {
		return nil, fmt.Errorf("config: unmarshal: %w", err)
	}

	applyMCPHeaderEnv(&cfg)

	// Endpoint URLs are trimmed at load time: validate() trims only for its
	// own checks, so a value set with surrounding spaces would pass
	// validation and then fail the connection with a misleading error.
	for name, server := range cfg.MCP.Servers {
		trimmed := strings.TrimSpace(server.URL)
		if trimmed == server.URL {
			continue
		}
		server.URL = trimmed
		cfg.MCP.Servers[name] = server
	}

	// Endpoint URLs of the image-recognition section are trimmed like MCP
	// endpoints: a value with surrounding spaces would otherwise pass
	// validation and fail at connection time with a misleading error.
	cfg.LLM.ImageRecognition.MiniMaxVLM.BaseURL = strings.TrimSpace(cfg.LLM.ImageRecognition.MiniMaxVLM.BaseURL)
	cfg.LLM.ImageRecognition.OpenAICompat.BaseURL = strings.TrimSpace(cfg.LLM.ImageRecognition.OpenAICompat.BaseURL)

	// The System One endpoint follows the same rule.
	cfg.SystemOne.BaseURL = strings.TrimSpace(cfg.SystemOne.BaseURL)

	// So does the image generation endpoint; the backend name is a
	// case-insensitive enum.
	cfg.ImageGeneration.OpenAICompat.BaseURL = strings.TrimSpace(cfg.ImageGeneration.OpenAICompat.BaseURL)
	cfg.ImageGeneration.Backend = strings.ToLower(strings.TrimSpace(cfg.ImageGeneration.Backend))

	// Per-feature model fallback: summarize and image_recognition inherit the
	// chat model when not explicitly set. This keeps the existing operator
	// experience of "set CHAT and you're done" while still allowing overrides.
	if cfg.LLM.Features.Summarize.Model == "" {
		cfg.LLM.Features.Summarize.Model = cfg.LLM.Features.Chat.Model
	}
	if cfg.LLM.Features.ImageRecognition.Model == "" {
		cfg.LLM.Features.ImageRecognition.Model = cfg.LLM.Features.Chat.Model
	}

	// Recognizer normalization: the seeded default covers the env path, but a
	// zero-value struct (tests, direct construction) also selects the
	// OpenAI-compatible default.
	if cfg.LLM.ImageRecognition.Recognizer == "" {
		cfg.LLM.ImageRecognition.Recognizer = ImageRecognizerOpenAICompat
	}

	if err := cfg.MCP.Validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	if err := cfg.LLM.validateImageRecognition(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	if err := cfg.Content.Validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	if err := cfg.Bot.AutoSummary.Validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	if err := cfg.SystemOne.Validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	if err := cfg.ImageGeneration.Validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	if err := cfg.inheritImageGenerationConnector(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	return &cfg, nil
}

// applyDefaults seeds the Koanf instance with the values that the operator
// would otherwise have to set explicitly. Env values loaded later override
// these defaults.
func applyDefaults(k *koanf.Koanf) error {
	defaults := map[string]any{
		"llm.tool_loop_max_iterations":               6,
		"llm.image_recognition_enabled":              true,
		"llm.image_recognition.recognizer":           ImageRecognizerOpenAICompat,
		"llm.image_recognition.max_image_bytes":      int64(10 << 20),
		"llm.image_recognition.minimax_vlm.base_url": DefaultMiniMaxVLMBaseURL,
		"llm.image_recognition.minimax_vlm.timeout":  "60s",
		"bot.uncompressed_history_limit":             15,
		"bot.history_summary_threshold":              5,
		"bot.processing_timeout":                     "30s",
		"bot.auto_summary.min_text_length":           2000,
		"bot.auto_summary.url_cooldown":              "12h",
		"bot.auto_summary.max_links_per_message":     3,
		"state.max_bytes":                            int64(256 << 20),
		"state.history_max_bytes":                    int64(160 << 20),
		"state.history_streams_max":                  1024,
		"state.image_cache_max_bytes":                int64(64 << 20),
		"state.image_cache_ttl":                      "24h",
		"log.level":                                  "info",
		"persistent.store_path":                      "/data/db.sqlite",
		"search.backend":                             SearchBackendNone,
		"content.fetch.timeout":                      "10s",
		"content.fetch.max_body_bytes":               int64(2 << 20),
		"content.fetch.max_redirects":                5,
		"content.fetch.user_agent":                   DefaultContentUserAgent,
		"content.extract.backends":                   "readability,trafilatura,domdistiller",
		"systemone.timeout":                          "60s",
		"systemone.max_response_bytes":               int64(4 << 20),
		"systemone.input_budget_bytes":               int64(96 << 10),
		"image_generation.timeout":                   "60s",
		"image_generation.max_image_bytes":           int64(10_000_000),
		"image_generation.max_concurrent":            2,
		"image_generation.chat_cooldown":             "60s",
	}
	for key, value := range defaults {
		if err := k.Set(key, value); err != nil {
			return fmt.Errorf("set %q: %w", key, err)
		}
	}

	return nil
}

// historyLimitAliases maps the documented environment variable paths of the
// history limits onto the BotConfig paths where the fields actually live. The
// limits used to be part of the LLM section before the Koanf migration, so
// their documented names (LLM__UNCOMPRESSED_HISTORY_LIMIT,
// LLM__HISTORY_SUMMARY_THRESHOLD) carry the llm.* prefix. When such a variable
// is present in the environment, its value is copied onto the bot.* path.
// Because the alias is applied last, a documented LLM__* variable wins if the
// same limit is also provided through its canonical BOT__* name.
func applyHistoryLimitAliases(k *koanf.Koanf) error {
	aliases := [][2]string{
		{"llm.uncompressed_history_limit", "bot.uncompressed_history_limit"},
		{"llm.history_summary_threshold", "bot.history_summary_threshold"},
	}

	for _, alias := range aliases {
		// The llm.* path only exists when the environment provided it: the
		// defaults for these fields are seeded under bot.* directly.
		value := k.Get(alias[0])
		if value == nil {
			continue
		}
		if err := k.Set(alias[1], value); err != nil {
			return fmt.Errorf("set %q from %q: %w", alias[1], alias[0], err)
		}
	}

	return nil
}

// isMCPHeaderVar reports whether an environment variable name is an MCP
// request header: MCP__SERVERS__<SERVER>__HEADERS__<SEG>[__SEG...]. The shape
// is checked before lowercasing, so the segment comparison is case-insensitive.
func isMCPHeaderVar(key string) bool {
	parts := strings.Split(key, "__")

	return len(parts) >= 5 &&
		strings.EqualFold(parts[0], "mcp") &&
		strings.EqualFold(parts[1], "servers") &&
		strings.EqualFold(parts[3], "headers")
}

// applyMCPHeaderEnv merges MCP request headers from the environment directly
// into the loaded config, bypassing Koanf. Environment variable names cannot
// contain "-", so a hyphenated header is spelled with multiple `__`-separated
// segments: MCP__SERVERS__S__HEADERS__X__API__KEY yields the header name
// "x-api-key". A single segment keeps its literal underscores:
// HEADERS__X_API_KEY yields "x_api_key". Keys are lowercased, matching the
// env provider's transform.
//
// Headers are parsed here because Koanf models a header name as a nested
// path under mcp.servers.<name>.headers, and a merge of two names that are
// path-prefixes of each other (x.api scalar vs x.api.key map) silently drops
// one of the two depending on environ order. Headers for a server name with
// no entry in cfg.MCP.Servers are silently skipped, mirroring how the struct
// unmarshal ignores unmapped keys. Blank values are treated as unset, like
// every other variable.
func applyMCPHeaderEnv(cfg *Config) {
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !isMCPHeaderVar(key) {
			continue
		}
		if strings.TrimSpace(value) == "" {
			continue
		}

		parts := strings.Split(key, "__")
		server := strings.ToLower(parts[2])
		serverCfg, ok := cfg.MCP.Servers[server]
		if !ok {
			continue
		}

		headerName := strings.ToLower(strings.Join(parts[4:], "-"))
		if serverCfg.Headers == nil {
			serverCfg.Headers = make(map[string]string)
		}
		serverCfg.Headers[headerName] = value
		cfg.MCP.Servers[server] = serverCfg
	}
}

// RouteForFeature returns the per-feature model route for the given feature name.
// The feature names match the values used by the LLM service (e.g. "chat",
// "summarize", "image_recognition").
func (c LLMConfig) RouteForFeature(feature string) (FeatureRouteConfig, error) {
	switch feature {
	case "chat":
		return c.Features.Chat, nil
	case "summarize":
		return c.Features.Summarize, nil
	case "image_recognition":
		return c.Features.ImageRecognition, nil
	default:
		return FeatureRouteConfig{}, fmt.Errorf("unknown feature %q", feature)
	}
}

// validateImageRecognition checks the image-recognition subsystem
// configuration. Recognizer selection and numeric bounds are validated
// whenever set; connection requirements are only enforced while recognition is
// enabled, so a disabled feature never demands a MiniMax key. When MiniMax VLM
// is selected the API key must be set explicitly: it is deliberately not
// inherited from the OpenAI-compatible backend token, and the error names
// both variables so inherited-credential misuse cannot pass silently.
func (c LLMConfig) validateImageRecognition() error {
	ir := c.ImageRecognition

	switch ir.Recognizer {
	case "", ImageRecognizerOpenAICompat:
		// Default: the shared OpenAI-compatible route.
	case ImageRecognizerMiniMaxVLM:
		// Validated below.
	default:
		return fmt.Errorf(
			"llm.image_recognition.recognizer contains an unknown recognizer (use %s or %s; env LLM__IMAGE_RECOGNITION__RECOGNIZER)",
			ImageRecognizerOpenAICompat, ImageRecognizerMiniMaxVLM,
		)
	}

	if ir.MaxImageBytes <= 0 {
		return fmt.Errorf(
			"llm.image_recognition.max_image_bytes must be positive (env LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES), got %d",
			ir.MaxImageBytes,
		)
	}

	if ir.MiniMaxVLM.Timeout <= 0 {
		return fmt.Errorf(
			"llm.image_recognition.minimax_vlm.timeout must be positive (env LLM__IMAGE_RECOGNITION__MINIMAX_VLM__TIMEOUT), got %s",
			ir.MiniMaxVLM.Timeout,
		)
	}

	if ir.MiniMaxVLM.BaseURL != "" {
		if err := validateHTTPSEndpoint("llm.image_recognition.minimax_vlm.base_url", ir.MiniMaxVLM.BaseURL); err != nil {
			return err
		}
	}

	if ir.OpenAICompat.BaseURL != "" {
		if err := validateHTTPSEndpoint("llm.image_recognition.openai_compat.base_url", ir.OpenAICompat.BaseURL); err != nil {
			return err
		}
	} else if ir.OpenAICompat.APIToken != "" {
		return fmt.Errorf(
			"llm.image_recognition.openai_compat.api_token is set without base_url; set base_url to configure a separate image endpoint or remove the token (env LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__{BASE_URL,API_TOKEN})",
		)
	}

	if !c.ImageRecognitionEnabled {
		return nil
	}

	if ir.Recognizer == ImageRecognizerMiniMaxVLM && ir.MiniMaxVLM.APIKey == "" {
		return fmt.Errorf(
			"llm.image_recognition.minimax_vlm.api_key is required when recognizer is %s and image recognition is enabled (env LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY); it is not inherited from llm.backends.openai_compat.api_token (LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN)",
			ImageRecognizerMiniMaxVLM,
		)
	}

	return nil
}

// validateHTTPSEndpoint checks that rawURL parses as an http(s) URL. Errors
// quote the endpoint only in redacted form: endpoint URLs can carry
// credentials, and validation errors reach stderr and container logs.
func validateHTTPSEndpoint(path, rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("%s %q is not a valid url", path, urlredact.RedactOne(rawURL))
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("%s %q must use http or https", path, urlredact.RedactOne(rawURL))
	}
}

// Validate checks the MCP configuration for semantic problems. Servers are
// only validated when MCP is enabled: the manager short-circuits on Enabled
// and never connects, so an operator who set MCP variables but forgot
// MCP__ENABLED=true gets a booting bot instead of a refused one. The checks
// are:
//
//   - `URL` is a valid HTTP or HTTPS URL; HTTPS is required unless `Insecure` is true.
//   - `Timeout`, if set, is positive. It is a per-tool-call timeout and has no
//     upper limit; zero means "use the package default".
//   - `InvocationPolicy`, if non-empty, matches a known policy value.
//   - `ResultCharBudget`, if set, is positive. Zero (or absent) means "use the
//     default budget"; there is no upper cap.
//   - `SideEffecting` nil is allowed (the bot derives it from `destructiveHint`).
//   - `Headers` keys are non-empty and must not name a protocol-managed
//     header (values are never validated; they are secrets and must not be
//     logged at startup).
func (c MCPConfig) Validate() error {
	if !c.Enabled {
		return nil
	}

	for name, server := range c.Servers {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("mcp.servers: server name must not be empty")
		}
		if err := server.validate(name); err != nil {
			return err
		}
	}

	return nil
}

// redactMCPEndpoint reduces a configured MCP endpoint to scheme://host/path
// before it is echoed into a validation error, which ends up in stderr and
// container logs. MCP endpoints commonly carry credentials (as query
// parameters or userinfo), and the scheme may be one the validation below
// rejects, so no validation path may quote the endpoint verbatim; the
// redaction accepts any scheme, not just http(s).
func redactMCPEndpoint(rawURL string) string {
	return urlredact.RedactOne(rawURL)
}

// mcpProtocolHeaders lists the header names the MCP streamable-HTTP transport
// sets itself on every request: Accept, Content-Type, Mcp-Session-Id, and
// MCP-Protocol-Version. The MCP client applies operator headers with
// Header.Set (replace semantics, deliberate: no duplicate headers), so an
// operator entry with one of these names replaces the SDK-set value and
// breaks the protocol handshake at boot with a confusing server error. They
// are refused at load time instead. HTTP header names are case-insensitive,
// so the check is too.
var mcpProtocolHeaders = map[string]struct{}{
	"accept":               {},
	"content-type":         {},
	"mcp-session-id":       {},
	"mcp-protocol-version": {},
}

func (s MCPServerConfig) validate(name string) error {
	rawURL := strings.TrimSpace(s.URL)
	if rawURL == "" {
		return fmt.Errorf("mcp.servers.%s.url is required", name)
	}

	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil {
		// A *url.Error quotes the raw URL it failed on, so rebuild it around
		// the redacted endpoint: the query (often credentials) must stay out
		// of startup diagnostics while the cause stays wrapped for callers.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = &url.Error{Op: uerr.Op, URL: redactMCPEndpoint(rawURL), Err: uerr.Err}
		}

		return fmt.Errorf("mcp.servers.%s.url %q is not a valid URL: %w", name, redactMCPEndpoint(rawURL), err)
	}

	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
		// always allowed
	case "http":
		if !s.Insecure {
			return fmt.Errorf("mcp.servers.%s.url %q uses http://; set mcp.servers.%s.insecure=true to allow it", name, redactMCPEndpoint(rawURL), name)
		}
	default:
		return fmt.Errorf("mcp.servers.%s.url %q has unsupported scheme %q (use https or http with insecure=true)", name, redactMCPEndpoint(rawURL), parsed.Scheme)
	}

	// Timeout is a per-tool-call timeout: when set it must simply be positive.
	// There is no upper clamp, because slow tools such as browser automation
	// legitimately need 120s or more. Zero means "use the client default".
	if s.Timeout < 0 {
		return fmt.Errorf("mcp.servers.%s.timeout must be positive when set (omit it to use the default), got %s", name, s.Timeout)
	}

	if s.InvocationPolicy != "" {
		switch InvocationPolicyFor(s.InvocationPolicy) {
		case InvocationPolicyExplicitRequestOnly, InvocationPolicyDiscretionary, InvocationPolicyDiscretionaryPaid:
			// ok
		default:
			return fmt.Errorf("mcp.servers.%s.invocation_policy %q is not a known value (use explicit_request_only, discretionary, or discretionary_paid)", name, s.InvocationPolicy)
		}
	}

	// Zero means "unset": the per-tool budget falls back to the default.
	if s.ResultCharBudget < 0 || (s.ResultCharBudget > 0 && s.ResultCharBudget < toolbudget.MinChars) {
		return fmt.Errorf("mcp.servers.%s.result_char_budget %d must be at least %d when set (omit it to use the default budget)", name, s.ResultCharBudget, toolbudget.MinChars)
	}

	for headerName := range s.Headers {
		if strings.TrimSpace(headerName) == "" {
			return fmt.Errorf("mcp.servers.%s.headers contains an empty header name", name)
		}
		if _, managed := mcpProtocolHeaders[strings.ToLower(headerName)]; managed {
			// The name is echoed deliberately; the value is a secret and
			// must never appear in startup diagnostics.
			return fmt.Errorf("mcp.servers.%s.headers: %q is managed by the MCP protocol and cannot be overridden", name, headerName)
		}
	}

	return nil
}

// decimalIntHook decodes string values into integer fields with
// strconv.ParseInt in base 10. With WeaklyTypedInput, mapstructure would
// otherwise parse numeric strings via ParseInt(s, 0, ...), so a leading zero
// meant octal: "010" silently became 8 and "08" refused the boot. The
// pre-Koanf loader used strconv.Atoi, i.e. base 10. A value that fails to
// parse is returned as an error, matching the documented contract that a
// present-but-unparseable env value is a hard startup error instead of a
// silent fallback to the default. The hook runs after the duration hook, so
// duration strings never reach it, and its type assertion skips non-string
// values that earlier hooks already converted.
func decimalIntHook() mapstructure.DecodeHookFunc {
	return func(f, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || (t.Kind() != reflect.Int && t.Kind() != reflect.Int64) {
			return data, nil
		}
		raw, ok := data.(string)
		if !ok {
			return data, nil
		}
		n, err := strconv.ParseInt(raw, 10, t.Bits())
		if err != nil {
			return nil, cannotParseIntError(err)
		}

		return n, nil
	}
}

// cannotParseIntError renders a numeric parse failure without echoing the
// offending value: configuration errors reach plain stderr before the secret
// registry exists, and a mispasted credential into a numeric variable must
// not reappear in the startup output. mapstructure wraps the returned error
// with the setting's name and path, so the failure stays attributable.
func cannotParseIntError(err error) error {
	switch {
	case errors.Is(err, strconv.ErrSyntax):
		return fmt.Errorf("cannot parse value as int: invalid syntax")
	case errors.Is(err, strconv.ErrRange):
		return fmt.Errorf("cannot parse value as int: value out of range")
	default:
		return fmt.Errorf("cannot parse value as int")
	}
}

// csvInt64SliceHook parses a comma-separated string of decimal integers into a
// []int64. Empty entries are skipped; an unparseable entry is a hard error
// (operators benefit from knowing the value is broken rather than silently
// losing a permission).
func csvInt64SliceHook() mapstructure.DecodeHookFunc {
	int64SliceType := reflect.TypeOf([]int64(nil))

	return func(f, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || t != int64SliceType {
			return data, nil
		}
		raw, ok := data.(string)
		if !ok {
			return data, nil
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return []int64{}, nil
		}
		parts := strings.Split(raw, ",")
		out := make([]int64, 0, len(parts))
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			n, err := strconv.ParseInt(part, 10, 64)
			if err != nil {
				return nil, cannotParseIntError(err)
			}
			out = append(out, n)
		}

		return out, nil
	}
}

// csvStringSliceHook splits a comma-separated string into a []string. Empty
// entries are skipped. The default mapstructure.StringToSliceHookFunc does
// not trim whitespace or skip empties, so we override it for this type.
func csvStringSliceHook() mapstructure.DecodeHookFunc {
	stringSliceType := reflect.TypeOf([]string(nil))

	return func(f, t reflect.Type, data any) (any, error) {
		if f.Kind() != reflect.String || t != stringSliceType {
			return data, nil
		}
		raw, ok := data.(string)
		if !ok {
			return data, nil
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return []string{}, nil
		}
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}

		return out, nil
	}
}
