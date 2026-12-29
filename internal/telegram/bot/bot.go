package bot

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/support/markdown"
	"telegram-ollama-reply-bot/internal/tooluse"
	"telegram-ollama-reply-bot/internal/vision"

	"github.com/getsentry/sentry-go"
	t "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

var (
	ErrNoIdentity     = errors.New("bot identity is not set")
	errBotSettings    = errors.New("telegram bot settings request failed")
	ErrUpdatesChannel = errors.New("cannot get updates channel")
	ErrHandlerInit    = errors.New("cannot initialize handler")
	ErrHandlerStart   = errors.New("cannot start bot handler")
	ErrPollingStopped = errors.New("update polling stopped unexpectedly")
)

const TelegramCharLimit = 4000

// longPollingTimeoutSeconds is the explicit GetUpdates long-polling timeout
// required when update params are non-nil (telego's default applies only to
// nil params).
const longPollingTimeoutSeconds = 8

// PollRequestTimeout is the client-side deadline of one getUpdates request.
// longPollingTimeoutSeconds is enforced by Telegram and bounds nothing when
// the connection goes silent; this one must stay comfortably above it.
const PollRequestTimeout = (longPollingTimeoutSeconds + 22) * time.Second

// startupCallTimeout bounds the Bot API calls Run makes before it handles
// updates: a SOCKS5 handshake has no deadline of its own, and neither call is
// worth staying deaf for.
const startupCallTimeout = 30 * time.Second

// ImageRecognitionSettings carries the client-side download/processing bound
// into the bot. Whether images are described, and by which recognizer, is
// each operation's setting (llmcontext.ImageRecognition).
type ImageRecognitionSettings struct {
	MaxImageBytes int64
}

// imageDescriber decouples the bot from the vision service so tests can fake
// recognition. Each call names the recognizer of the operation's settings.
// Analyze is the model-prompted re-recognition path.
type imageDescriber interface {
	Describe(ctx context.Context, recognizer string, imageData []byte) (vision.Recognition, error)
	Analyze(ctx context.Context, recognizer string, imageData []byte, prompt string) (vision.Recognition, error)
}

// AdminUI is the interactive admin interface hook. The adapter registers its
// routes at the isolation point before the ephemeral-state middlewares, so
// every administrative update (commands, callbacks, correlated replies,
// chat-sharing events) terminates before conversation history and request
// statistics. SyncCommandMenus pushes the Telegram command menus (called once
// from Run, with a deadline). IsAdminInput reports whether the adapter's input
// route would consume the message (a matched pending prompt, the marker, or
// the fail-closed case) rather than resume the chain; the old-message rule
// drops such a message before it is recorded.
type AdminUI interface {
	RegisterRoutes(bh *th.BotHandler, botUserID int64, commandForMe th.Predicate)
	SyncCommandMenus(ctx context.Context)
	IsAdminInput(message t.Message) bool
}

