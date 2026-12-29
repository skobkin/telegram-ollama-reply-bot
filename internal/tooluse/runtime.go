package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/chart"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
)

var ErrToolLoopLimitReached = errors.New("tool loop iteration limit reached")

type llmService interface {
	// BuildChatToolRequest assembles one loop iteration's request. The
	// silent flag marks unsolicited proactive turns: the implementation
	// sanitizes its construction diagnostics (and the built request's
	// backend failure handling) the same way it sanitizes Generate errors.
	BuildChatToolRequest(ctx context.Context, scope llm.PromptScope, requestContext llm.ChatReplyContext, generationModel string, tools []llm.ToolDefinition, toolPolicy string, extraMessages []llm.Message, silent bool) (llm.Request, error)
	Generate(ctx context.Context, req llm.Request) (llm.Response, error)
}

type TelegramActionSender interface {
	SendPoll(ctx context.Context, params *t.SendPollParams) (*t.Message, error)
	SendDice(ctx context.Context, params *t.SendDiceParams) (*t.Message, error)
	SendPhoto(ctx context.Context, params *t.SendPhotoParams) (*t.Message, error)
	SendSticker(ctx context.Context, params *t.SendStickerParams) (*t.Message, error)
	// SetMessageReaction sets exactly one ordinary emoji reaction on a
	// Telegram message. Unlike the send actions it creates no message, so
	// callers must not treat it as one and the wrapper publishes no
	// MessageSent event.
	SetMessageReaction(ctx context.Context, params *t.SetMessageReactionParams) error
}

// ImageAnalyzer re-analyzes a retained image under a model-authored prompt.
// It is implemented by the bot (which owns the Telegram fetch pipeline and
// the vision wiring); the interface keeps Telegram specifics out of tooluse.
// Results are ephemeral: the analyzer never touches the baseline description
// cache or stored messages.
type ImageAnalyzer interface {
	// AnalyzeImage analyzes one retained image with the named recognizer
	// (the run's image_recognizer setting).
	AnalyzeImage(ctx context.Context, meta state.ImageMeta, prompt, recognizer string) (string, error)
}

// BotIdentity is the verified identity of this bot, obtained from the
// startup GetMe probe. Reaction tools need it to attribute stored reactions
// without issuing per-reaction identity requests.
type BotIdentity struct {
	UserID   int64
	Name     string
	Username string
}

func (i BotIdentity) zero() bool {
	return i.UserID == 0
}

type Config struct {
	// BotIdentity is the bot's verified identity from the startup GetMe.
	// The zero value disables identity-bound tools (set_reaction reports a
	// pre-send error instead of inventing an actor).
	BotIdentity BotIdentity
	// Dispatcher receives execution events. Nil disables event emission;
	// delivery is best-effort and never influences the run outcome.
	Dispatcher execution.Dispatcher
}

type ChatRequest struct {
	ChatTitle      string
	Scope          state.ConversationScope
	PromptScope    llm.PromptScope
	ReplyContext   llm.ChatReplyContext
	RequestMessage state.Message
	// RunID correlates execution events for this run across subscribers;
	// generated when empty.
	RunID string
	// RequesterMediaGroupID mirrors Telegram's MediaGroupID of the
	// triggering message, for this request only. It is deliberately not part
	// of the persisted history schema: tools use it to reject targets whose
	// identity Telegram may redirect (album reactions land on the first
	// non-deleted member), never to address messages.
	RequesterMediaGroupID string
	// TurnConfig carries the model selection resolved once from one settings
	// snapshot when the enclosing operation started; it stays fixed for the
	// whole run, so settings changes mid-run affect only later operations.
	// An empty GenerationModel means no chat model is selected: the
	// generation request fails with llm.ErrModelNotConfigured.
	TurnConfig llm.TurnConfig
	// AllowedTools restricts this run to the named tools: they are the only
	// ones advertised, listed in the tool-policy text, and executable —
	// calls to anything else take the existing unknown-tool rejection path.
	// nil (the default) advertises the full registry; ordinary turns never
	// set it. Restricted reaction-only turns allow exactly set_reaction.
	AllowedTools []string
	// CompleteAfterSideEffect ends the run as soon as an allowed
	// side-effecting tool applies successfully in a round: the runtime
	// returns directly, with no further generation request and no
	// empty-reply fallback. Only restricted runs (AllowedTools set) use it;
	// ordinary turns never set it, so their loop semantics are unchanged.
	CompleteAfterSideEffect bool
	// SilentErrors switches the run's generation-failure diagnostics to
	// content-free form at every layer (service logging and capture, this
	// runtime's loop log, and the error the caller sees): unsolicited
	// proactive turns set it, because provider error bodies can echo chat
	// content. Ordinary turns never set it and keep raw diagnostics.
	SilentErrors bool
	// Proactive marks a turn the bot started on its own (no user addressed
	// it). It comes from the trigger the bot derived from Telegram metadata,
	// never from model output; tools use it to apply limits that must not
	// get in the way of an explicit request (the sticker cooldown).
	Proactive bool
	// Scheduled marks a turn that runs a scheduled task's prompt. It only
	// attributes the run's model requests to the scheduled origin in the
	// request metrics; the tool set is restricted through AllowedTools.
	Scheduled bool
}

