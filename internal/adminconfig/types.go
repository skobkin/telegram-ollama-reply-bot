package adminconfig

import (
	"context"
	"slices"
	"time"
)

type InteractivityMode string

const (
	// InteractivityDisabled means the bot ignores ordinary chat messages in that chat.
	// It still answers explicit admin DM commands and other dedicated command handlers.
	InteractivityDisabled InteractivityMode = "disabled"
	// InteractivityMentionsOnly means the bot directly answers mentions and
	// private chats only. Replies to its messages in groups are left to
	// proactive participation, like any other message.
	InteractivityMentionsOnly InteractivityMode = "mentions_only"
	// InteractivityMentionsReplies means the bot directly answers mentions,
	// replies to its own messages and private chats.
	InteractivityMentionsReplies InteractivityMode = "mentions_or_replies"
)

func InteractivityModes() []InteractivityMode {
	return []InteractivityMode{
		InteractivityDisabled,
		InteractivityMentionsOnly,
		InteractivityMentionsReplies,
	}
}

// InteractionProfile selects how proactively the bot participates in a chat
// when a message did not produce an explicit trigger. The values are stable
// storage identifiers for the five built-in decision profiles; their policy
// parameters live in the interactivity engine, not here.
type InteractionProfile string

const (
	// ProfileNonInteractive disables proactive participation entirely: the
	// decision engine is a NoOp that makes no backend call. This is the
	// global default.
	ProfileNonInteractive InteractionProfile = "non_interactive"
	// ProfileReactionsLow reacts rarely, never replies.
	ProfileReactionsLow InteractionProfile = "reactions_low"
	// ProfileReactionsHigh reacts more eagerly, never replies.
	ProfileReactionsHigh InteractionProfile = "reactions_high"
	// ProfileTalkLow reacts rarely and replies very conservatively.
	ProfileTalkLow InteractionProfile = "talk_low"
	// ProfileTalkHigh reacts and replies most eagerly of the built-ins.
	ProfileTalkHigh InteractionProfile = "talk_high"
)

// InteractionProfiles lists the supported interaction profile identifiers.
func InteractionProfiles() []InteractionProfile {
	return []InteractionProfile{
		ProfileNonInteractive,
		ProfileReactionsLow,
		ProfileReactionsHigh,
		ProfileTalkLow,
		ProfileTalkHigh,
	}
}

// IsValidInteractionProfile reports whether the value is a supported profile.
func IsValidInteractionProfile(profile InteractionProfile) bool {
	for _, supported := range InteractionProfiles() {
		if profile == supported {
			return true
		}
	}

	return false
}

// InteractionProfileLabel returns the display label of a profile, used in
// screen text.
func InteractionProfileLabel(profile InteractionProfile) string {
	switch profile {
	case ProfileNonInteractive:
		return "Non-interactive"
	case ProfileReactionsLow:
		return "Reactions (low)"
	case ProfileReactionsHigh:
		return "Reactions (high)"
	case ProfileTalkLow:
		return "Talk (low)"
	case ProfileTalkHigh:
		return "Talk (high)"
	default:
		if IsCustomProfileID(profile) {
			return customProfileLabel(profile)
		}

		return string(profile)
	}
}

type PreviewMode string

const (
	// PreviewModeOff disables previews; the bot keeps the plain typing
	// indicator. This is the effective mode whenever the global master
	// switch is off, regardless of overrides.
	PreviewModeOff PreviewMode = "off"
	// PreviewModeTools shows the neutral progress indicator and standard
	// tools only.
	PreviewModeTools PreviewMode = "tools"
	// PreviewModeAllTools shows all tools including internal ones, plus
	// execution durations.
	PreviewModeAllTools PreviewMode = "all_tools"
)

// PreviewModes lists the supported per-chat preview modes (includes off).
func PreviewModes() []PreviewMode {
	return []PreviewMode{PreviewModeOff, PreviewModeTools, PreviewModeAllTools}
}

// GlobalPreviewModes lists the supported global default modes. There is no
// global "off": the ShowReplyPreviews master switch governs that, so stored
// per-chat overrides survive a master toggle.
func GlobalPreviewModes() []PreviewMode {
	return []PreviewMode{PreviewModeTools, PreviewModeAllTools}
}

// IsValidPreviewMode reports whether the value is a supported preview mode.
func IsValidPreviewMode(mode PreviewMode) bool {
	for _, supported := range PreviewModes() {
		if mode == supported {
			return true
		}
	}

	return false
}