type Bot struct {
	api              *t.Bot
	llm              llmSummarizer
	vision           imageDescriber
	extractor        extractor.Extractor
	sanitizer        markdown.Sanitizer
	stats            *statistics.Collector
	history          state.ConversationStore
	me               botInfo
	cfg              config.BotConfig
	ctx              context.Context
	imageCache       state.ImageStore
	replyCtx         *llmcontext.ReplyBuilder
	logger           *slog.Logger
	admin            *adminconfig.Service
	adminUI          AdminUI
	tools            *tooluse.Runtime
	imageRecognition ImageRecognitionSettings
	autoSummaryURLs  *autoSummaryTracker
	// previews manages live tool-progress previews; nil when no execution
	// dispatcher was wired, in which case previews stay off entirely.
	previews *previewManager
	// events publishes observational execution events from the reaction
	// ingress; nil when no dispatcher was wired, making publication a
	// no-op. Reaction history never depends on event delivery.
	events execution.Dispatcher
	// pendingReactions holds reaction updates that arrived while their target
	// reply's send response was still in flight; replayed on history
	// insertion. The zero value is usable.
	pendingReactions pendingReactionBuffer
	// decisions holds the shared proactive-participation boundaries; nil
	// when the feature is not wired (no System One backend), making every
	// message engine-ineligible.
	decisions *proactiveDecisions
	// participation serializes proactive decision tasks per chat and tracks
	// their lifecycle; set together with decisions.
	participation *participationRunner
	// participationNeedsModel keeps messages of a scope without a decision
	// model out of the proactive pipeline altogether.
	participationNeedsModel bool
	// profileLookup resolves custom interaction profiles for the proactive
	// decision engine; nil resolves the built-ins only.
	profileLookup func(id adminconfig.InteractionProfile) (interactivity.Profile, bool)
	// meMu guards me for the history recorders (reminder delivery), which run
	// on their own goroutines and may read it while Run's privacy mode check
	// updates it. App wiring sets the identity before Run, so Run and the
	// handlers read me directly.
	meMu sync.RWMutex
	// runningHandlers counts the updates being processed (the first
	// middleware); shuttingDown is set when the shutdown wait for handlers
	// gave up, after which handler failures caused by closing resources are
	// not reported. See shutdown.go.
	runningHandlers atomic.Int64
	shuttingDown    atomic.Bool
	// handlerDrainTimeout overrides the default shutdown wait for handlers;
	// zero means handlerDrainTimeout. Set by tests.
	handlerDrainTimeout time.Duration
	// availability is the history source the update gate follows; nil
	// means always available (SetAvailability).
	availability state.AvailabilitySource
	// gate is the update gate Run installed; nil before Run.
	gate atomic.Pointer[updateGate]
	// oldMessagesSkipped counts old messages answerableMessage stopped and
	// proactive tasks whose message turned old in the queue.
	oldMessagesSkipped atomic.Int64
	// futureDateWarnedAt is when the clock-skew warning was last logged
	// (Unix nanoseconds; 0 for never).
	futureDateWarnedAt atomic.Int64
	// liveStatus computes the /stats live block per request; nil keeps
	// /stats to the general counters (SetLiveStatus).
	liveStatus func(context.Context) statistics.LiveStatus
	// scheduledTasks serves the Retry button of a failed task's notice; nil
	// answers every press as no longer available (SetScheduledTasks).
	scheduledTasks ScheduledTasks
	// scheduledRetryWindow overrides scheduledRetryAckWindow; set by tests.
	scheduledRetryWindow time.Duration
	// databaseHealth hears the outcome of the ingress database operations
	// (see SetDatabaseHealth); nil reports nothing.
	databaseHealth func(op string, err error)
}

func NewBot(
	ctx context.Context,
	api *t.Bot,
	llm *llm.Service,
	vision imageDescriber,
	extractor extractor.Extractor,
	sanitizer markdown.Sanitizer,
	history state.ConversationStore,
	imageCache state.ImageStore,
	stats *statistics.Collector,
	cfg config.BotConfig,
	admin *adminconfig.Service,
	tools *tooluse.Runtime,
	logger *slog.Logger,
	imageRecognition ImageRecognitionSettings,
) *Bot {
	if history == nil {
		panic("history store is required")
	}
	if imageCache == nil {
		panic("image store is required")
	}
	if stats == nil {
		panic("stats store is required")
	}
	if tools == nil {
		panic("tool runtime is required")
	}

	bot := &Bot{
		api:              api,
		llm:              llm,
		vision:           vision,
		extractor:        extractor,
		sanitizer:        sanitizer,
		stats:            stats,
		history:          history,
		me:               botInfo{},
		cfg:              cfg,
		ctx:              ctx,
		imageCache:       imageCache,
		logger:           logger,
		admin:            admin,
		tools:            tools,
		imageRecognition: imageRecognition,
		autoSummaryURLs:  newAutoSummaryTracker(autoSummaryMaxTrackedURLsPerChat),
	}

	// Each operation passes its own history window from its settings
	// snapshot; see llmcontext.WindowFor.
	bot.replyCtx = llmcontext.NewReplyBuilder(history, bot.hydrateMessagesWithImageDescriptions)

	return bot
}