// ToolCallRecord is the authoritative record of one tool invocation, in
// execution order (including failed and unknown-tool calls). It feeds
// presentation such as the final tool-history block; events are best-effort
// and never feed it.
type ToolCallRecord struct {
	CallID     string
	Name       string
	Visibility Visibility
	Status     string
	Duration   time.Duration
	// SideEffecting is the tool definition's side-effect metadata. It lets
	// callers classify a completed call as an actual side effect
	// (SideEffecting && Status OK) instead of guessing from success alone:
	// read-only tools succeed too.
	SideEffecting     bool
	Executed          bool
	ErrorCode         string
	ErrorClass        ErrorClass
	Retryable         bool
	SideEffectOutcome string
	// Rejection says why a call was rejected before handler execution
	// (RejectionNone when it executed). The model-facing result and the
	// events are identical for every reason (tool_unavailable); only the
	// authoritative record distinguishes them, so aggregate statistics can
	// tell hallucinated names from unavailable tools. Name is the raw model
	// string for NotRegistered calls and must never become an aggregation key.
	Rejection Rejection
	// ResultPreparation classifies how the model-facing result message was
	// PREPARED (serialized within its budget). It does not claim delivery: a
	// terminal completion, cancellation or loop exhaustion can end the run
	// before any later generation request carries the message. Status and
	// SideEffectOutcome stay authoritative and independent of it.
	ResultPreparation ResultPreparation
}

// Rejection is the bounded reason a call was rejected before execution.
type Rejection string

const (
	// RejectionNone: the call reached its handler.
	RejectionNone Rejection = ""
	// RejectionNotRegistered: no registered tool has the (model-chosen) name.
	RejectionNotRegistered Rejection = "not_registered"
	// RejectionNotAdvertised: a registered tool that this iteration did not
	// advertise.
	RejectionNotAdvertised Rejection = "not_advertised"
	// RejectionUnavailable: advertised, but its fresh availability check
	// failed (for example an earlier call of the same batch changed state).
	RejectionUnavailable Rejection = "unavailable"
)

// ResultPreparation is the bounded classification of how a call's
// model-facing result was prepared.
type ResultPreparation string

const (
	// ResultPreparationComplete: serialized within budget without reduction.
	ResultPreparationComplete ResultPreparation = "complete"
	// ResultPreparationReduced: shortened or collection items omitted, with
	// explicit truncation metadata.
	ResultPreparationReduced ResultPreparation = "reduced"
	// ResultPreparationFailed: irreducible or unserializable; the model sees
	// an explicit delivery error carrying the original execution status.
	ResultPreparationFailed ResultPreparation = "failed"
)

// Result is the authoritative outcome of a tool-enabled reply: the final
// answer text (possibly empty for side-effect-only completions), the
// accumulated token usage, and the chronological tool-call history.
type Result struct {
	Reply     string
	Usage     *llm.TokenUsage
	ToolCalls []ToolCallRecord
	// AdvertisedTools is the sorted union of tool names that were advertised
	// in a generation request actually submitted during the run (an iteration
	// whose request preparation failed contributes nothing). Each name counts
	// once per run, not once per iteration.
	AdvertisedTools []string
	// IntentionalSilence marks accepted say_nothing completion, distinct
	// from the legacy empty reply after a successful side effect.
	IntentionalSilence bool
}

type toolCallOutcome struct {
	message          llm.Message
	allowsEmptyReply bool
	endTurn          bool
	record           ToolCallRecord
}