// IsValidGlobalPreviewMode reports whether the value is a supported global
// default preview mode (no off — see GlobalPreviewModes).
func IsValidGlobalPreviewMode(mode PreviewMode) bool {
	for _, supported := range GlobalPreviewModes() {
		if mode == supported {
			return true
		}
	}

	return false
}

// URLFetchPolicy limits which URLs the model may open with its fetch tool
// and its feed tools (read_feed, find_feeds).
// It does not affect fetches the bot makes itself (/summarize, auto summary).
type URLFetchPolicy string

const (
	// URLFetchUnrestricted allows any URL that passes the network checks.
	URLFetchUnrestricted URLFetchPolicy = "unrestricted"
	// URLFetchKnownOnly allows only URLs that already appear in a source the
	// model did not write: chat messages of users, web search results and the
	// URLs the feed tools return.
	URLFetchKnownOnly URLFetchPolicy = "known_only"
	// URLFetchOff withholds the fetch and feed tools from the model.
	URLFetchOff URLFetchPolicy = "off"
)

// DefaultURLFetchPolicy applies when no policy is stored.
const DefaultURLFetchPolicy = URLFetchKnownOnly

// URLFetchPolicies lists the supported URL fetch policies.
func URLFetchPolicies() []URLFetchPolicy {
	return []URLFetchPolicy{URLFetchUnrestricted, URLFetchKnownOnly, URLFetchOff}
}

// IsValidURLFetchPolicy reports whether the value is a supported policy.
func IsValidURLFetchPolicy(policy URLFetchPolicy) bool {
	return slices.Contains(URLFetchPolicies(), policy)
}

// StaleMessageAge is how old an incoming message may be before the bot
// records it in history but does not answer it. "off" disables the rule.
type StaleMessageAge string

// DefaultStaleMessageAge applies when no age is stored.
const DefaultStaleMessageAge StaleMessageAge = "10m"

const staleMessageAgeOff StaleMessageAge = "off"

// staleMessageAgeDurations maps every supported age to its duration.
var staleMessageAgeDurations = map[StaleMessageAge]time.Duration{
	"2m":  2 * time.Minute,
	"5m":  5 * time.Minute,
	"10m": 10 * time.Minute,
	"30m": 30 * time.Minute,
	"1h":  time.Hour,
	"3h":  3 * time.Hour,
}

// StaleMessageAges lists the supported ages in ascending order, "off" last.
func StaleMessageAges() []StaleMessageAge {
	return []StaleMessageAge{"2m", "5m", "10m", "30m", "1h", "3h", staleMessageAgeOff}
}

// IsValidStaleMessageAge reports whether the value is a supported age.
func IsValidStaleMessageAge(v string) bool {
	return slices.Contains(StaleMessageAges(), StaleMessageAge(v))
}

// Duration returns the age as a duration. The boolean is false for "off",
// where the rule is disabled. An empty value means the default; so does an
// unknown one, a defensive fallback since stored values are validated on write.
func (a StaleMessageAge) Duration() (time.Duration, bool) {
	if a == staleMessageAgeOff {
		return 0, false
	}
	if duration, ok := staleMessageAgeDurations[a]; ok {
		return duration, true
	}

	return staleMessageAgeDurations[DefaultStaleMessageAge], true
}

// AccessPolicy decides which chats the bot serves beyond admin DMs.
type AccessPolicy string

const (
	// AccessPolicyAllowlist serves only chats on the whitelist. An empty
	// allowlist denies all ordinary chats (admin DMs stay exempt).
	AccessPolicyAllowlist AccessPolicy = "allowlist"
	// AccessPolicyAllowAll serves every chat regardless of whitelist
	// membership. Membership data is preserved and still shown.
	AccessPolicyAllowAll AccessPolicy = "allow_all"
)

// AccessPolicies lists the supported access policies.
func AccessPolicies() []AccessPolicy {
	return []AccessPolicy{AccessPolicyAllowlist, AccessPolicyAllowAll}
}

// IsValidAccessPolicy reports whether the value is a supported policy.
func IsValidAccessPolicy(policy AccessPolicy) bool {
	for _, supported := range AccessPolicies() {
		if policy == supported {
			return true
		}
	}

	return false
}

// WhitelistEntry is one allowlist membership row with audit fields.
type WhitelistEntry struct {
	ChatID  int64
	AddedAt time.Time
	AddedBy int64
}

type PromptFeature string