// SetAdminUI wires the interactive admin UI adapter (app wiring; the hook is
// inert until then).
func (b *Bot) SetAdminUI(ui AdminUI) {
	b.adminUI = ui
}

// SetLiveStatus wires the provider of the /stats live history and alerts
// block (app wiring, before Run). It is called once per /stats request with
// the handler's context; nil keeps /stats to the general counters.
func (b *Bot) SetLiveStatus(fn func(context.Context) statistics.LiveStatus) {
	b.liveStatus = fn
}

// SetIdentity records the bot's own Telegram identity. App wiring passes the one
// verified at startup, before any history recorder is attached and before Run,
// which requires it: a reminder delivered while Run is still starting must stamp
// the real bot name, not an empty one.
func (b *Bot) SetIdentity(user *t.BotFullInfo) {
	b.meMu.Lock()
	defer b.meMu.Unlock()

	b.me = botInfoFromUser(user)
}

// identity returns the bot's identity for goroutines other than Run and the
// handlers it starts.
func (b *Bot) identity() botInfo {
	b.meMu.RLock()
	defer b.meMu.RUnlock()

	return b.me
}

// executionEventBus is the dispatcher contract the bot wiring needs:
// subscribing the live preview manager and publishing execution events
// from the reaction ingress. The concrete dispatcher from
// internal/execution satisfies it.
type executionEventBus interface {
	execution.Dispatcher
	execution.Subscriber
}

// SetExecutionDispatcher wires the execution event dispatcher: it
// subscribes the live preview manager and arms observational reaction
// event publication. It returns the manager's stop function (nil without
// a dispatcher): call it at shutdown before stopping the dispatcher
// itself, so preview workers are joined before any other event consumer
// goes away. Passing nil keeps previews off and reaction publication
// disabled.
func (b *Bot) SetExecutionDispatcher(dispatcher executionEventBus) func() {
	if dispatcher == nil {
		return nil
	}

	manager := newPreviewManager(b.ctx, b.api, b.logger, b.sendTypingUntil)
	manager.unsubscribe = dispatcher.Subscribe(manager)
	b.events = dispatcher
	b.previews = manager

	return manager.Stop
}

func (b *Bot) Run() error {
	logger := b.loggerFromContext(b.ctx)

	if b.identity().ID == 0 {
		logger.Error("cannot start without the bot identity")
		sentry.CaptureException(ErrNoIdentity)

		return ErrNoIdentity
	}

	b.enforceBotSettings(b.ctx)

	logger.Info("telegram bot identity",
		"id", b.me.ID,
		"username", b.me.Username,
		"first_name", b.me.FirstName,
		"is_bot", b.me.IsBot,
		"can_join_groups", b.me.CanJoinGroups,
		"can_read_all_group_messages", b.me.CanReadAllGroupMessages,
		"supports_inline_queries", b.me.SupportsInlineQueries)
	sentry.AddBreadcrumb(&sentry.Breadcrumb{
		Category: "telegram-api",
		Message:  "Bot ID: " + strconv.FormatInt(b.me.ID, 10),
		Level:    sentry.LevelInfo,
	})
	b.warnAboutPrivacyMode(b.ctx)

	// The update set is enumerated explicitly: with no allowed_updates list
	// Telegram uses its default set, which excludes message_reaction. Only
	// consumed types are requested — anything else was already ignored by
	// the route table. With non-nil params the timeout must be set
	// explicitly (telego applies its default only to nil params). Without a
	// buffer a batch the update gate holds stays unconfirmed, so Telegram
	// sends it again after a restart (docs/specs/history_service_integration.md §5).
	updates, err := b.api.UpdatesViaLongPolling(b.ctx, &t.GetUpdatesParams{
		Timeout:        longPollingTimeoutSeconds,
		AllowedUpdates: []string{t.MessageUpdates, t.CallbackQueryUpdates, t.MessageReactionUpdates},
	}, t.WithLongPollingBuffer(0))
	if err != nil {
		logger.Error("cannot get updates channel", "error", err)
		sentry.CaptureException(err)

		return ErrUpdatesChannel
	}

	src := b.availability
	if src == nil {
		src = state.AlwaysAvailable()
	}
	gate := newUpdateGate(updates, src, logger)
	b.gate.Store(gate)

	bh, err := th.NewBotHandler(b.api, gate.updates(), th.WithErrorHandler(b.handleUpdateError))
	if err != nil {
		logger.Error("cannot initialize bot handler", "error", err)
		sentry.CaptureException(err)

		return ErrHandlerInit
	}
	// Started only once the handler exists, so a failed initialization
	// leaves no gate running that could take an update.
	go gate.run(b.ctx)

	defer b.stopHandlers(logger, bh)

	logger.Debug("registering routes")
	b.registerRoutes(bh)
	logger.Debug("routes registered")

	if b.adminUI != nil {
		logger.Debug("syncing command menus")
		syncCtx, cancel := context.WithTimeout(b.ctx, startupCallTimeout)
		b.adminUI.SyncCommandMenus(syncCtx)
		cancel()
	}

	logger.Debug("starting bot handler")
	if err := bh.Start(); err != nil {
		logger.Error("cannot start bot handler", "error", err)
		sentry.CaptureException(err)

		return ErrHandlerStart
	}

	// Start also returns cleanly when the updates channel closes. Only the
	// application's own shutdown makes that expected; anything else leaves a
	// bot that no longer receives messages, so fail and let it be restarted.
	if b.ctx.Err() == nil {
		logger.Error("update polling stopped unexpectedly")
		sentry.CaptureException(ErrPollingStopped)

		return ErrPollingStopped
	}

	return nil
}