// runEmitter publishes execution events for one run. Emission is guarded by
// the dispatcher being configured at all; publishing never blocks or fails.
type runEmitter struct {
	dispatcher execution.Dispatcher
	rc         execution.RunContext
}

func (e runEmitter) publish(event execution.Event) {
	if e.dispatcher == nil {
		return
	}
	e.dispatcher.Publish(event)
}

// classifyRunFailure maps an error to a stable RunFailed reason classifier.
// Raw error strings never appear on events.
func classifyRunFailure(err error, fallback string) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return execution.ReasonTimeout
	case errors.Is(err, context.Canceled):
		return execution.ReasonCancelled
	case errors.Is(err, ErrToolLoopLimitReached):
		return execution.ReasonLoopLimit
	case errors.Is(err, llm.ErrNoChoices):
		return execution.ReasonNoChoices
	default:
		return fallback
	}
}

type Runtime struct {
	llm            llmService
	history        state.ConversationStore
	extractor      extractor.Extractor
	feeds          FeedFetcher // nil until AttachFeedFetcher
	searchSource   search.Source
	actions        TelegramActionSender
	imageAnalyzer  ImageAnalyzer
	decisionClient decisionExecutor
	reminders      *reminders.Service
	logger         *slog.Logger
	config         Config
	registry       *Registry
	closers        []registeredCloser
	// reactions coordinates outgoing set-reaction API calls across
	// concurrent runs; see tool_set_reaction.go. Zero value ready to use.
	reactions            reactionLimiter
	reactionAvailability reactionAvailability
	// recorder appends confirmed non-text sends to history; nil falls back to
	// the history store. See outgoing_history.go.
	recorder OutgoingRecorder
	// randIntN overrides the random source in tests; nil uses math/rand/v2.
	randIntN func(n int) int
	// chartRenderer overrides chart.Render in tests; nil uses it directly.
	chartRenderer func(chart.Spec) ([]byte, error)
	// stickers is the curated sticker catalog behind the sticker tools; nil
	// until AttachStickerCatalog.
	stickers StickerCatalog
	// stickerCooldown spaces proactive sticker sends per chat; stickerNow
	// overrides the clock in tests. Zero values are ready to use.
	stickerCooldown chatCooldown
	stickerNow      func() time.Time
	// imageGenerator is the generation backend behind generate_image; nil
	// until AttachImageGenerator. imageCooldown spaces generation attempts per
	// chat by the run's cooldown setting (zero disables it); imageNow
	// overrides the clock in tests.
	imageGenerator ImageGenerator
	imageCooldown  chatCooldown
	imageNow       func() time.Time
}

type registeredCloser struct {
	name   string
	closer func() error
}

func New(llmService llmService, history state.ConversationStore, extractor extractor.Extractor, searchSource search.Source, actions TelegramActionSender, reminderService *reminders.Service, logger *slog.Logger, cfg Config) *Runtime {
	if logger == nil {
		logger = slog.Default()
	}

	runtime := &Runtime{
		llm:          llmService,
		history:      history,
		extractor:    extractor,
		searchSource: searchSource,
		actions:      actions,
		reminders:    reminderService,
		logger:       logger,
		config:       cfg,
	}
	runtime.registry = newRegistry(runtime)

	return runtime
}

// MCPToolSource is the minimal contract the runtime needs from an MCP
// manager: a slice of translated definitions to install, and a closer to
// call at shutdown. The interface keeps `tooluse` from importing the MCP
// package directly and lets tests stub the manager trivially.
type MCPToolSource interface {
	Definitions() []Definition
	Close() error
}