const (
	PromptFeatureChat             PromptFeature = "chat"
	PromptFeatureSummarize        PromptFeature = "summarize"
	PromptFeatureImageRecognition PromptFeature = "image_recognition"

	// PromptFeatureDecisionInstructions names the decision instructions where
	// the admin UIs list them next to the prompts. They are not a template:
	// the value is the settings field of the same name, so it is not part of
	// PromptFeatures and IsPromptFeature rejects it.
	PromptFeatureDecisionInstructions PromptFeature = "decision_instructions"
)

type GlobalSettings struct {
	CharacterName            string
	Language                 string
	Gender                   string
	DefaultInteractivityMode InteractivityMode
	// DefaultAutoSummaryEnabled is the global default of the per-chat
	// auto-summarizer toggle. Chats without an explicit override inherit it.
	DefaultAutoSummaryEnabled bool
	// ShowReplyPreviews is the master switch for live reply previews. When
	// off, no previews are shown and per-chat preview overrides have no
	// effect (they stay stored for re-enabling).
	ShowReplyPreviews bool
	// DefaultPreviewMode is the preview mode for chats without an override.
	DefaultPreviewMode PreviewMode
	// KeepToolHistory controls whether completed tool calls are appended as
	// a collapsible section to final replies when previews are enabled.
	KeepToolHistory bool
	// WebSearchEnabled is the global default for whether the model may use
	// external web search. It only matters while a search provider is
	// selected and has its API key; it can never create a search capability.
	WebSearchEnabled bool
	// URLFetchPolicy is the global default for which URLs the model may open.
	// "" resolves to DefaultURLFetchPolicy.
	URLFetchPolicy URLFetchPolicy
	// StaleMessageAge is how old a message may be before it gets no reply.
	// Global only; "" resolves to DefaultStaleMessageAge.
	StaleMessageAge StaleMessageAge
	// ImageGenerationEnabled is the global default for whether the model may
	// generate images. It only matters when a generation backend is
	// configured in the environment (IMAGE_GENERATION__BACKEND); it can never
	// create a generation capability.
	ImageGenerationEnabled bool
	// ChatModel is the global default generation model. "" means none is
	// selected: the bot cannot reply until an admin picks one.
	ChatModel string
	// SummarizeModel is the global summarize model. "" means unset: the
	// global chat model summarizes.
	SummarizeModel string
	// ImageRecognitionModel is the global image-recognition model. "" means
	// unset: the global chat model recognizes images. It has no effect while
	// the selected recognizer is MiniMax, which takes no model selection.
	ImageRecognitionModel string
	// ImageGenerationModel is the global image-generation model name passed to
	// the generation backend. It has no fallback: ""
	// means no model is selected, and the generate_image tool stays
	// unavailable until an operator sets one. Global-only, like
	// ImageRecognitionModel.
	ImageGenerationModel string
	// SystemOneModel is the global default decision model used by the
	// interaction engine and the decision tools. It has no fallback: ""
	// means the decision backend is unconfigured for chats without an
	// explicit override.
	SystemOneModel string
	// DefaultInteractionProfile is the global default proactive-participation
	// profile. "" resolves to Non-Interactive.
	DefaultInteractionProfile InteractionProfile
	// DecisionInstructions carries operator guidance for the decision engine
	// (topics to engage with, expected social behavior). "" means unset.
	DecisionInstructions string
	// ImageRecognitionEnabled is the global default for describing images.
	// It only matters while a recognizer is available in this deployment.
	ImageRecognitionEnabled bool
	// DescribeImagesBeforeDeciding is the global default for whether the
	// proactive decision may call the image recognizer. Off (the default)
	// leaves undescribed images out of the decision context.
	DescribeImagesBeforeDeciding bool
	// ScheduledTasksEnabled is the global default for scheduled tasks: whether
	// the model may create them and the scheduler runs them. Off by default.
	ScheduledTasksEnabled bool
	// Runtime holds the operational limits and choices. nil (test stores that
	// never set it) means DefaultRuntimeSettings; the SQLite store always
	// fills it.
	Runtime   *RuntimeSettings
	UpdatedAt time.Time
	UpdatedBy int64
}

// RuntimeOrDefault returns the stored runtime settings, or the defaults when
// none are set.
func (g GlobalSettings) RuntimeOrDefault() RuntimeSettings {
	if g.Runtime == nil {
		return DefaultRuntimeSettings()
	}

	return *g.Runtime
}

