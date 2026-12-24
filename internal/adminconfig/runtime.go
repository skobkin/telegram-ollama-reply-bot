package adminconfig

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Option values of the runtime settings. adminconfig stays free of other
// internal imports, so the names are declared here; the packages that use
// them map the names onto their own implementations.
const (
	RecognizerOpenAICompat = "openai_compat"
	RecognizerMiniMaxVLM   = "minimax_vlm"

	SearchProviderTavily = "tavily"
	SearchProviderKagi   = "kagi"

	ExtractorReadability  = "readability"
	ExtractorTrafilatura  = "trafilatura"
	ExtractorDomDistiller = "domdistiller"

	LogLevelDebug = "debug"
	LogLevelInfo  = "info"
	LogLevelWarn  = "warn"
	LogLevelError = "error"

	// DefaultFetchUserAgent is a desktop-browser-like User-Agent: it avoids
	// the outright blocks and cloaked responses some sites serve to
	// non-browser agents.
	DefaultFetchUserAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
)

// RuntimeSettings are the global operational settings that administrators
// tune from the admin menu: limits, timeouts, cooldowns and backend choices.
// They are resolved once per operation together with the rest of the
// settings, so a change never affects a request already running.
type RuntimeSettings struct {
	ToolLoopMaxIterations    int
	StickerProactiveCooldown time.Duration

	ProcessingTimeout       time.Duration
	HistoryWindow           int
	HistorySummaryThreshold int

	DecisionHistoryLimit     int
	DecisionTimeout          time.Duration
	DecisionInputBudgetBytes int64

	AutoSummaryMinTextLength int
	AutoSummaryURLCooldown   time.Duration
	AutoSummaryMaxLinks      int

	ImageRecognizer              string
	ImageGenerationCooldown      time.Duration
	ImageGenerationTimeout       time.Duration
	ImageGenerationMaxConcurrent int

	SearchProviders   []string
	ContentExtractors []string
	FetchTimeout      time.Duration
	FetchMaxBodyBytes int64
	FetchMaxRedirects int
	FetchUserAgent    string

	// ScheduledTasksMaxPerChat caps the active scheduled tasks of one chat.
	ScheduledTasksMaxPerChat int
	// ScheduledTasksPauseAfterFailures pauses a task after this many failed
	// runs in a row; 0 never pauses.
	ScheduledTasksPauseAfterFailures int
	// ScheduledTaskTimeout bounds one scheduled run; 0 uses ProcessingTimeout.
	ScheduledTaskTimeout time.Duration

	LogLevel string

	AuditRetentionDays int
}

// ImageGenerationTurnReserve is the time an image turn needs beyond the
// generation itself: the model call that picks the tool and the one that
// writes the reply afterwards. It sizes the deadline warning only; the tool
// enforces its own, tighter bounds per call.
const ImageGenerationTurnReserve = 30 * time.Second

// ImageGenerationDeadlineShortfall reports whether the processing timeout
// is shorter than a full image generation plus the model calls around it,
// and the recommended minimum. The tool refuses to start a generation that
// cannot finish in the turn, so a short timeout declines image requests.
func (s RuntimeSettings) ImageGenerationDeadlineShortfall() (time.Duration, bool) {
	recommended := s.ImageGenerationTimeout + ImageGenerationTurnReserve

	return recommended, s.ProcessingTimeout < recommended
}

// DefaultRuntimeSettings returns the values a fresh installation starts with.
// They equal the environment defaults the settings replaced, except the new
// decision history limit.
func DefaultRuntimeSettings() RuntimeSettings {
	settings := RuntimeSettings{}
	for _, field := range runtimeFields {
		if err := field.set(&settings, field.spec.Default); err != nil {
			panic(fmt.Sprintf("runtime field %s: invalid default %q: %v", field.spec.Name, field.spec.Default, err))
		}
	}

	return settings
}

// Equal reports whether two snapshots hold the same values.
func (s RuntimeSettings) Equal(other RuntimeSettings) bool {
	for _, field := range runtimeFields {
		if field.get(&s) != field.get(&other) {
			return false
		}
	}

	return true
}