// AttachImageAnalyzer wires the bot's image analyzer and registers the image
// discovery/analysis tools. It is a no-op when `a` is nil. The tools are
// offered only to runs with image recognition on (TurnConfig's effective
// switch), and each analysis uses the run's recognizer. Like
// AttachMCP, it runs after runtime construction because the bot is built
// with the runtime as a dependency. Re-calling replaces the prior analyzer
// and definitions.
func (r *Runtime) AttachImageAnalyzer(a ImageAnalyzer) {
	if a == nil {
		return
	}
	r.imageAnalyzer = a
	r.registry.Register(Definition{
		Name:             "list_recent_images",
		Description:      "List recent image-bearing messages in the current chat/topic so you can identify the right image by message_id before a detailed analysis.",
		Parameters:       json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":10,"description":"Maximum number of images to return."}},"additionalProperties":false}`),
		InvocationPolicy: InvocationPolicyDiscretionary,
		ResultCharBudget: listImagesResultCharBudget,
		Visibility:       VisibilityStandard,
		Resolve:          imageRecognitionPresentation,
		Handler:          r.listRecentImages,
	})
	r.registry.Register(Definition{
		Name:             "analyze_image",
		Description:      "Re-analyze an image from a recent message under your own focused prompt when the cached baseline description is insufficient. Identify the message_id via list_recent_images or get_message_thread_context first. Each call makes a paid recognition request.",
		Parameters:       json.RawMessage(`{"type":"object","properties":{"message_id":{"type":"integer","minimum":1,"description":"Telegram message_id of the image-bearing message, from tool results."},"prompt":{"type":"string","minLength":1,"maxLength":4000,"description":"Focused analysis prompt for this image, e.g. 'read the error text in the screenshot'."}},"required":["message_id","prompt"],"additionalProperties":false}`),
		InvocationPolicy: InvocationPolicyDiscretionaryPaid,
		ResultCharBudget: analyzeImageResultCharBudget,
		Visibility:       VisibilityStandard,
		Resolve:          imageRecognitionPresentation,
		Handler:          r.analyzeImage,
	})
}

// AttachMCP registers every tool the source currently advertises and wires
// a shutdown closer. It is a no-op when `source` is nil so the application
// layer can call it unconditionally. Re-calling replaces the previous source.
func (r *Runtime) AttachMCP(name string, source MCPToolSource) {
	if source == nil {
		return
	}
	for _, def := range source.Definitions() {
		r.registry.Register(def)
	}
	r.RegisterCloser(name, source.Close)
}

// ToolNames returns the registered tool catalog in registration order
// (built-ins first, then attached tools such as MCP). The catalog is static
// after startup: tools are attached before the bot starts and are never
// removed or renamed at runtime.
func (r *Runtime) ToolNames() []string {
	return append([]string(nil), r.registry.defaults...)
}

func sortedNames(set map[string]struct{}) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

// HasTool reports whether a tool with the given name is currently registered
// (availability for a particular turn is resolved separately).
func (r *Runtime) HasTool(name string) bool {
	_, ok := r.registry.Lookup(name)

	return ok
}

// RegisterCloser adds a shutdown hook (e.g. closing an MCP session pool).
// Closers run LIFO on Close; duplicate names replace the previous closer so
// the same source can be re-attached without leaking stale shutdown hooks.
func (r *Runtime) RegisterCloser(name string, closer func() error) {
	if closer == nil {
		return
	}
	for i, existing := range r.closers {
		if existing.name == name {
			r.closers[i].closer = closer

			return
		}
	}
	r.closers = append(r.closers, registeredCloser{name: name, closer: closer})
}

// Close runs every registered closer in LIFO order, logging (but not
// propagating) individual errors so the caller can use it from a defer.
func (r *Runtime) Close() {
	if len(r.closers) == 0 {
		return
	}
	for i := len(r.closers) - 1; i >= 0; i-- {
		if err := r.closers[i].closer(); err != nil {
			r.logger.Warn("tool runtime closer failed", "closer", r.closers[i].name, "error", err)
		}
	}
	r.closers = nil
}