type ChatSettings struct {
	ChatID            int64
	CharacterName     string
	Language          string
	Gender            string
	InteractivityMode InteractivityMode
	HasInteractivity  bool
	// AutoSummaryEnabled opts the chat into automatic summarization of
	// linked long-form content. nil means inherit the global default.
	AutoSummaryEnabled *bool
	// PreviewMode overrides the global default preview mode. "" (has=false)
	// means inherit.
	PreviewMode    PreviewMode
	HasPreviewMode bool
	// KeepToolHistory overrides the global tool-history retention. nil means
	// inherit the global default.
	KeepToolHistory *bool
	// WebSearchEnabled overrides the global web search permission. nil means
	// inherit the global default.
	WebSearchEnabled *bool
	// URLFetchPolicy overrides the global URL fetch policy. "" means inherit
	// the global default.
	URLFetchPolicy URLFetchPolicy
	// ImageGenerationEnabled overrides the global image generation
	// permission. nil means inherit the global default.
	ImageGenerationEnabled *bool
	// ImageRecognitionEnabled overrides the global image recognition switch.
	// nil means inherit the global default.
	ImageRecognitionEnabled *bool
	// DescribeImagesBeforeDeciding overrides the global switch for recognizing
	// images before the proactive decision. nil means inherit.
	DescribeImagesBeforeDeciding *bool
	// ScheduledTasksEnabled overrides the global scheduled tasks switch. nil
	// means inherit.
	ScheduledTasksEnabled *bool
	// ChatModel overrides the generation model. "" means inherit the global
	// default (which may itself be unset: then the chat gets no replies).
	ChatModel string
	// SystemOneModel overrides the decision model. "" means inherit the
	// global default.
	SystemOneModel string
	// InteractionProfile overrides the proactive-participation profile.
	// "" means inherit the global default.
	InteractionProfile InteractionProfile
	// DecisionInstructions overrides the decision-engine guidance. "" means
	// inherit; an explicitly-empty override is not representable (cleared
	// overrides inherit), mirroring every other inheritable string field.
	DecisionInstructions string
	UpdatedAt            time.Time
	UpdatedBy            int64
}

type PromptTemplate struct {
	Feature   PromptFeature
	ScopeType string
	ScopeID   int64
	Template  string
	UpdatedAt time.Time
	UpdatedBy int64
}

type ChatCatalogEntry struct {
	ChatID      int64
	ChatType    string
	Title       string
	Username    string
	DisplayName string
	FirstSeenAt time.Time
	LastSeenAt  time.Time
}

type ResolvedChatConfig struct {
	CharacterName     string
	Language          string
	Gender            string
	InteractivityMode InteractivityMode
	// AutoSummaryEnabled is the effective auto-summarizer switch for the
	// chat: the global default unless the chat overrides it.
	AutoSummaryEnabled bool
	// PreviewMode is the effective preview mode: off whenever the master
	// switch is off (overrides preserved but inert), otherwise the chat
	// override or the global default.
	PreviewMode PreviewMode
	// KeepToolHistory is the effective tool-history retention switch.
	KeepToolHistory bool
	// WebSearchEnabled is the effective web search permission: the chat
	// override, else the global default.
	WebSearchEnabled bool
	// URLFetchPolicy is the effective URL fetch policy: the chat override,
	// else the global default. Never empty.
	URLFetchPolicy URLFetchPolicy
	// ImageGenerationEnabled is the effective image generation permission:
	// the chat override, else the global default.
	ImageGenerationEnabled bool
	// ChatModel is the effective generation model: the chat override, else
	// the global default. "" means none is selected and the chat gets no
	// generated replies.
	ChatModel string
	// SummarizeModel is the effective summarize model. Summarize is a
	// global-only feature (no per-chat override exists): the global
	// summarize model, else the global chat model. "" means neither is
	// selected.
	SummarizeModel string
	// ImageRecognitionModel is the effective image-recognition model, a
	// global-only setting like SummarizeModel with the same fallback to the
	// global chat model. It has no effect while the selected recognizer is
	// MiniMax, which takes no model selection.
	ImageRecognitionModel string
	// ImageGenerationModel is the effective image-generation model, a
	// global-only setting. "" means none is selected.
	ImageGenerationModel string
	// SystemOneModel is the effective decision model: the chat override,
	// else the global default. "" means the decision backend is
	// unconfigured for this chat.
	SystemOneModel string
	// InteractionProfile is the effective proactive-participation profile:
	// the chat override, else the global default, else Non-Interactive.
	InteractionProfile InteractionProfile
	// DecisionInstructions is the effective decision-engine guidance: the
	// chat override, else the global default.
	DecisionInstructions string
	// ImageRecognitionEnabled is the effective image recognition switch: the
	// chat override, else the global default, and off while the selected
	// recognizer (Runtime.ImageRecognizer) is unavailable in this
	// deployment.
	ImageRecognitionEnabled bool
	// DescribeImagesBeforeDeciding is the effective switch for recognizing
	// images while preparing a proactive decision: the chat override, else
	// the global default. Whether the decision runs at all, and whether
	// recognition is enabled, are decided elsewhere.
	DescribeImagesBeforeDeciding bool
	// ScheduledTasksEnabled is the effective scheduled tasks switch: the chat
	// override, else the global default. Tasks of a chat where it is off are
	// kept but skipped, and the creation tool is hidden.
	ScheduledTasksEnabled bool
	// Runtime is the global operational settings snapshot of this
	// resolution; every chat sees the same values.
	Runtime RuntimeSettings
}