// registerRoutes wires the whole update pipeline in one explicit order.
// Route order is load-bearing: middlewares and handlers share one ordered
// list and the first matching terminal route stops the chain.
func (b *Bot) registerRoutes(bh *th.BotHandler) {
	commandForMe := b.commandForThisBot()

	// countRunningHandlers wraps every update's whole processing (see
	// shutdown.go). The update gate's catch-up release signal reaches the
	// handler context next, before any route can end the chain.
	bh.Use(b.countRunningHandlers)
	bh.Use(releaseUpdate)

	// Request and access control. The DM restriction gate runs before the
	// catalog so denied private messages leave no trace at all.
	bh.Use(b.requestLogger)
	bh.Use(b.publishIncomingMessage)
	bh.Use(b.dmAdminsOnlyGate)
	bh.Use(b.collectChatCatalog)
	bh.Use(b.accessGate)

	// Old messages: resolves the age once and drops the old messages the
	// routes below would end before the history; the rest are recorded and
	// stopped by answerableMessage.
	bh.Use(b.dropStaleCommand)

	// The interactive admin UI adapter registers its routes here (private
	// admin commands, callbacks, correlated replies, chat sharing) so every
	// administrative update terminates before the ephemeral-state
	// middlewares. Wired in Run when the adapter is present.
	if b.adminUI != nil {
		b.adminUI.RegisterRoutes(bh, b.me.ID, commandForMe)
	}

	// The Retry button of a failed scheduled task's notice. Like the admin
	// callbacks it ends the chain here: no history, no statistics.
	bh.HandleCallbackQuery(b.scheduledRetryHandler, th.CallbackDataPrefix(scheduledRetryPrefix))

	// Administrative commands: same handlers and authorization as before,
	// but registered before the ephemeral-state middlewares so they no
	// longer land in conversation history or ordinary request statistics.
	bh.HandleMessage(b.statsHandler, th.And(commandForMe, th.CommandEqual("stats")))
	bh.HandleMessage(b.resetHandler, th.And(commandForMe, th.CommandEqual("reset")))

	// Unknown commands are dropped before the conversation pipeline: a
	// typo'd command or a removed legacy admin command must never reach the
	// LLM, the history, or the request statistics.
	bh.HandleMessage(b.unknownCommandHandler, th.And(commandForMe, b.notAUserCommand()))

	// Ephemeral state. answerableMessage ends the chain for a repeated, not
	// recorded or old message, before the request statistics.
	bh.Use(b.chatHistory)
	bh.Use(b.answerableMessage)
	bh.Use(b.chatTypeStatsCounter)

	// Reactions on the bot's own messages. Reaction updates carry no Message
	// payload, so the shared middlewares above all no-op for them (including
	// the access gate) — the handler enforces the gate itself. Generic route
	// (instead of the typed HandleMessageReaction) so the envelope's
	// sequential UpdateID reaches the store for stale-update rejection.
	bh.Handle(b.messageReactionHandler, th.AnyMessageReaction())

	// User-facing commands.
	bh.HandleMessage(b.startHandler, th.And(commandForMe, th.CommandEqual("start")))
	bh.HandleMessage(b.summarizeHandler, th.And(commandForMe, th.Or(th.CommandEqual("summarize"), th.CommandEqual("s"))))
	bh.HandleMessage(b.helpHandler, th.And(commandForMe, th.CommandEqual("help")))

	// Conversational messages and image posts.
	bh.Handle(b.textMessageHandler, th.Or(th.AnyMessageWithText(), AnyMessageWithPhoto()))
}