// ReplyWithTools runs the tool-enabled generation loop and returns the
// authoritative Result. Execution events are published along the way, but
// delivery is best-effort: the returned outcome never depends on it.
func (r *Runtime) ReplyWithTools(ctx context.Context, req ChatRequest) (Result, error) {
	logger := logging.FromContext(ctx, r.logger)

	runID := req.RunID
	if runID == "" {
		runID = execution.NewRunID()
	}
	emitter := runEmitter{dispatcher: r.config.Dispatcher}
	emitter.rc = execution.RunContext{
		RunID:     runID,
		ChatID:    req.Scope.ChatID,
		TopicID:   req.Scope.TopicID,
		MessageID: req.RequestMessage.MessageID,
	}
	runStart := time.Now()
	emitter.publish(execution.RunStarted{RunContext: emitter.rc, At: runStart})

	// Per-run tool state is shared by every tool call of this run and never
	// leaks across runs — even for concurrent runs in the same chat. The
	// decision model is pinned from the turn's operation snapshot.
	run := &runState{
		systemOneModel:          req.TurnConfig.SystemOneModel,
		webSearchEnabled:        req.TurnConfig.WebSearchEnabled,
		urlFetchPolicy:          effectiveURLFetchPolicy(req.TurnConfig.URLFetchPolicy),
		imageGenerationEnabled:  req.TurnConfig.ImageGenerationEnabled,
		imageGenerationModel:    req.TurnConfig.ImageGenerationModel,
		imageRecognitionEnabled: req.TurnConfig.ImageRecognitionEnabled,
		scheduledTasksEnabled:   req.TurnConfig.ScheduledTasksEnabled,
		proactive:               req.Proactive,
		scheduled:               req.Scheduled,
		runtime:                 req.TurnConfig.RuntimeOrDefault(),
	}

	var (
		extraMessages             []llm.Message
		totalUsage                llm.TokenUsage
		records                   []ToolCallRecord
		advertisedEver            = map[string]struct{}{}
		started                   bool
		allowEmptyReplyCompletion bool
		intentionalSilence        bool
	)

	succeeded := func(reply string) (Result, error) {
		emitter.publish(execution.RunCompleted{
			RunContext:  emitter.rc,
			At:          time.Now(),
			Duration:    time.Since(runStart),
			ReplyLength: len([]rune(reply)),
		})

		return Result{Reply: reply, Usage: usagePointer(totalUsage), ToolCalls: records, AdvertisedTools: sortedNames(advertisedEver), IntentionalSilence: intentionalSilence}, nil
	}
	fail := func(err error, fallbackReason string) (Result, error) {
		emitter.publish(execution.RunFailed{
			RunContext: emitter.rc,
			At:         time.Now(),
			Duration:   time.Since(runStart),
			Reason:     classifyRunFailure(err, fallbackReason),
		})

		return Result{Usage: usagePointer(totalUsage), ToolCalls: records, AdvertisedTools: sortedNames(advertisedEver)}, err
	}

	// The epoch pin fails when the history backend restarted under the turn
	// (docs/specs/history_service_integration.md §3). From then on nothing
	// further may run on the turn's history: no generation request and no
	// tool call. Calls already made are kept in the records.
	pin := state.EpochPinFrom(ctx)

	// Stored values are at least 1 by the setting's range; the floor only
	// guards a hand-built snapshot, which would otherwise never call the
	// model at all.
	maxIterations := max(run.runtime.ToolLoopMaxIterations, 1)
	for i := 0; i < maxIterations; i++ {
		if err := pin.Err(); err != nil {
			return fail(err, execution.ReasonBackend)
		}
		r.prepareReactionAvailability(ctx, req, run)
		definitions := r.resolveDefinitions(req, run)
		run.advertised = make(map[string]Definition, len(definitions))
		for _, definition := range definitions {
			run.advertised[definition.Name] = definition
		}
		modelTools := toLLMToolDefinitions(definitions)
		toolPolicy := buildToolPolicy(definitions, run.urlFetchPolicy)
		genStart := time.Now()
		emitter.publish(execution.GenerationStarted{RunContext: emitter.rc, At: genStart, Iteration: i})

		request, err := r.llm.BuildChatToolRequest(ctx, req.PromptScope, req.ReplyContext, req.TurnConfig.GenerationModel, modelTools, toolPolicy, extraMessages, req.SilentErrors)
		if err != nil {
			if !started {
				logger.Warn("chat request preparation failed", "error", err)
			}

			return fail(err, execution.ReasonPrepare)
		}
		// Carried per request: the service sanitizes its own diagnostics —
		// construction included — for silent runs, so the loop log and the
		// returned error are content-free too.
		request.SilentErrors = req.SilentErrors
		// The request metrics classify a request by its place in the loop
		// (first = chat, later = tool turn) and by what started the turn.
		request.Iteration = i
		request.Origin = turnOrigin(req.Proactive, req.Scheduled)

		// Advertisement counts only for a request that is actually submitted.
		for _, definition := range definitions {
			advertisedEver[definition.Name] = struct{}{}
		}
		resp, err := r.llm.Generate(ctx, request)
		if err != nil {
			if started && allowEmptyReplyCompletion && errors.Is(err, llm.ErrNoChoices) {
				return succeeded("")
			}

			if !started {
				logger.Warn("chat backend failed", "error", err)
			}

			return fail(err, execution.ReasonBackend)
		}

		emitter.publish(execution.GenerationCompleted{
			RunContext:    emitter.rc,
			At:            time.Now(),
			Iteration:     i,
			Duration:      time.Since(genStart),
			FinishReason:  string(resp.FinishReason),
			ToolCallCount: len(resp.Message.ToolCalls),
		})

		started = true
		accumulateUsage(&totalUsage, resp.Usage)

		if len(resp.Message.ToolCalls) == 0 {
			text := resp.Message.Text()
			if text == "" {
				if allowEmptyReplyCompletion {
					return succeeded("")
				}

				return fail(llm.ErrNoChoices, execution.ReasonBackend)
			}

			return succeeded(text)
		}

		// Preserve the assistant tool-call message and the corresponding tool outputs.
		// Backends such as OpenAI-style APIs use that pairing to associate tool results
		// with specific tool call IDs on subsequent turns.
		extraMessages = append(extraMessages, resp.Message)
		allowEmptyReplyCompletion = false

		for _, call := range resp.Message.ToolCalls {
			if err := toolContextError(ctx); err != nil {
				return fail(err, execution.ReasonBackend)
			}
			if err := pin.Err(); err != nil {
				return fail(err, execution.ReasonBackend)
			}
			outcome := r.executeToolCall(ctx, emitter, run, req, call)
			records = append(records, outcome.record)
			if outcome.endTurn {
				intentionalSilence = true

				return succeeded("")
			}
			if err := toolContextError(ctx); err != nil {
				if req.AllowedTools != nil && req.CompleteAfterSideEffect && outcome.allowsEmptyReply && errors.Is(err, context.Canceled) {
					// A confirmed restricted side effect already completes
					// the turn on cancellation. Deadlines still fail, including
					// an elapsed deadline whose timer has not fired yet.
					if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
						return fail(context.DeadlineExceeded, execution.ReasonBackend)
					}

					return succeeded("")
				}

				return fail(err, execution.ReasonBackend)
			}
			extraMessages = append(extraMessages, outcome.message)
			allowEmptyReplyCompletion = allowEmptyReplyCompletion || outcome.allowsEmptyReply
		}

		if req.AllowedTools != nil && req.CompleteAfterSideEffect && allowEmptyReplyCompletion {
			// Restricted-run completion: a successfully applied allowed
			// side effect ends the turn — no further generation request and
			// no empty-reply fallback. Usage and the call records are
			// preserved; the empty Reply is defined (nothing is published).
			return succeeded("")
		}
	}

	return fail(ErrToolLoopLimitReached, execution.ReasonBackend)
}