type Store interface {
	GetGlobalSettings(ctx context.Context) (GlobalSettings, error)
	SetGlobalField(ctx context.Context, field, value string, actorID int64) error
	// ApplySettingChanges writes validated changes of one scope atomically:
	// chatID == 0 is the global scope, otherwise that chat's overrides. Any
	// failure leaves every change unwritten.
	ApplySettingChanges(ctx context.Context, chatID int64, changes []StoredChange, actorID int64) error
	GetChatSettings(ctx context.Context, chatID int64) (ChatSettings, bool, error)
	SetChatField(ctx context.Context, chatID int64, field, value string, actorID int64) error
	ClearChatField(ctx context.Context, chatID int64, field string, actorID int64) error
	GetPromptTemplate(ctx context.Context, feature PromptFeature, chatID int64) (string, bool, error)
	SetPromptTemplate(ctx context.Context, feature PromptFeature, chatID int64, body string, actorID int64) error
	ClearPromptTemplate(ctx context.Context, feature PromptFeature, chatID int64) error
	UpsertChatCatalog(ctx context.Context, entry ChatCatalogEntry) error
	ListChats(ctx context.Context) ([]ChatCatalogEntry, error)
	GetAccessPolicy(ctx context.Context) (AccessPolicy, error)
	SetAccessPolicy(ctx context.Context, policy AccessPolicy, actorID int64) error
	AddWhitelistChat(ctx context.Context, chatID int64, actorID int64) error
	RemoveWhitelistChat(ctx context.Context, chatID int64) error
	ListWhitelistChats(ctx context.Context) ([]int64, error)
	ListWhitelistEntries(ctx context.Context) ([]WhitelistEntry, error)
	IsChatWhitelisted(ctx context.Context, chatID int64) (bool, error)
	// ListChatSettings returns every stored chat settings row, in chat ID
	// order. A row whose fields all inherit is still returned.
	ListChatSettings(ctx context.Context) ([]ChatSettings, error)
	// ListPromptTemplates returns every stored prompt row, global and
	// chat-scoped, ordered by scope, scope ID and feature.
	ListPromptTemplates(ctx context.Context) ([]PromptTemplate, error)
	// ReplaceConfiguration replaces the whole configuration in one
	// transaction: all-or-nothing, any failure leaves everything as it was.
	// It never touches the chat catalog or any non-configuration data.
	ReplaceConfiguration(ctx context.Context, replacement ConfigurationReplacement, actorID int64) error
}

// ProfileStore is the persistence of the custom interaction profile catalog
// (#163). The SQLite store implements it next to Store; the service reaches it
// through the Store it was built with.
type ProfileStore interface {
	// ListCustomProfiles returns every custom interaction profile, ordered by
	// name (case-insensitively).
	ListCustomProfiles(ctx context.Context) ([]CustomProfile, error)
	// GetCustomProfile returns one custom profile; found is false for an
	// unknown ID.
	GetCustomProfile(ctx context.Context, id InteractionProfile) (CustomProfile, bool, error)
	// InsertCustomProfile stores a new profile at revision 1 and returns
	// ErrProfileNameTaken when another profile has the name.
	InsertCustomProfile(ctx context.Context, profile CustomProfile) error
	// UpdateCustomProfile replaces the editable content of a profile and
	// increments its revision, provided the stored revision still equals
	// expectedRevision: ErrProfileStale otherwise, ErrProfileNotFound for an
	// unknown ID, ErrProfileNameTaken when another profile has the name.
	UpdateCustomProfile(ctx context.Context, profile CustomProfile, expectedRevision int64) error
	// DeleteCustomProfile removes a profile; ErrProfileNotFound for an unknown
	// ID. It does not check references: the service does, under its lock.
	DeleteCustomProfile(ctx context.Context, id InteractionProfile) error
	// ProfileReferences reports whether the global default profile and which
	// chat overrides are the profile.
	ProfileReferences(ctx context.Context, id InteractionProfile) (global bool, chatIDs []int64, err error)
}