func (b *Bot) textMessageHandler(ctx *th.Context, update t.Update) error {
	if update.Message == nil {
		return nil
	}
	message := *update.Message
	logger := b.handlerLogger(ctx)

	resolved, ok := b.resolveChatConfig(ctx.Context(), message)
	if !ok {
		logger.Debug("skipping message", "reason", "chat config resolution failed")

		return nil
	}

	conversational := b.isMentionOfMe(message) || b.isReplyToMe(message) || b.isPrivateWithMe(message)

	// The auto-summarizer is independent of the interactivity gate: it is
	// its own per-chat opt-in, so it must see messages that the interactivity
	// mode would ignore. Messages the bot already answers conversationally
	// are excluded to avoid double answers for the same link.
	if !conversational {
		b.maybeAutoSummarize(ctx, message, resolved)
	}

	// An explicit turn is a conversational message the interactivity gate
	// accepts. The explicit path and the proactive decision engine are
	// mutually exclusive: an accepted trigger never also reaches the engine,
	// and every non-explicit message goes through the proactive eligibility
	// gate instead — including conversational messages the mode rejected
	// (for example a reply to the bot under mentions_only, which the engine
	// path now evaluates proactively instead of dropping silently).
	explicitTurn := conversational && b.shouldProcessChatMessage(resolved, message)

	if explicitTurn {
		messageType := "private"
		if b.isMentionOfMe(message) {
			messageType = "mention"
		} else if b.isReplyToMe(message) {
			messageType = "reply"
		}
		logger.Info("processing message", "message_type", messageType)
		b.processMention(ctx, message, resolved)

		return nil
	}

	if !b.shouldEvaluateParticipation(resolved, message) {
		logger.Debug("skipping message", "reason", "not eligible for proactive participation")

		return nil
	}

	// No per-message trace here: proactive participation must not log
	// identifiers that link a decision to a conversation or message. The
	// queued task logs content-free failure classes only.
	b.evaluateProactiveParticipation(ctx.Context(), message)

	return nil
}

func (b *Bot) processMention(reqCtx *th.Context, message t.Message, resolved adminconfig.ResolvedChatConfig) {
	b.stats.Mention()

	// Explicit turns keep the historical behavior on every policy: previews
	// on, user-facing error fallbacks, text delivered and recorded, the
	// full tool registry.
	b.runConversationTurn(
		b.handlerContext(reqCtx),
		message,
		b.getMessageDataFromRequestContextOrCreate(reqCtx, message, true, resolved),
		resolved,
		turnOptions{
			trigger:        b.replyTriggerKind(message),
			errorPolicy:    explicitErrors,
			delivery:       deliverAndRecord,
			withPreview:    true,
			typingFallback: true,
		})
}

func (b *Bot) replyTriggerKind(message t.Message) llmcontext.TriggerKind {
	switch {
	case b.isMentionOfMe(message):
		return llmcontext.TriggerMention
	case b.isReplyToMe(message):
		return llmcontext.TriggerReply
	default:
		return llmcontext.TriggerPrivate
	}
}