func (r *Runtime) executeToolCall(ctx context.Context, emitter runEmitter, run *runState, req ChatRequest, call llm.ToolCall) toolCallOutcome {
	logger := logging.FromContext(ctx, r.logger)
	definition, ok := run.advertised[call.Name]
	rejection := RejectionNone
	base, registered := r.registry.Lookup(call.Name)
	switch {
	case !registered:
		ok, rejection = false, RejectionNotRegistered
	case !ok:
		rejection = RejectionNotAdvertised
	default:
		// Re-resolve the registered definition, never a previously transformed
		// presentation. Earlier calls in this batch may have changed state.
		definition, ok = resolveDefinition(base, r.callContext(req, run))
		if !ok {
			rejection = RejectionUnavailable
		}
	}
	if !ok {
		logger.Warn("tool call unavailable", "tool_name", call.Name, "tool_call_id", call.ID, "error_code", "tool_unavailable", "error_class", ErrorUnavailable)
	}
	if !ok {
		emitter.publish(execution.ToolStarted{RunContext: emitter.rc, At: time.Now(), CallID: call.ID, ToolName: call.Name})
		emitter.publish(execution.ToolCompleted{
			RunContext: emitter.rc,
			At:         time.Now(),
			CallID:     call.ID,
			ToolName:   call.Name,
			Duration:   time.Duration(0),
			Status:     execution.StatusError,
			ErrorCode:  "tool_unavailable", ErrorClass: ErrorUnavailable,
		})

		text, preparation := prepareResult(toolResult{
			Status: "error",
			Error:  NewToolError("tool_unavailable", ErrorUnavailable, "Unknown tool or tool unavailable for this turn.", false, "Choose a tool from the current definitions."),
		}, defaultToolResultCharBudget)

		return toolCallOutcome{message: toolResponseMessage(call.ID, text), record: ToolCallRecord{
			CallID:     call.ID,
			Name:       call.Name,
			Visibility: VisibilityStandard,
			Status:     execution.StatusError,
			ErrorCode:  "tool_unavailable", ErrorClass: ErrorUnavailable,
			Rejection: rejection, ResultPreparation: preparation,
		}}
	}

	logger.Info(
		"executing tool call",
		"tool_name", definition.Name,
		"tool_call_id", call.ID,
		"invocation_policy", definition.InvocationPolicy,
	)

	internal := definition.EffectiveVisibility() == VisibilityInternal
	toolStart := time.Now()
	emitter.publish(execution.ToolStarted{
		RunContext: emitter.rc,
		At:         toolStart,
		CallID:     call.ID,
		ToolName:   definition.Name,
		Internal:   internal,
	})

	result, err := definition.Handler(ctx, CallContext{
		Scope:                 req.Scope,
		RequestID:             logging.RequestIDFromContext(ctx),
		Requester:             req.RequestMessage,
		Logger:                logger.With("tool_name", definition.Name, "tool_call_id", call.ID),
		RunID:                 emitter.rc.RunID,
		RequesterMediaGroupID: req.RequesterMediaGroupID,
		run:                   run,
	}, call.Arguments)
	if err != nil {
		result = ErrorResult(ClassifyError(err, definition.SideEffecting))
	}
	raw := result
	result = normalizeResult(result)
	var errorCode, errorClass string
	var retryable bool
	if result.Error != nil {
		errorCode, errorClass, retryable = result.Error.Code, result.Error.Class, result.Error.Retryable
		fields := []any{"tool_name", definition.Name, "tool_call_id", call.ID,
			"error_code", errorCode, "error_class", errorClass, "retryable", retryable}
		if errorClass == ErrorArguments {
			fields = append(fields, argumentLogFields(definition.Parameters, call.Arguments)...)
		}
		logger.Warn("tool call failed", fields...)
	}
	sideEffectOutcome := "none"
	if definition.SideEffecting {
		sideEffectOutcome = "not_applied"
		if result.Status == execution.StatusOK {
			sideEffectOutcome = "confirmed"
		}
		if errorClass == ErrorAmbiguous {
			sideEffectOutcome = "unknown"
		}
	}

	duration := time.Since(toolStart)
	emitter.publish(execution.ToolCompleted{
		RunContext: emitter.rc,
		At:         time.Now(),
		CallID:     call.ID,
		ToolName:   definition.Name,
		Internal:   internal,
		Duration:   duration,
		Status:     result.Status,
		ErrorCode:  errorCode, ErrorClass: errorClass, Retryable: retryable,
	})

	text, preparation := prepareResult(raw, definition.ResultCharBudget)

	return toolCallOutcome{
		message:          toolResponseMessage(call.ID, text),
		allowsEmptyReply: definition.SideEffecting && result.Status == execution.StatusOK,
		endTurn:          result.endTurn && result.Status == execution.StatusOK,
		record: ToolCallRecord{
			CallID:        call.ID,
			Name:          definition.Name,
			Visibility:    definition.EffectiveVisibility(),
			Status:        result.Status,
			Duration:      duration,
			SideEffecting: definition.SideEffecting,
			Executed:      true, ErrorCode: errorCode, ErrorClass: errorClass, Retryable: retryable, SideEffectOutcome: sideEffectOutcome,
			ResultPreparation: preparation,
		},
	}
}