// FieldValue returns the canonical value of a runtime field by its storage
// name; false for names that are not runtime fields.
func (s RuntimeSettings) FieldValue(name string) (string, bool) {
	field, ok := runtimeFieldByName(name)
	if !ok {
		return "", false
	}

	return field.get(&s), true
}

// SetFieldValue validates a value of a runtime field and stores it.
func (s *RuntimeSettings) SetFieldValue(name, value string) error {
	field, ok := runtimeFieldByName(name)
	if !ok {
		return fmt.Errorf("unknown runtime field %q", name)
	}
	canonical, err := field.spec.ParseAndValidate(value)
	if err != nil {
		return err
	}

	return field.set(s, canonical)
}

// RuntimeFieldSpecs describes the runtime fields, in menu order.
func RuntimeFieldSpecs() []FieldSpec {
	specs := make([]FieldSpec, 0, len(runtimeFields))
	for _, field := range runtimeFields {
		specs = append(specs, field.spec)
	}

	return specs
}

// RuntimeFieldSpec returns the spec of one runtime field.
func RuntimeFieldSpec(name string) (FieldSpec, bool) {
	field, ok := runtimeFieldByName(name)

	return field.spec, ok
}

// IsRuntimeField reports whether name is a runtime field.
func IsRuntimeField(name string) bool {
	_, ok := runtimeFieldByName(name)

	return ok
}

// runtimeField binds a spec to its typed member of RuntimeSettings. Setters
// receive canonical values only.
type runtimeField struct {
	spec FieldSpec
	get  func(*RuntimeSettings) string
	set  func(*RuntimeSettings, string) error
}

func runtimeFieldByName(name string) (runtimeField, bool) {
	index := slices.IndexFunc(runtimeFields, func(f runtimeField) bool { return f.spec.Name == name })
	if index < 0 {
		return runtimeField{}, false
	}

	return runtimeFields[index], true
}

func intField(spec FieldSpec, member func(*RuntimeSettings) *int) runtimeField {
	spec.Kind = KindInt

	return runtimeField{
		spec: spec,
		get:  func(s *RuntimeSettings) string { return strconv.Itoa(*member(s)) },
		set: func(s *RuntimeSettings, value string) error {
			parsed, err := strconv.Atoi(value)
			*member(s) = parsed

			return err
		},
	}
}

func byteSizeField(spec FieldSpec, member func(*RuntimeSettings) *int64) runtimeField {
	spec.Kind = KindByteSize

	return runtimeField{
		spec: spec,
		get:  func(s *RuntimeSettings) string { return strconv.FormatInt(*member(s), 10) },
		set: func(s *RuntimeSettings, value string) error {
			parsed, err := strconv.ParseInt(value, 10, 64)
			*member(s) = parsed

			return err
		},
	}
}

func durationField(spec FieldSpec, member func(*RuntimeSettings) *time.Duration) runtimeField {
	spec.Kind = KindDuration

	return runtimeField{
		spec: spec,
		get:  func(s *RuntimeSettings) string { return FormatDuration(*member(s)) },
		set: func(s *RuntimeSettings, value string) error {
			parsed, err := time.ParseDuration(value)
			*member(s) = parsed

			return err
		},
	}
}

func textField(spec FieldSpec, member func(*RuntimeSettings) *string) runtimeField {
	return runtimeField{
		spec: spec,
		get:  func(s *RuntimeSettings) string { return *member(s) },
		set: func(s *RuntimeSettings, value string) error {
			*member(s) = value

			return nil
		},
	}
}

