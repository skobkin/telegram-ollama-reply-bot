package tooluse

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/state"
)

type InvocationPolicy string

const (
	InvocationPolicyExplicitRequestOnly InvocationPolicy = "explicit_request_only"
	InvocationPolicyDiscretionary       InvocationPolicy = "discretionary"
	// InvocationPolicyDiscretionaryPaid marks a tool whose calls are billed.
	// The model sees it exactly like a discretionary one (see buildToolPolicy).
	InvocationPolicyDiscretionaryPaid InvocationPolicy = "discretionary_paid"
)

// Names of the tools the tool policy gives specific guidance about.
const (
	searchWebToolName       = "search_web"
	fetchURLContentToolName = "fetch_url_content"
	listRecentLinksToolName = "list_recent_links"
)

// Visibility classifies a tool for display purposes only (live previews and
// the final tool-history block). It never affects tool availability,
// permissions, LLM tool selection, or execution behavior.
type Visibility string

const (
	// VisibilityStandard marks ordinary user-facing tools.
	VisibilityStandard Visibility = "standard"
	// VisibilityInternal marks context-management scaffolding the model uses
	// to assemble its own context; previews show it only in all_tools mode.
	VisibilityInternal Visibility = "internal"
)

const (
	defaultToolResultCharBudget = 1800

	fetchURLContentResultCharBudget = 3500
	// Ten items at the summary cap (300 runes) take about 5000 characters.
	readFeedResultCharBudget       = 6000
	findFeedsResultCharBudget      = 3000
	searchHistoryResultCharBudget  = 6000
	messageThreadResultCharBudget  = 2600
	sendPollResultCharBudget       = 1200
	sendQuizResultCharBudget       = 1200
	sendDiceResultCharBudget       = 800
	reminderResultCharBudget       = 1400
	currentTimeResultCharBudget    = 600
	recentLinksResultCharBudget    = 1600
	datetimeMathResultCharBudget   = 1200
	datetimeFormatResultCharBudget = 700
	listImagesResultCharBudget     = 1600
	analyzeImageResultCharBudget   = 2600
	setReactionResultCharBudget    = 600
	calculateResultCharBudget      = 600
	convertUnitsResultCharBudget   = 700
	randomChoiceResultCharBudget   = 3000
	messageContextResultCharBudget = 5000
	generateChartResultCharBudget  = 800
	generateImageResultCharBudget  = 900
	listStickersResultCharBudget   = 2400
	sendStickerResultCharBudget    = 1200
)

// ToolResult is the value a Handler returns to the runtime. It is exported
// as a type alias so packages outside `tooluse` (notably the MCP adapter in
// `internal/mcp`) can write handler closures that satisfy the Handler type.
type ToolResult = toolResult

type Handler func(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error)

type Definition struct {
	Name             string
	Description      string
	Parameters       json.RawMessage
	InvocationPolicy InvocationPolicy
	ResultCharBudget int
	SideEffecting    bool
	// ScheduleChanging marks a tool that creates, changes or removes scheduled
	// items (reminders and scheduled tasks). A scheduled task run must not
	// have them (see ScheduleChangingToolNames).
	ScheduleChanging bool
	Handler          Handler
	// Resolve is a local, side-effect-free presentation/availability check.
	// It runs before advertisement and again before dispatch. Parameters are
	// copied before calling it, so a resolver cannot mutate the registry.
	Resolve func(CallContext, Presentation) (Presentation, bool)
	// Visibility is display metadata; an empty value resolves to
	// VisibilityStandard (see EffectiveVisibility).
	Visibility Visibility
}

type Presentation struct {
	Description string
	Parameters  json.RawMessage
}

// EffectiveVisibility resolves the display classification, defaulting to
// standard for tools registered without explicit metadata.
func (d Definition) EffectiveVisibility() Visibility {
	if d.Visibility == "" {
		return VisibilityStandard
	}

	return d.Visibility
}