func toolResponseMessage(toolCallID, text string) llm.Message {
	return llm.Message{
		Role:       llm.RoleTool,
		ToolCallID: toolCallID,
		Parts: []llm.Part{
			{Type: llm.PartTypeText, Text: text},
		},
	}
}

// turnDefinitions filters the default registry set by the turn's effective
// decision configuration: the decision tools are statically registered at
// startup, but they are advertised only when the operation snapshot carries
// an effective System One model. Changing model settings at runtime never
// rebuilds the registry.
func (r *Runtime) turnDefinitions(systemOneModel string) []Definition {
	definitions := r.registry.DefaultDefinitions()
	if systemOneModel != "" {
		return definitions
	}

	filtered := make([]Definition, 0, len(definitions))
	for _, definition := range definitions {
		if isDecisionTool(definition.Name) {
			continue
		}
		filtered = append(filtered, definition)
	}

	return filtered
}

// allowedDefinitions intersects the run's definitions with an explicit tool
// allowlist, preserving registry order. A nil allowlist keeps every
// definition; names missing from the registry are simply not advertised —
// execution rejects them through the same path as unknown tools.
func allowedDefinitions(definitions []Definition, allowed []string) []Definition {
	if allowed == nil {
		return definitions
	}

	restricted := make([]Definition, 0, len(definitions))
	for _, definition := range definitions {
		if slices.Contains(allowed, definition.Name) {
			restricted = append(restricted, definition)
		}
	}

	return restricted
}