func listField(spec FieldSpec, member func(*RuntimeSettings) *[]string) runtimeField {
	spec.Kind = KindList

	return runtimeField{
		spec: spec,
		get:  func(s *RuntimeSettings) string { return strings.Join(*member(s), ",") },
		set: func(s *RuntimeSettings, value string) error {
			var entries []string
			if value != "" {
				entries = strings.Split(value, ",")
			}
			*member(s) = entries

			return nil
		},
	}
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

// MaxScheduledTaskTimeout is the largest value of the scheduled_task_timeout
// setting. The scheduler derives its run backstop from it.
const MaxScheduledTaskTimeout = 30 * time.Minute

// RecognizerEnumOptions lists the image recognizers.
func RecognizerEnumOptions() []EnumOption {
	return []EnumOption{
		{Value: RecognizerOpenAICompat, Label: "OpenAI-compatible"},
		{Value: RecognizerMiniMaxVLM, Label: "MiniMax VLM"},
	}
}

// SearchProviderEnumOptions lists the web search providers.
func SearchProviderEnumOptions() []EnumOption {
	return []EnumOption{
		{Value: SearchProviderTavily, Label: "Tavily"},
		{Value: SearchProviderKagi, Label: "Kagi"},
	}
}

// ExtractorEnumOptions lists the article extraction backends.
func ExtractorEnumOptions() []EnumOption {
	return []EnumOption{
		{Value: ExtractorReadability, Label: "Readability"},
		{Value: ExtractorTrafilatura, Label: "Trafilatura"},
		{Value: ExtractorDomDistiller, Label: "DOM Distiller"},
	}
}

// LogLevelEnumOptions lists the log levels.
func LogLevelEnumOptions() []EnumOption {
	return []EnumOption{
		{Value: LogLevelDebug, Label: "Debug"},
		{Value: LogLevelInfo, Label: "Info"},
		{Value: LogLevelWarn, Label: "Warning"},
		{Value: LogLevelError, Label: "Error"},
	}
}

// runtimeFields is the single table of runtime settings: spec (label, help,
// bounds, default, presets) and typed accessors. Defaults equal the former
// environment defaults; changing one changes fresh installations only.
var runtimeFields = []runtimeField{
	intField(FieldSpec{
		Name: "tool_loop_max_iterations", Label: "Tool-call rounds",
		Help: "How many rounds of tool calls the model may make while answering one message. More rounds allow longer research but cost more time and tokens.",
		Min:  1, Max: 20, Default: "6", Presets: []string{"3", "6", "10"},
	}, func(s *RuntimeSettings) *int { return &s.ToolLoopMaxIterations }),
	durationField(FieldSpec{
		Name: "sticker_proactive_cooldown", Label: "Sticker cooldown",
		Help: "Minimum time between stickers the bot sends on its own initiative in one chat. Stickers someone asked for are never delayed.",
		Min:  0, Max: ms(time.Hour), ZeroLabel: "Off", Default: "30s", Presets: []string{"0s", "30s", "2m"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.StickerProactiveCooldown }),

	durationField(FieldSpec{
		Name: "processing_timeout", Label: "Processing timeout",
		Help: "The longest the bot works on one message, including model calls and tools, before it gives up and says so. A proactive reaction or reply gets this long from its own start, after the decision; image recognition before the decision (see Describe images before deciding) is bounded by it too, once per message. For a message addressed to the bot, the images of the message and of the one it replies to are described first, and each download and each recognition gets this long on its own; raise it for a slow vision model.",
		Min:  ms(10 * time.Second), Max: ms(15 * time.Minute), Default: "30s", Presets: []string{"30s", "1m", "1m30s", "3m"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.ProcessingTimeout }),
	intField(FieldSpec{
		Name: "history_window", Label: "History window", Unit: "messages",
		Help: "How many recent messages the model sees word for word. Older messages are folded into a summary. 0 sends the whole stored history and never summarizes; with the history daemon a very long chat can then become unreadable.",
		Min:  0, Max: 200, Default: "15", Presets: []string{"10", "15", "30"},
	}, func(s *RuntimeSettings) *int { return &s.HistoryWindow }),
	intField(FieldSpec{
		Name: "history_summary_threshold", Label: "Summarize after", Unit: "messages",
		Help: "How many messages may pile up beyond the history window before they are folded into the summary. Larger values summarize less often.",
		Min:  1, Max: 100, Default: "5", Presets: []string{"3", "5", "10"},
	}, func(s *RuntimeSettings) *int { return &s.HistorySummaryThreshold }),

	intField(FieldSpec{
		Name: "decision_history_limit", Label: "Decision history", Unit: "messages",
		Help: "How many recent messages the decision model sees when it decides whether the bot joins a conversation. Long histories can make the decision backend fail.",
		Min:  1, Max: 100, Default: "10", Presets: []string{"5", "10", "20"},
	}, func(s *RuntimeSettings) *int { return &s.DecisionHistoryLimit }),
	durationField(FieldSpec{
		Name: "decision_timeout", Label: "Decision timeout",
		Help: "The longest the decision itself may take, apart from image recognition. Slow CPU-only decision backends need more. It is not part of the processing timeout: the reply or reaction that follows a decision starts its own. Messages of one chat are handled one at a time, so a slow decision delays the next message's decision.",
		Min:  ms(5 * time.Second), Max: ms(5 * time.Minute), Default: "1m", Presets: []string{"30s", "1m", "2m"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.DecisionTimeout }),
	byteSizeField(FieldSpec{
		Name: "decision_input_budget_bytes", Label: "Decision request size",
		Help: "Upper bound for one proactive decision request (history, persona and questions). Older history is dropped to fit. The decision tools keep their own smaller budget.",
		Min:  8 * kib, Max: mib, Default: "98304", Presets: []string{"65536", "98304", "262144"},
	}, func(s *RuntimeSettings) *int64 { return &s.DecisionInputBudgetBytes }),

	intField(FieldSpec{
		Name: "auto_summary_min_text_length", Label: "Minimum article length", Unit: "characters",
		Help: "Linked pages with less text than this are not summarized automatically.",
		Min:  100, Max: 100000, Default: "2000", Presets: []string{"1000", "2000", "5000"},
	}, func(s *RuntimeSettings) *int { return &s.AutoSummaryMinTextLength }),
	durationField(FieldSpec{
		Name: "auto_summary_url_cooldown", Label: "Repost cooldown",
		Help: "After a link is summarized (or skipped) in a chat, reposts of the same link are ignored for this long. Resets when the bot restarts.",
		Min:  ms(time.Minute), Max: ms(720 * time.Hour), Default: "12h", Presets: []string{"1h", "12h", "24h"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.AutoSummaryURLCooldown }),
	intField(FieldSpec{
		Name: "auto_summary_max_links", Label: "Links per message",
		Help: "At most this many different links of one message are summarized automatically.",
		Min:  1, Max: 10, Default: "3", Presets: []string{"1", "3", "5"},
	}, func(s *RuntimeSettings) *int { return &s.AutoSummaryMaxLinks }),

	textField(FieldSpec{
		Name: "image_recognizer", Label: "Image recognizer", Kind: KindEnum, Enum: RecognizerEnumOptions(),
		Help:    "Which service describes images. Its address and key are part of the server configuration.",
		Default: RecognizerOpenAICompat,
	}, func(s *RuntimeSettings) *string { return &s.ImageRecognizer }),
	durationField(FieldSpec{
		Name: "image_generation_cooldown", Label: "Generation cooldown",
		Help: "Minimum time between image generations in one chat. Image generation is billed per image.",
		Min:  0, Max: ms(24 * time.Hour), ZeroLabel: "Off", Default: "1m", Presets: []string{"0s", "1m", "5m"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.ImageGenerationCooldown }),
	durationField(FieldSpec{
		Name: "image_generation_timeout", Label: "Generation timeout",
		Help: "The longest one image generation may take. The processing timeout still applies to the whole reply.",
		Min:  ms(10 * time.Second), Max: ms(5 * time.Minute), Default: "1m", Presets: []string{"1m", "2m"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.ImageGenerationTimeout }),
	intField(FieldSpec{
		Name: "image_generation_max_concurrent", Label: "Parallel generations",
		Help: "How many images may be generated at the same time across all chats. Further requests are refused until one finishes.",
		Min:  1, Max: 16, Default: "2", Presets: []string{"1", "2", "4"},
	}, func(s *RuntimeSettings) *int { return &s.ImageGenerationMaxConcurrent }),

	listField(FieldSpec{
		Name: "search_providers", Label: "Search providers", Enum: SearchProviderEnumOptions(),
		Help:    "Web search providers in the order they are tried; the next one is used when one fails. Only providers with an API key in the server configuration can be used. An empty list turns web search off.",
		Default: "",
	}, func(s *RuntimeSettings) *[]string { return &s.SearchProviders }),
	listField(FieldSpec{
		Name: "content_extractors", Label: "Extractors", Enum: ExtractorEnumOptions(), MinItems: 1,
		Help:    "Which article extractors read fetched pages, and their preferred order. Built-in checks may still pick another one of these for a particular page.",
		Default: "readability,trafilatura,domdistiller",
	}, func(s *RuntimeSettings) *[]string { return &s.ContentExtractors }),
	durationField(FieldSpec{
		Name: "fetch_timeout", Label: "Fetch timeout",
		Help: "The longest one page download may take, from connecting to the last byte.",
		Min:  ms(time.Second), Max: ms(2 * time.Minute), Default: "10s", Presets: []string{"5s", "10s", "30s"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.FetchTimeout }),
	byteSizeField(FieldSpec{
		Name: "fetch_max_body_bytes", Label: "Fetch size limit",
		Help: "Pages larger than this are rejected: the fetch fails instead of returning a part of the page.",
		Min:  64 * kib, Max: 32 * mib, Default: "2097152", Presets: []string{"1048576", "2097152", "8388608"},
	}, func(s *RuntimeSettings) *int64 { return &s.FetchMaxBodyBytes }),
	intField(FieldSpec{
		Name: "fetch_max_redirects", Label: "Fetch redirects",
		Help: "How many redirects one page download may follow before it fails.",
		Min:  1, Max: 20, Default: "5", Presets: []string{"3", "5", "10"},
	}, func(s *RuntimeSettings) *int { return &s.FetchMaxRedirects }),
	textField(FieldSpec{
		Name: "fetch_user_agent", Label: "Fetch user agent", Kind: KindString, MaxLen: 512, ASCIIOnly: true,
		Help:    "The browser name sent with page downloads. A desktop browser name avoids blocks on some sites.",
		Default: DefaultFetchUserAgent,
	}, func(s *RuntimeSettings) *string { return &s.FetchUserAgent }),

	intField(FieldSpec{
		Name: "scheduled_tasks_max_per_chat", Label: "Tasks per chat",
		Help: "How many scheduled tasks one chat may have. Paused tasks count; failed and finished ones do not. Tasks that already exist stay when the limit is lowered.",
		Min:  1, Max: 50, Default: "5", Presets: []string{"3", "5", "10"},
	}, func(s *RuntimeSettings) *int { return &s.ScheduledTasksMaxPerChat }),
	intField(FieldSpec{
		Name: "scheduled_tasks_pause_after_failures", Label: "Pause after failures", Unit: "failed runs",
		Help: "A scheduled task that fails this many times in a row is paused until someone retries it successfully or resumes it. 0 never pauses a task.",
		Min:  0, Max: 100, Default: "3", Presets: []string{"0", "3", "5"},
	}, func(s *RuntimeSettings) *int { return &s.ScheduledTasksPauseAfterFailures }),
	durationField(FieldSpec{
		Name: "scheduled_task_timeout", Label: "Scheduled task timeout",
		Help: "The longest one scheduled task run may take, including model calls and tools, before it is reported as failed. 0 uses the processing timeout.",
		Min:  0, Max: ms(MaxScheduledTaskTimeout), ZeroLabel: "Same as processing timeout", Default: "0s", Presets: []string{"0s", "1m", "5m", "15m"},
	}, func(s *RuntimeSettings) *time.Duration { return &s.ScheduledTaskTimeout }),

	textField(FieldSpec{
		Name: "log_level", Label: "Log level", Kind: KindEnum, Enum: LogLevelEnumOptions(),
		Help:    "How much the bot writes to its log. Debug may include private details from chats; turn it off when you are done.",
		Default: LogLevelInfo,
	}, func(s *RuntimeSettings) *string { return &s.LogLevel }),

	intField(FieldSpec{
		Name: "audit_retention_days", Label: "Audit log retention", Unit: "days",
		Help: "How long the record of administrative changes is kept. Older records are deleted once a day. 0 keeps them forever.",
		Min:  0, Max: 3650, Default: "180", Presets: []string{"30", "90", "180", "365", "0"},
	}, func(s *RuntimeSettings) *int { return &s.AuditRetentionDays }),
}