// runState holds one run's mutable tool-invocation state. It is created per
// ReplyWithTools call and shared by that run's tool calls; handlers receive
// it through CallContext and must treat a nil value as "state unavailable".
type runState struct {
	advertised         map[string]Definition
	reactionCandidates []string
	// Only the runtime's sequential calls mutate this state. Cross-run sends
	// are coordinated separately by reactionLimiter.
	reactionAttempts  int
	reactionSucceeded bool
	reactionBlocked   string
	reactionRejected  map[string]bool
	// systemOneModel is the run's effective System One decision model from
	// the operation snapshot ("" = decision tools unavailable). Decision
	// tool handlers read it instead of resolving settings themselves.
	systemOneModel string
	// webSearchEnabled is the run's web search permission from the operation
	// snapshot. Pinned for the whole run: a settings change mid-run only
	// affects runs that start later.
	webSearchEnabled bool
	// urlFetchPolicy is the run's URL fetch policy from the operation
	// snapshot, pinned like webSearchEnabled. Read it through
	// CallContext.urlFetchPolicy.
	urlFetchPolicy adminconfig.URLFetchPolicy
	// imageGenerationEnabled and imageGenerationModel are the run's image
	// generation permission and model from the operation snapshot, pinned
	// like webSearchEnabled ("" model = generate_image unavailable).
	// imageGenerationAttempted is set once a generation is dispatched, so a
	// failed attempt also uses up the turn's single billed request. Only the
	// runtime's sequential calls mutate it.
	imageGenerationEnabled   bool
	imageGenerationModel     string
	imageGenerationAttempted bool
	// imageRecognitionEnabled is the run's effective image recognition
	// switch from the operation snapshot; it gates the image tools.
	imageRecognitionEnabled bool
	// scheduledTasksEnabled is the chat's scheduled tasks switch from the
	// operation snapshot; it gates add_scheduled_task.
	scheduledTasksEnabled bool
	// proactive mirrors ChatRequest.Proactive for this run.
	proactive bool
	// scheduled mirrors ChatRequest.Scheduled for this run.
	scheduled bool
	// stickerAttempted is set immediately before a sticker send is
	// dispatched, so a failed or ambiguous attempt also uses up the turn's
	// single sticker send. stickerMisses counts calls that named no single
	// sticker; they never consume the attempt but are bounded, and the first
	// refusal for that bound sets stickerLookupRefused, which hides the tool.
	// Only the runtime's sequential calls mutate them.
	stickerAttempted     bool
	stickerMisses        int
	stickerLookupRefused bool
	// runtime is the run's runtime settings snapshot (tool rounds, sticker
	// cooldown, …), pinned like webSearchEnabled.
	runtime adminconfig.RuntimeSettings
}

type CallContext struct {
	Scope     state.ConversationScope
	RequestID string
	Requester state.Message
	Logger    logger
	// RunID is the effective execution run ID (generated when the caller
	// omitted it). It is the correlation ID for events about this run, and
	// deliberately not the logging RequestID.
	RunID string
	// RequesterMediaGroupID is non-empty when the triggering message belongs
	// to a Telegram media group (album); see ChatRequest.
	RequesterMediaGroupID string
	// run is the per-run state shared by this run's tool calls. Nil only in
	// direct handler tests that bypass the runtime.
	run *runState
}

type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

type toolResult struct {
	Status          string         `json:"status"`
	Summary         string         `json:"summary,omitempty"`
	Error           *ToolError     `json:"error,omitempty"`
	Data            any            `json:"data,omitempty"`
	Truncated       bool           `json:"truncated,omitempty"`
	Reductions      map[string]int `json:"reductions,omitempty"`
	ExecutionStatus string         `json:"execution_status,omitempty"`
	// endTurn is runtime control flow, never a model-facing result field.
	// Only a successful say_nothing handler sets it.
	endTurn bool
}

type Registry struct {
	definitions map[string]Definition
	defaults    []string
}