func toLLMToolDefinitions(definitions []Definition) []llm.ToolDefinition {
	result := make([]llm.ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		result = append(result, llm.ToolDefinition{
			Name:        definition.Name,
			Description: definition.Description,
			Parameters:  modelToolSchema(definition.Parameters),
		})
	}

	return result
}

// buildToolPolicy renders the {{.ToolPolicy}} prompt section for the tools
// advertised in this iteration. Guidance sentences name only those tools. The
// wording stays free of cost warnings: small models read them as a reason not
// to call a tool at all.
func buildToolPolicy(definitions []Definition, fetchPolicy adminconfig.URLFetchPolicy) string {
	discretionary := make([]string, 0, len(definitions))
	explicitOnly := make([]string, 0, len(definitions))

	for _, definition := range definitions {
		line := "- " + definition.Name
		switch definition.InvocationPolicy {
		case InvocationPolicyDiscretionary, InvocationPolicyDiscretionaryPaid:
			discretionary = append(discretionary, line)
		default:
			explicitOnly = append(explicitOnly, line)
		}
	}

	sections := []string{"Use tools when they improve accuracy, provide missing information, or enable useful actions and interactions. When a tool can check something, call it: guessing or declining is worse.\n\nIf a tool call fails, inspect the error and retry with corrected arguments when appropriate."}
	if len(discretionary) > 0 {
		sections = append(sections, "Use freely whenever useful:\n"+strings.Join(discretionary, "\n"))
	}
	if len(explicitOnly) > 0 {
		sections = append(sections, "Use only when a user asks for this action:\n"+strings.Join(explicitOnly, "\n"))
	}

	advertised := func(name string) bool {
		return slices.ContainsFunc(definitions, func(d Definition) bool { return d.Name == name })
	}
	canFetch := advertised(fetchURLContentToolName)
	if advertised(searchWebToolName) {
		guidance := "When a user asks you to look up, search, google, or check something, or the answer depends on current events, prices, releases, schedules, or facts that are niche or uncertain to you, call search_web instead of answering from memory or declining. Several searches are fine."
		if canFetch {
			guidance += " Open promising results with fetch_url_content when the excerpts are not enough."
		}
		sections = append(sections, guidance)
	}
	if canFetch {
		guidance := "When a link shared in the chat matters to the current message or discussion, open it with fetch_url_content and respond to what it actually says; never guess a page's content from its URL or title."
		if advertised(listRecentLinksToolName) {
			guidance += " Use list_recent_links to find a link mentioned earlier."
		}
		if fetchPolicy == adminconfig.URLFetchKnownOnly {
			guidance += " " + knownOnlyFetchRule
		}
		sections = append(sections, guidance)
	}
	switch canRead, canFind := advertised(readFeedToolName), advertised(findFeedsToolName); {
	case canRead && canFind:
		sections = append(sections, "To follow a blog, news source or release feed, call read_feed with the feed's own URL (newest items first; since limits it to newer ones). Call find_feeds with a page's address to get the feed URL.")
	case canRead:
		sections = append(sections, "To follow a blog, news source or release feed, call read_feed with the feed's own URL (newest items first; since limits it to newer ones).")
	case canFind:
		sections = append(sections, "To find the feed of a site, call find_feeds with a page's address.")
	}
	if advertised(sendStickerToolName) {
		sections = append(sections, "To send a sticker, call send_sticker directly with an emoji or short English mood, or an id from its candidates. Never write a description or a bracketed placeholder in your text as if it sent a sticker: that sends nothing. You may still describe a sticker when asked to.")
	}

	return strings.Join(sections, "\n\n")
}

// turnOrigin maps a turn's mode to the origin of its generation requests.
func turnOrigin(proactive, scheduled bool) llm.Origin {
	switch {
	case scheduled:
		return llm.OriginScheduled
	case proactive:
		return llm.OriginProactive
	}

	return llm.OriginExplicit
}