func newRegistry(runtime *Runtime) *Registry {
	definitions := []Definition{
		{
			Name:             "say_nothing",
			Description:      "End the current turn without sending additional text. Previously completed tool actions remain unaffected.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityInternal,
			Handler:          sayNothingHandler,
		},
		{
			Name:             "get_current_time",
			Description:      "Read a fresh current server timestamp, UTC time, timezone and UTC offset. Conversation metadata also contains the time the current turn started.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: currentTimeResultCharBudget,
			Handler:          currentTimeHandler,
		},
		{
			Name:             "calculate",
			Description:      "Evaluate an arithmetic expression instead of computing in your head (float64 arithmetic, not arbitrary precision). Supports + - * / ^ (or **), parentheses, constants pi and e, and functions sqrt cbrt abs exp ln log10 log2 sin cos tan asin acos atan sinh cosh tanh floor ceil round trunc (one argument), atan2 hypot pow mod (two), min max (two to four). Trigonometry uses radians. ^ is right-associative and binds tighter than unary minus: 2^3^2 = 512, -2^2 = -4. / is real division. Arithmetic is float64.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"expression":{"type":"string","minLength":1,"maxLength":256,"description":"Arithmetic expression, e.g. sqrt(2) * (3 + 4)^2."}},"required":["expression"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: calculateResultCharBudget,
			Handler:          calculateHandler,
		},
		{
			Name:             "convert_units",
			Description:      convertUnitsDescription(),
			Parameters:       json.RawMessage(`{"type":"object","properties":{"value":{"type":"number","description":"Number to convert."},"from":{"type":"string","minLength":1,"maxLength":32,"description":"Source unit id, e.g. km."},"to":{"type":"string","minLength":1,"maxLength":32,"description":"Target unit id, e.g. mi."}},"required":["value","from","to"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: convertUnitsResultCharBudget,
			Handler:          convertUnitsHandler,
		},
		{
			Name:             "random_choice",
			Description:      "Pick one or more random items from a list, without replacement, using a pseudorandom generator (not suitable for security purposes). Use it for any random pick instead of simulating randomness yourself (use send_dice only for an animated dice roll). Returns the selected items with their zero-based positions in the supplied list.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"string","minLength":1,"maxLength":100},"minItems":1,"maxItems":50,"description":"Options to choose from. Duplicate texts are treated as separate options."},"count":{"type":"integer","minimum":1,"maximum":10,"description":"How many distinct options to pick. Defaults to 1; must not exceed the number of items."}},"required":["items"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: randomChoiceResultCharBudget,
			Handler:          runtime.randomChoice,
		},
		{
			Name:             "set_reaction",
			Description:      setReactionDescription(false),
			Parameters:       setReactionParameters(),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: setReactionResultCharBudget,
			SideEffecting:    true,
			Handler:          runtime.setReaction,
			Resolve:          runtime.reactionPresentation,
		},
		{
			Name:             listRecentLinksToolName,
			Description:      "List recent HTTP or HTTPS links mentioned in the current chat/topic history so you can identify the right URL before fetching content.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":10,"description":"Maximum number of unique links to return."}},"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: recentLinksResultCharBudget,
			Handler:          runtime.listRecentLinks,
		},
		{
			Name: "datetime_math",
			Description: "Calculate dates from RFC3339 timestamps. diff computes right minus left; shift applies calendar years/months/days before duration hours/minutes/seconds; weekday uses the timestamp offset; convert_timezone preserves the instant.\n" +
				"Fields per operation, with examples:\n" +
				`diff needs left and right: {"operation":"diff","left":"2026-01-01T10:00:00Z","right":"2026-01-02T10:00:00Z"}` + "\n" +
				`shift needs timestamp and at least one of years, months, days, hours, minutes, seconds: {"operation":"shift","timestamp":"2026-01-01T10:00:00Z","hours":2}` + "\n" +
				`weekday needs timestamp: {"operation":"weekday","timestamp":"2026-01-01T10:00:00Z"}` + "\n" +
				`convert_timezone needs timestamp and target_timezone: {"operation":"convert_timezone","timestamp":"2026-01-01T10:00:00Z","target_timezone":"Europe/Oslo"}`,
			Parameters:       json.RawMessage(`{"type":"object","properties":{"operation":{"type":"string","enum":["diff","shift","weekday","convert_timezone"],"description":"diff: left/right; shift: timestamp plus at least one delta; weekday: timestamp; convert_timezone: timestamp and target_timezone."},"timestamp":{"type":"string","description":"RFC3339 timestamp used by shift, weekday, and convert_timezone."},"left":{"type":"string","description":"Left RFC3339 timestamp used by diff."},"right":{"type":"string","description":"Right RFC3339 timestamp used by diff."},"target_timezone":{"type":"string","description":"Target IANA timezone name used by convert_timezone."},"years":{"type":"integer","description":"Signed calendar year delta used by shift."},"months":{"type":"integer","description":"Signed calendar month delta used by shift."},"days":{"type":"integer","description":"Signed calendar day delta used by shift."},"hours":{"type":"integer","description":"Signed hour delta used by shift."},"minutes":{"type":"integer","description":"Signed minute delta used by shift."},"seconds":{"type":"integer","description":"Signed second delta used by shift."}},"required":["operation"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: datetimeMathResultCharBudget,
			Handler:          datetimeMathHandler,
		},
		{
			Name:             "datetime_format",
			Description:      "Format an RFC3339 timestamp using a named style, optionally converting to an IANA timezone first. Formatting is English-only; locale is accepted as a reserved hint and does not change output.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"timestamp":{"type":"string","description":"RFC3339 timestamp to format."},"style":{"type":"string","enum":["short","long","date_only","time_only","weekday_date"],"description":"Stable output style."},"target_timezone":{"type":"string","description":"Optional IANA timezone to convert into before formatting."},"locale":{"type":"string","description":"Optional future-safe locale hint. Currently English-only formatting is used."}},"required":["timestamp","style"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: datetimeFormatResultCharBudget,
			Handler:          datetimeFormatHandler,
		},
		{
			Name:             fetchURLContentToolName,
			Description:      "Open an HTTP or HTTPS URL and read its title and main text. Use it for links shared in the chat whenever they matter to the conversation (to join a discussion, answer a question about a link, or satisfy your curiosity) and to read search results when their excerpts are not enough. Do not guess what a page says from its URL.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"url":{"type":"string","description":"HTTP or HTTPS URL to fetch"}},"required":["url"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: fetchURLContentResultCharBudget,
			Handler:          runtime.fetchURLContent,
			Resolve:          fetchURLPresentation,
		},
		{
			Name:             "search_history",
			Description:      "Search retained in-memory history for the current chat/topic for evidence snippets that help answer recall questions. Provide a short list of content-word keywords and choose match_mode='all' for narrow recall or 'any' for broader discovery.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"keywords":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":8,"description":"Short list of search keywords or short phrases. Words are normalized and matched token-by-token."},"match_mode":{"type":"string","enum":["all","any"],"description":"Whether all keywords must match or any keyword is enough."},"limit":{"type":"integer","minimum":1,"maximum":20,"description":"Maximum number of snippets to return."}},"required":["keywords"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: searchHistoryResultCharBudget,
			Handler:          runtime.searchHistory,
		},
		{
			Name:             "get_message_thread_context",
			Description:      "Return a compact reply-thread view around the current message, including the linear reply chain and a few direct side replies still available in memory for the current chat/topic.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityInternal,
			ResultCharBudget: messageThreadResultCharBudget,
			Handler:          runtime.getMessageThreadContext,
		},
		{
			Name:             "get_message_context",
			Description:      "Return a retained message by message_id together with up to 10 retained messages before and after it in the current chat/topic. before and after are ordered nearest first. Each message has id, author, time and reply_to_message_id. Only retained history is available: start_reached/end_reached mean the window includes the oldest/newest retained message, not that anything was discarded. Get message IDs from search_history or get_message_thread_context.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"message_id":{"type":"integer","minimum":1,"description":"Telegram message_id of the target message."},"before":{"type":"integer","minimum":0,"maximum":10,"description":"Retained messages to return before the target. Defaults to 3."},"after":{"type":"integer","minimum":0,"maximum":10,"description":"Retained messages to return after the target. Defaults to 3."}},"required":["message_id"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: messageContextResultCharBudget,
			Handler:          runtime.getMessageContext,
		},
		{
			Name:             "generate_chart",
			Description:      "Render a PNG chart from data you supply and send it to the current chat. Types: line, bar (vertical or horizontal, optionally stacked), pie (one series, up to 12 non-negative slices). Every series needs one number per category. Use when a chart or graph would clearly help. Limits: 50 categories, 8 series, 400 points, labels up to 32 characters. Long labels are shortened with an ellipsis in the image, and with many categories (over 20) the labels become small and rotated, so prefer at most 20.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"chart_type":{"type":"string","enum":["line","bar","pie"],"description":"Chart kind."},"title":{"type":"string","maxLength":60,"description":"Optional chart title."},"categories":{"type":"array","items":{"type":"string","minLength":1,"maxLength":32},"minItems":1,"maxItems":50,"description":"Category labels (x-axis for line and vertical bar, rows for horizontal bar, slice names for pie)."},"series":{"type":"array","minItems":1,"maxItems":8,"items":{"type":"object","properties":{"name":{"type":"string","minLength":1,"maxLength":32,"description":"Series name shown in the legend."},"values":{"type":"array","items":{"type":"number"},"description":"One finite number per category, in category order."}},"required":["name","values"],"additionalProperties":false},"description":"Data series. Pie takes exactly one."},"orientation":{"type":"string","enum":["vertical","horizontal"],"description":"Bar charts only. Defaults to vertical."},"stacked":{"type":"boolean","description":"Bar charts only: stack the series (values must be non-negative)."},"x_label":{"type":"string","maxLength":32,"description":"Optional category axis title."},"y_label":{"type":"string","maxLength":32,"description":"Optional value axis title."},"width":{"type":"integer","minimum":600,"maximum":1600,"description":"Image width in pixels. Defaults to 1000."},"height":{"type":"integer","minimum":360,"maximum":1200,"description":"Image height in pixels. Defaults to 600."}},"required":["chart_type","categories","series"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: generateChartResultCharBudget,
			SideEffecting:    true,
			Handler:          runtime.generateChart,
		},
		{
			Name:             "send_poll",
			Description:      "Send a regular Telegram poll in the current chat when the user explicitly asks to make a vote or poll.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"question":{"type":"string","description":"Poll question text"},"options":{"type":"array","items":{"type":"string"},"minItems":2,"maxItems":10,"description":"Poll answer options"},"allows_multiple_answers":{"type":"boolean","description":"Whether voters may choose more than one option"}},"required":["question","options"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyExplicitRequestOnly,
			Visibility:       VisibilityStandard,
			ResultCharBudget: sendPollResultCharBudget,
			SideEffecting:    true,
			Handler:          runtime.sendPoll,
		},
		{
			Name:             "send_quiz",
			Description:      "Send a Telegram quiz poll in the current chat when the user explicitly asks for a quiz, trivia, or guess-the-answer poll.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"question":{"type":"string","description":"Quiz question text"},"options":{"type":"array","items":{"type":"string"},"minItems":2,"maxItems":10,"description":"Quiz answer options"},"correct_option_index":{"type":"integer","minimum":0,"description":"0-based index of the correct answer option"},"explanation":{"type":"string","description":"Optional explanation shown after an incorrect answer"}},"required":["question","options","correct_option_index"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyExplicitRequestOnly,
			Visibility:       VisibilityStandard,
			ResultCharBudget: sendQuizResultCharBudget,
			SideEffecting:    true,
			Handler:          runtime.sendQuiz,
		},
		{
			Name:             "send_dice",
			Description:      "Send a Telegram dice-style animated emoji in the current chat when the user explicitly asks for a dice roll or a small random mini-game.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"emoji":{"type":"string","description":"Optional Telegram dice emoji: 🎲, 🎯, 🏀, ⚽, 🎳, or 🎰"}},"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyExplicitRequestOnly,
			Visibility:       VisibilityStandard,
			ResultCharBudget: sendDiceResultCharBudget,
			SideEffecting:    true,
			Handler:          runtime.sendDice,
		},
		{
			Name:             "list_chat_schedule",
			Description:      "List the scheduled items of the current chat, reminders and scheduled tasks, with their kind, state (active; paused, so not run until resumed; or failed, a one-shot task whose run failed and waits for a retry), schedule, last run and per-outcome counters (delivered, silent, failed, skipped). A task also carries its title and prompt. Use it for questions about reminders, scheduled tasks or the schedule.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: scheduleListResultCharBudget,
			Handler:          runtime.listChatSchedule,
		},
		{
			Name:             "add_schedule_item",
			Description:      "Create a reminder for the current chat when the user explicitly asks for one. Use get_current_time first when you need to anchor relative time, and ask the user if a calendar-based reminder lacks timezone context.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"Reminder text to deliver later"},"schedule_type":{"type":"string","enum":["one_shot","interval_days","interval_weeks","weekdays","monthly"],"description":"Reminder schedule type"},"run_at":{"type":"string","description":"RFC3339 timestamp with timezone offset for the first run. Required for one_shot and interval-based reminders."},"timezone":{"type":"string","description":"IANA timezone such as Europe/Moscow. Required for weekday and monthly reminders."},"interval_value":{"type":"integer","minimum":1,"description":"Positive interval count for interval_days and interval_weeks reminders."},"weekdays":{"type":"array","items":{"type":"string","enum":["monday","tuesday","wednesday","thursday","friday","saturday","sunday"]},"minItems":1,"description":"Weekdays used by the weekdays schedule type."},"day_of_month":{"type":"integer","minimum":1,"maximum":31,"description":"Day of month used by the monthly schedule type."},"time_of_day":{"type":"string","description":"24-hour local time in HH:MM format for weekday and monthly schedules."}},"required":["text","schedule_type"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyExplicitRequestOnly,
			Visibility:       VisibilityStandard,
			ResultCharBudget: reminderResultCharBudget,
			SideEffecting:    true,
			ScheduleChanging: true,
			Handler:          runtime.addScheduleItem,
			// A proactive turn is nobody's request; hide the tool there like
			// the other tools that act for a user.
			Resolve: scheduleItemPresentation,
		},
		{
			Name:             "remove_schedule_item",
			Description:      "Remove a scheduled item (a reminder or a scheduled task, whether active, paused or failed) from the current chat by its stable ID from list_chat_schedule when the user explicitly asks to cancel one.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"reminder_id":{"type":"string","description":"Stable reminder identifier returned by list_chat_schedule"}},"required":["reminder_id"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyExplicitRequestOnly,
			Visibility:       VisibilityStandard,
			ResultCharBudget: reminderResultCharBudget,
			SideEffecting:    true,
			ScheduleChanging: true,
			Handler:          runtime.removeScheduleItem,
			// Hidden on proactive turns like every schedule-changing tool.
			Resolve: scheduleItemPresentation,
		},
		{
			Name:             "update_schedule_item",
			Description:      "Change the text and/or the schedule of an existing reminder, or only the schedule of a scheduled task, in the current chat when the user explicitly asks to change, move, reschedule or reword one. Get the reminder ID from list_chat_schedule. To change the schedule pass the full new schedule including schedule_type (and the fields it needs, as for add_schedule_item); omit the schedule fields to keep the current schedule. Use get_current_time first when you need to anchor relative time.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"reminder_id":{"type":"string","description":"Stable reminder identifier returned by list_chat_schedule"},"text":{"type":"string","description":"New reminder text. Omit to keep the current text."},"schedule_type":{"type":"string","enum":["one_shot","interval_days","interval_weeks","weekdays","monthly"],"description":"New schedule type. Required whenever the schedule is changed; then pass the full new schedule."},"run_at":{"type":"string","description":"RFC3339 timestamp with timezone offset for the first run. Required for one_shot and interval-based schedules."},"timezone":{"type":"string","description":"IANA timezone such as Europe/Moscow. Required for weekday and monthly schedules."},"interval_value":{"type":"integer","minimum":1,"description":"Positive interval count for interval_days and interval_weeks schedules."},"weekdays":{"type":"array","items":{"type":"string","enum":["monday","tuesday","wednesday","thursday","friday","saturday","sunday"]},"minItems":1,"description":"Weekdays used by the weekdays schedule type."},"day_of_month":{"type":"integer","minimum":1,"maximum":31,"description":"Day of month used by the monthly schedule type."},"time_of_day":{"type":"string","description":"24-hour local time in HH:MM format for weekday and monthly schedules."}},"required":["reminder_id"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyExplicitRequestOnly,
			Visibility:       VisibilityStandard,
			ResultCharBudget: reminderResultCharBudget,
			SideEffecting:    true,
			ScheduleChanging: true,
			Handler:          runtime.updateScheduleItem,
			Resolve:          scheduleItemPresentation,
		},
		runtime.scheduledTaskDefinition(),
	}

	if runtime.searchSource != nil {
		definitions = append(definitions, Definition{
			Name:             searchWebToolName,
			Description:      "Search the public web for fresh results with titles, URLs, short excerpts and, when known, publication dates. Your own knowledge is dated and may be wrong about specifics: use this whenever a user asks to look up, find, google or check something, when the talk touches current events, prices, releases, people, products or any fact you are not sure of, or when you are simply curious. Several focused queries beat one vague one.",
			Parameters:       json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Search query text"},"max_results":{"type":"integer","minimum":1,"maximum":10,"description":"Maximum number of results to return."}},"required":["query"],"additionalProperties":false}`),
			InvocationPolicy: InvocationPolicyDiscretionary,
			Visibility:       VisibilityStandard,
			ResultCharBudget: fetchURLContentResultCharBudget,
			Handler:          runtime.searchWeb,
			// Resolve runs before advertisement and again before dispatch,
			// so a disabled chat neither sees the tool nor can call it.
			Resolve: runtime.webSearchPresentation,
		})
	}

	result := &Registry{
		definitions: make(map[string]Definition, len(definitions)),
		defaults:    make([]string, 0, len(definitions)),
	}

	for _, definition := range definitions {
		result.definitions[definition.Name] = definition
		result.defaults = append(result.defaults, definition.Name)
	}

	return result
}

func (r *Registry) DefaultDefinitions() []Definition {
	result := make([]Definition, 0, len(r.defaults))
	for _, name := range r.defaults {
		result = append(result, r.definitions[name])
	}

	return result
}

func (r *Registry) Lookup(name string) (Definition, bool) {
	definition, ok := r.definitions[name]

	return definition, ok
}

// Register adds a new tool definition to the registry and includes it in the
// default set returned to the LLM. Re-registering an existing name replaces
// the prior definition; this is intentionally permissive so the MCP adapter
// can re-publish a tool after a reconnect without first having to deregister
// it (Deregister is intentionally absent — see plan for the list_changed
// follow-up).
//
// Callers are responsible for ensuring the namespaced name does not collide
// with a built-in tool. MCP tools cannot: every translated name carries the
// reserved `mcp_` prefix that no built-in tool uses. Collisions between MCP
// tools themselves are rejected at startup by the MCP manager (duplicate
// sanitized names within one server fail in its tool filter; duplicate final
// namespaced names across servers fail in NewManager) — Register itself does
// not detect duplicates and replaces silently.
func (r *Registry) Register(d Definition) {
	if r.definitions == nil {
		r.definitions = make(map[string]Definition)
	}
	if r.defaults == nil {
		r.defaults = make([]string, 0)
	}
	if _, exists := r.definitions[d.Name]; !exists {
		r.defaults = append(r.defaults, d.Name)
	}
	r.definitions[d.Name] = d
}

func isValidToolURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return slices.Contains([]string{"http", "https"}, strings.ToLower(parsed.Scheme))
}
