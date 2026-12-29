package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"

	"telegram-ollama-reply-bot/internal/adminconfig"
	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/buildinfo"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/content/fetch"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/httpserver"
	"telegram-ollama-reply-bot/internal/imagegen"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/mcp"
	psqlite "telegram-ollama-reply-bot/internal/persistence/sqlite"
	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/statistics/pngreport"
	"telegram-ollama-reply-bot/internal/stickers"
	"telegram-ollama-reply-bot/internal/support/errreport"
	"telegram-ollama-reply-bot/internal/support/httpclient"
	"telegram-ollama-reply-bot/internal/support/markdown"
	"telegram-ollama-reply-bot/internal/support/modelcaps"
	"telegram-ollama-reply-bot/internal/support/secretscrub"
	adminui "telegram-ollama-reply-bot/internal/telegram/adminui"
	"telegram-ollama-reply-bot/internal/telegram/bot"
	"telegram-ollama-reply-bot/internal/telegram/reactionavailability"
	"telegram-ollama-reply-bot/internal/telegram/transport"
	"telegram-ollama-reply-bot/internal/tooluse"
	"telegram-ollama-reply-bot/internal/vision"
	"telegram-ollama-reply-bot/internal/web"
	"time"

	"github.com/getsentry/sentry-go"
	tg "github.com/mymmrac/telego"
)

// ErrTelegramConnect reports a failed Telegram API identity check. The
// underlying transport error is never retained: telego's request errors embed
// the full API URL, which carries the bot token in its path.
var ErrTelegramConnect = errors.New("cannot connect to telegram api")

// modelResolver adapts operator-managed settings to llm.ModelResolver: chat
// resolves per chat, summarize and image recognition are global-only
// features whose values are the same for every chat. Unknown features have
// no runtime override and resolve as unset.
type modelResolver struct {
	admin *adminconfig.Service
}

func (r modelResolver) ResolveModel(ctx context.Context, feature llm.Feature, chatID int64) (string, error) {
	resolved, err := r.admin.ResolveChatConfig(ctx, chatID)
	if err != nil {
		return "", err
	}

	switch feature {
	case llm.FeatureChat:
		return resolved.ChatModel, nil
	case llm.FeatureSummarize:
		return resolved.SummarizeModel, nil
	case llm.FeatureImageRecognition:
		return resolved.ImageRecognitionModel, nil
	default:
		return "", nil
	}
}

// decisionPersonaSource renders the decision context's persona through the
// ordinary admin prompt path: the full effective character prompt the
// generation turns use, from the persona the operation captured at start.
// The generation model passed in comes from the operation snapshot, so any
// model-identity reference in the persona describes the generation
// character. Proactive operations without a chat model never start, so the
// model is always set here. The compact context
// stays empty — the decision state already carries the conversation as
// bounded history — and the tool-policy section states that no tools exist
// in a decision.
type decisionPersonaSource struct {
	prompts *llm.AdminPromptRenderer
}

// decisionPersonaToolPolicy renders the chat template's tool-policy section
// for decision contexts: the decision backend receives no tools, and the
// persona must not advertise any.
const decisionPersonaToolPolicy = "No tools are available in this context."

func (s decisionPersonaSource) DecisionPersona(ctx context.Context, chatID int64, generationModel string, settings interactivity.PersonaSettings) (string, error) {
	return s.prompts.RenderCapturedChatSystemPrompt(ctx, llm.CapturedPersona{
		TemplateBody:            settings.TemplateBody,
		Language:                settings.Language,
		Gender:                  settings.Gender,
		CharacterName:           settings.CharacterName,
		ImageRecognitionEnabled: settings.ImageRecognitionEnabled,
	}, chatID, generationModel, "", decisionPersonaToolPolicy)
}

// CapturePersonaTemplate resolves the chat prompt template body of the
// operation snapshot: the body the decision persona renders from and the
// action turn renders from, identical even if the template changes in
// between.
func (s decisionPersonaSource) CapturePersonaTemplate(ctx context.Context, chatID int64) (string, error) {
	return s.prompts.ChatPromptBody(ctx, chatID)
}

// verifyStartupModels checks that every selected feature model is offered
// by the service that will actually serve it. The main service always
// covers chat and summarize. The image-recognition model is added to the
// main check when recognition shares the conversational connection (image
// is nil), checked against the separately configured image service when
// one exists, and not checked at all when imageCheck is false — disabled
// recognition or a model-free recognizer must not require an unused model.
// An unset or unserved model is reported as false in the result; only a
// failed model list or settings read is an error.
func verifyStartupModels(ctx context.Context, main, image *llm.Service, imageCheck bool) (map[string]bool, error) {
	features := []llm.Feature{llm.FeatureChat, llm.FeatureSummarize}

	if !imageCheck {
		return main.HasModelsFor(ctx, features...)
	}

	if image == nil {
		return main.HasModelsFor(ctx, append(features, llm.FeatureImageRecognition)...)
	}

	result, err := main.HasModelsFor(ctx, features...)
	if err != nil {
		return nil, err
	}
	imageResult, err := image.HasModelsFor(ctx, llm.FeatureImageRecognition)
	if err != nil {
		return nil, err
	}
	for feature, available := range imageResult {
		result[feature] = available
	}

	return result, nil
}

// reportMissingModels warns about every feature whose model is not
// selected or not served, and reports whether any was. A missing model does
// not stop the boot: the admin picks one in the menu, and until then the
// feature replies that no model is selected or stays quiet.
func reportMissingModels(result map[string]bool, logger *slog.Logger) bool {
	missing := make([]string, 0, len(result))
	for feature, available := range result {
		if !available {
			missing = append(missing, feature)
		}
	}
	if len(missing) == 0 {
		return false
	}
	slices.Sort(missing)

	logger.Warn(
		"models are not selected or not served by the backend: select them in the admin menu (🤖 Models)",
		"missing", missing,
	)
	sentry.CaptureMessage("Not all models are available")

	return true
}

// authProbeTimeout bounds one startup credential probe. It must stay well
// under a tolerable boot delay while allowing slow providers to answer.
const authProbeTimeout = 15 * time.Second

// authValidator probes external-service credentials with a minimal real API
// call. Implemented optionally by the search backends and the MiniMax
// recognizer; plain interfaces stay untouched.
type authValidator interface {
	ValidateAuth(ctx context.Context) error
}

// verifyRecognizerAuth validates an image recognizer's credentials when it
// implements authValidator. A rejected key (ErrRecognizerAuth) is a
// definitive misconfiguration and returns an error, which turns that
// recognizer off; any other probe failure is transient (the probe call
// itself may fail for reasons unrelated to the key) and only logs —
// recognition may still work at runtime.
func verifyRecognizerAuth(ctx context.Context, recognizer vision.Recognizer, logger *slog.Logger) error {
	validator, ok := recognizer.(authValidator)
	if !ok {
		return nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, authProbeTimeout)
	defer cancel()

	err := validator.ValidateAuth(probeCtx)
	if err == nil {
		return nil
	}
	if errors.Is(err, vision.ErrRecognizerAuth) {
		return err
	}

	logger.Error("image recognizer auth validation failed, continuing", "recognizer", recognizer.Name(), "error", err)

	return nil
}

// verifySearcherAuth validates the credentials of the selected search
// providers that have a key, when the searcher implements authValidator.
// Definitive rejections (auth failed, credits exhausted) return an error to
// abort the boot; transient failures only log, and a searcher without a
// validator (or none, when search is off) is skipped.
func verifySearcherAuth(ctx context.Context, searcher search.Searcher, logger *slog.Logger) error {
	if searcher == nil {
		return nil
	}

	validator, ok := searcher.(authValidator)
	if !ok {
		return nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, authProbeTimeout)
	defer cancel()

	err := validator.ValidateAuth(probeCtx)
	if err == nil {
		return nil
	}
	if provider.IsDefinitiveRejection(err) {
		return err
	}

	logger.Error("search provider auth validation failed, continuing", "error", err)

	return nil
}

// pollingMonitorInterval is how often a stuck Telegram poll is looked for.
const pollingMonitorInterval = time.Minute

// contentFetchOptions maps the fetch configuration to the fetcher's options.
func contentFetchOptions(cfg config.ContentFetchConfig) fetch.Options {
	return fetch.Options{
		DenyDomains:          cfg.DenyDomains,
		DenyCIDRs:            cfg.DenyCIDRs,
		DisableProxyDNSCheck: !cfg.ProxyDNSCheck,
	}
}

func Run(ctx context.Context) (runErr error) {
	// Bootstrap scrubbing: a failed config.Load returns before the full
	// registry exists, and main prints the escaping error to plain stderr.
	// The environment-derived subset registers the credentials Load would
	// have, so a failed boot cannot echo them either. Both deferred scrubs
	// run on the way out (last installed first); scrubbing is idempotent.
	bootstrapScrubber := secretscrub.New(bootstrapEnvSecrets())
	defer func() {
		runErr = scrubFatalError(bootstrapScrubber, runErr)
	}()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// The scrubber is built before any logging or telemetry exists, so every
	// sink — log records, Sentry events, HTTP client errors — is covered
	// from the first line of output onward.
	scrubber := newSecretScrubber(cfg)

	// The process-exit diagnostic is printed by main outside every scrubbed
	// sink (plain stderr), so the error escaping Run is scrubbed here before
	// it gets there. Chain identity is irrelevant at the process boundary:
	// main only prints the message and exits.
	defer func() {
		runErr = scrubFatalError(scrubber, runErr)
	}()

	// The log level is a runtime setting: the process starts at info and
	// switches to the stored level as soon as the store is open, before the
	// Telegram identity check.
	logManager, err := logging.NewManager(logging.Options{
		Level:      adminconfig.LogLevelInfo,
		SetDefault: true,
		Scrubber:   scrubber,
	})
	if err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}
	logger := logManager.Logger("app")
	logger.Info("starting app", "app", buildinfo.AppName, "version", buildinfo.Version)
	warnIfRoot(logger, os.Geteuid)

	if cfg.Sentry.DSN != "" {
		logger.Debug("initializing sentry")

		err = sentry.Init(sentry.ClientOptions{
			Dsn:              cfg.Sentry.DSN,
			AttachStacktrace: true,
			BeforeSend:       newSentryBeforeSend(scrubber),
		})
		if err != nil {
			logger.Error("sentry initialization failed", "error", err)
		} else {
			logger.Info("sentry enabled")
			defer sentry.Flush(2 * time.Second)
		}
	} else {
		logger.Info("sentry disabled")
	}

	// The HTTP listener serves /healthz and, once something is mounted, the
	// web UI. It is off without HTTP__LISTEN_ADDR. It starts as early as the
	// logger and Sentry exist, so that a bot stuck in startup answers
	// `starting` instead of nothing and a bind failure is the first startup
	// error, not the last. The stop is deferred: every return below stops
	// it. The server can be mounted on at any later point. Once the history
	// backend is open, it reports `paused` while the update gate is closed.
	startedAt := time.Now()

	var (
		httpServer *httpserver.Server
		httpHealth *httpserver.Health
		stopHTTP   = func() {}
	)
	if cfg.HTTP.ListenAddr != "" {
		httpHealth = &httpserver.Health{}
		httpServer = httpserver.New(cfg.HTTP.ListenAddr, httpHealth, logManager.Logger("http"))
		stopHTTP, err = serveHTTP(ctx, httpServer, logManager.Logger("http"))
		if err != nil {
			logger.Error("failed to start http listener", "error", err)
			sentry.CaptureException(err)

			return err
		}
		// stopHTTP is also called on the normal path, right after the bot
		// returns, so that nothing the listener serves touches a
		// half-drained bot; it is idempotent.
		defer func() { stopHTTP() }()
	}

	transport.LogNetworkRouting(logger, cfg)

	// Telegram identity is resolved before any wiring that needs it: the bot
	// handle is baked into the prompt renderer below, and bot.Run works with
	// this same identity.
	pollingHealth := transport.NewPollingHealth(logManager.Logger("telegram/transport"), bot.PollRequestTimeout)
	telegramHTTP := transport.NewHTTPClient(pollingHealth)
	telegramAPI, err := tg.NewBot(cfg.Bot.Telegram.Token, tg.WithLogger(bot.NewLogger(
		logManager.Logger("telegram/bot").With("source", "telego"),
		cfg.Bot.Telegram.Token,
	)), tg.WithAPICaller(transport.NewPollingCaller(
		telegramHTTP,
		bot.PollRequestTimeout,
		pollingHealth,
	)))
	if err != nil {
		logger.Error("telegram api initialization failed", "error", err)
		sentry.CaptureException(err)

		return err
	}

	// The store opens before the Telegram identity check so the stored log
	// level applies to it: a bot that cannot reach Telegram can still be
	// investigated at debug.
	persistentStore, err := psqlite.Open(ctx, cfg.Persistence.StorePath, logManager.Logger("persistence/sqlite"),
		psqlite.WithMigrationEnviron(os.Environ()))
	if err != nil {
		reportStoreOpenFailure(logger, err)

		return err
	}
	defer func() { _ = persistentStore.Close() }()
	// Reported after the migration has logged which variables it imported.
	warnAboutUnreadEnv(os.Environ(), logger)

	adminService := adminconfig.NewService(persistentStore, adminconfig.BuiltinTemplates{
		adminconfig.PromptFeatureChat:             llm.DefaultChatPromptTemplate,
		adminconfig.PromptFeatureSummarize:        llm.DefaultSummarizePromptTemplate,
		adminconfig.PromptFeatureImageRecognition: llm.DefaultImageRecognitionPromptTemplate,
	}, llm.ValidatePromptTemplate)
	adminService.OnGlobalSettingChanged(followLogLevel(ctx, adminService, logManager, logger))

	// Named custom interaction profiles (#163): the catalog caches them for
	// the decision engine and reloads after every profile write.
	profileCatalog := interactivity.NewCatalog(persistentStore, logManager.Logger("interactivity"))
	if err := profileCatalog.Reload(ctx); err != nil {
		return fmt.Errorf("load custom interaction profiles: %w", err)
	}
	adminService.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)
	adminconfig.RegisterProfileCatalog(profileCatalog)
	adminService.OnProfilesChanged(profileCatalog.Reload)
	// A reload that failed twice leaves the engine on the old profiles; the
	// error is a store failure and carries no profile content.
	adminService.OnProfilesReloadFailed(errreport.Capture)

	// The audit log is durable operator data kept for audit_retention_days;
	// the pruner trims it at start and daily. It is joined before the store
	// closes, and stops with the runtime context or when Run returns.
	auditService := audit.NewService(persistentStore, nil)
	// A failed audit write reaches Sentry as an action and a reason, never values.
	auditService.SetFailureReporter(errreport.Capture)
	adminService.SetLogger(logManager.Logger("adminconfig"))
	adminService.SetAuditRecorder(auditService)
	auditPruneCtx, stopAuditPruner := context.WithCancel(ctx)
	auditPrunerDone := make(chan struct{})
	go func() {
		defer close(auditPrunerDone)
		runAuditPruner(auditPruneCtx, auditService, adminService, auditPruneInterval, logManager.Logger("audit"))
	}()
	defer func() {
		stopAuditPruner()
		<-auditPrunerDone
	}()

	botUser, err := verifyTelegramIdentity(ctx, telegramAPI, logger, startupIdentityPolicy(telegramHTTP.CloseIdleConnections))
	if err != nil {
		// A shutdown signal during the check is not a failure to report.
		if !errors.Is(err, context.Canceled) {
			sentry.CaptureException(err)
		}

		return err
	}

	// The operator-curated sticker catalog is restored all-or-nothing before
	// any consumer (admin UI, model tools) exists: a corrupt persisted row
	// aborts boot rather than advertising a partial or unvalidated catalog.
	stickerService := stickers.NewService(
		stickerCatalogStore{store: persistentStore},
		telegoStickerFetcher{api: telegramAPI},
		logManager.Logger("stickers"),
		stickers.WithFileDownloader(telegoStickerFiles{api: telegramAPI, client: newStickerFileClient()}),
	)
	stickerService.SetAuditRecorder(auditService)
	if err := stickerService.Load(ctx); err != nil {
		logger.Error("failed to restore sticker catalog", "error", err)
		sentry.CaptureException(err)

		return err
	}

	prompts := llm.NewAdminPromptRenderer(adminService, botUser.Username)

	resolver := modelResolver{admin: adminService}

	// System One decision backend: the client is shared by the admin UI model
	// picker (and, later in the wiring, the interaction engine and decision
	// tools). Without its own endpoint it uses the main LLM connector, and
	// stays idle until a decision model is selected.
	systemOneClient, err := newSystemOneClient(cfg, logManager.Logger("systemone"))
	if err != nil {
		logger.Error("failed to initialize system one client", "error", err)
		sentry.CaptureException(err)

		return err
	}

	// One scrubbing doer shared by both LLM services: go-openai is the only
	// consumer that accepts an injectable client interface, so its transport
	// errors (which would otherwise embed URLs) are scrubbed at the source.
	llmHTTP := secretscrub.WrapDoer(scrubber, httpclient.New())

	llmc, err := llm.NewService(cfg.LLM, prompts, resolver, llmHTTP, logManager.Logger("llm"))
	if err != nil {
		logger.Error("failed to initialize llm service", "error", err)
		sentry.CaptureException(err)

		return err
	}

	// Image-recognition wiring: every recognizer this deployment can serve is
	// built, and each operation uses the one its settings select
	// (image_recognizer). The OpenAI-compatible recognizer either shares the
	// conversational service or gets a dedicated endpoint; MiniMax VLM is
	// model-free and needs its API key. Construction errors (bad URL) refuse
	// the boot with config-path-naming errors, mirroring llm.NewService; a
	// MiniMax key its probe rejects only turns MiniMax off.
	var imageLLM *llm.Service

	imageEndpoint := ""
	compatRecognizer := vision.NewOpenAIRecognizer(llmc, resolver)
	if cfg.LLM.ImageRecognition.OpenAICompat.BaseURL != "" {
		imageCfg := cfg.LLM
		imageCfg.Backends.OpenAICompat = config.OpenAICompatBackendConfig{
			BaseURL:  cfg.LLM.ImageRecognition.OpenAICompat.BaseURL,
			APIToken: cfg.LLM.ImageRecognition.OpenAICompat.APIToken,
		}

		imageLLM, err = llm.NewService(imageCfg, prompts, resolver, llmHTTP, logManager.Logger("llm/image"))
		if err != nil {
			logger.Error("failed to initialize image llm service", "error", err)
			sentry.CaptureException(err)

			return err
		}

		compatRecognizer = vision.NewOpenAIRecognizer(imageLLM, resolver)
		imageEndpoint = "dedicated endpoint"
	}

	var minimaxRecognizer vision.Recognizer
	if cfg.LLM.ImageRecognition.MiniMaxVLM.APIKey != "" {
		minimax, err := vision.NewMiniMaxRecognizer(
			cfg.LLM.ImageRecognition.MiniMaxVLM.BaseURL,
			cfg.LLM.ImageRecognition.MiniMaxVLM.APIKey,
			cfg.LLM.ImageRecognition.MiniMaxVLM.Timeout,
			logManager.Logger("vision/minimax"),
		)
		if err != nil {
			logger.Error("failed to initialize minimax vlm recognizer", "error", err)
			sentry.CaptureException(err)

			return err
		}

		minimaxRecognizer = minimax
	}

	// The MiniMax key is only exercised by its probe here: the model listing
	// below already validates the chat/image LLM tokens.
	recognizers := newRecognizerSet(ctx, compatRecognizer, minimaxRecognizer, logger)
	adminService.SetRecognizerAvailability(recognizers.has)

	visionService := vision.NewService(
		recognizers.available,
		prompts,
		cfg.LLM.ImageRecognition.MaxImageBytes,
		logManager.Logger("vision"),
	)

	// The global settings at boot: the startup checks below look at what is
	// selected now; every operation later reads its own snapshot.
	bootConfig, err := adminService.ResolveChatConfig(ctx, 0)
	if err != nil {
		logger.Warn("cannot read the settings for the startup checks, using defaults", "error", err)
		bootConfig = adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}
	}
	recognizers.warnIfUnavailable(bootConfig.Runtime, logger)
	logger.Info(
		"selected llm models",
		"backend", config.LLMBackendOpenAICompat,
		"chat_model", bootConfig.ChatModel,
		"summarize_model", bootConfig.SummarizeModel,
		"image_recognizer", bootConfig.Runtime.ImageRecognizer,
		"image_model", bootConfig.ImageRecognitionModel,
	)

	logger.Debug("checking models availability")

	// The image-recognition model is only checked while global recognition
	// is on with a recognizer that routes through one (the model-free
	// MiniMax route must not require an unused image LLM model), and it is
	// checked against the connection that will actually serve it.
	imageModelCheck := bootConfig.ImageRecognitionEnabled && visionService.RequiresModel(bootConfig.Runtime.ImageRecognizer)

	modelResult, err := verifyStartupModels(ctx, llmc, imageLLM, imageModelCheck)
	if err != nil {
		return fmt.Errorf("cannot check the models: %w", err)
	}
	if !reportMissingModels(modelResult, logger) {
		logger.Info("all selected models are available")
	}

	// The fetch limits and extractor order are runtime settings applied per
	// request; only the network policy is fixed here.
	contentFetcher, err := fetch.New(contentFetchOptions(cfg.Content.Fetch), logManager.Logger("content/fetch"))
	if err != nil {
		logger.Error("failed to initialize content fetcher", "error", err)
		sentry.CaptureException(err)

		return err
	}

	extractBackends, err := extractor.NewAllBackends(logManager.Logger("content/extractor"))
	if err != nil {
		logger.Error("failed to initialize extraction backends", "error", err)
		sentry.CaptureException(err)

		return err
	}

	ext := extractor.NewPipeline(contentFetcher, extractBackends, logManager.Logger("content/extractor"))
	// Every provider with an API key is built; each request uses the ones
	// the search_providers setting lists. The boot probe covers the
	// providers selected now that have a key; one that rejects its key is
	// skipped with a warning until the key is fixed and the bot restarts.
	searchRouter := search.NewRouter(cfg.Providers, httpclient.New(), logManager.Logger("content/search"))
	rejectedSearch := probeSearchProviders(ctx, searchRouter, bootConfig.Runtime.SearchProviders, logger)
	// adminDeployment is what this deployment cannot offer, read by every
	// admin UI: hidden settings, unusable options with their reasons, and the
	// recognizer endpoint.
	adminDeployment := adminconfig.Deployment{ImageRecognitionEndpoint: imageEndpoint}
	// Providers without an API key are shown as unavailable; with none at
	// all, the web search settings would be no-ops and are hidden.
	searchSource := searchWiring(searchRouter, rejectedSearch, &adminDeployment)
	// One deferred cleanup stops what is created around the history backend
	// on every exit path: the outbox's final flush, the monitor, the alerter,
	// the dispatcher, then the stores. It runs after the statistics persister
	// and the tool runtime (deferred later) and before Sentry's flush.
	shutdown := &historyShutdown{logger: logger}
	defer shutdown.close(ctx)

	// Execution event dispatcher: publishes run/tool lifecycle and chat
	// interaction events to in-process subscribers (the live preview
	// renderer, the admin UI menu re-creation). Nothing is persisted; no
	// authoritative result depends on it. Created before the alerter and the
	// services that publish through the event-wrapped Telegram sender below.
	dispatcher := execution.NewDispatcher(execution.DispatcherConfig{QueueSize: 256}, logManager.Logger("execution"))
	dispatcher.Start(ctx)
	shutdown.dispatcher = dispatcher

	// Admin alerts go out through their own Telegram client. The alerter and
	// the operational sources exist for both backends; the history ones only
	// for the remote one.
	alerter, err := newHistoryAlerter(cfg, scrubber, logManager, dispatcher)
	if err != nil {
		logger.Error("admin alerts initialization failed", "error", err)
		sentry.CaptureException(err)

		return err
	}
	shutdown.alerter = alerter
	alerts := &historyAlerts{alerter: alerter, logger: logger, capture: captureSentryMessage}
	ops, err := newOperationalAlerts(alerter, time.Now)
	if err != nil {
		logger.Error("operational alerts registration failed", "error", err)
		sentry.CaptureException(err)

		return err
	}
	// The monitor and the outbox outlive ctx, to the final flush; from the
	// shutdown signal on, the daemon going away and failing operations raise
	// nothing.
	context.AfterFunc(ctx, alerts.beginShutdown)
	context.AfterFunc(ctx, ops.beginShutdown)
	if !hasAlertRecipients(cfg.Bot.AdminIDs) {
		logger.Warn("no administrators configured: admin alerts go only to logs and Sentry")
	}
	// The boot probe of the search providers ran before the alerter existed.
	ops.searchRejectedAtBoot(len(rejectedSearch))
	searchRouter.SetObserver(ops.searchOutcome)
	if cfg.State.Backend == config.StateBackendRemote {
		if err := registerHistoryAlerts(alerter); err != nil {
			logger.Error("history alerts registration failed", "error", err)
			sentry.CaptureException(err)

			return err
		}
	}

	// Conversation history and the image cache. The remote backend asks the
	// daemon first and starts paused when it cannot be reached. The deferred
	// cleanup lets the stores outlive the participation drain and the final
	// flushes.
	backend, err := openStateStores(ctx, cfg, logManager, startupHelloPolicy(), stateHooks{
		OnChange:      alerts.onChange,
		OnEpochChange: alerts.onEpochChange,
	})
	if err != nil {
		// A shutdown signal during the wait is not a failure to report.
		if !errors.Is(err, context.Canceled) {
			sentry.CaptureException(err)
		}

		return err
	}
	shutdown.backend = backend
	conversations, images := backend.conversations, backend.images

	sanitizer := markdown.NewTgMarkdownV2Sanitizer()

	// Telegram sends that can land in a chat the bot serves are wrapped so
	// every visible message publishes MessageSent: reminders delivered into
	// admin DMs, and the model-authored poll/quiz/dice actions.
	eventAPI := &eventPublishingBot{api: telegramAPI, events: dispatcher}

	// Reminder delivery respects the access policy. Admin DMs are always
	// deliverable (positive chat IDs are private chats; only admin-owned ones
	// are exempt), ordinary chats go through the same decision as messages.
	reminderService := reminders.NewService(ops.reminderStore(persistentStore), eventAPI, cfg.Bot.AdminIDs, func(ctx context.Context, chatID int64) (bool, error) {
		if chatID > 0 && slices.Contains(cfg.Bot.AdminIDs, chatID) {
			return true, nil
		}

		allowed, err := adminService.ShouldAllowChat(ctx, chatID, false)
		ops.database(ctx, databasePartAccessCheck, err)

		return allowed, err
	}, logManager.Logger("reminders"))
	reminderService.AttachDeliveryRejectedNotifier(ops.reminderDeliveryRejected)
	// Admin schedule actions (pause, resume, remove) are audited (#117).
	reminderService.SetAuditRecorder(auditService)
	// The scheduler runs scheduled tasks, which use the bot, the previews and
	// the stores: shutdown joins it (joinScheduler) while they are alive. It is
	// stopped through its own context, so an exit of the bot without a signal
	// stops it too.
	schedulerCtx, stopScheduler := context.WithCancel(ctx)
	defer stopScheduler()
	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		if err := reminderService.Run(schedulerCtx); err != nil {
			logger.Error("reminder scheduler exited with error", "error", err)
			sentry.CaptureException(err)
			if schedulerCtx.Err() == nil {
				ops.schedulerStopped()
			}
		}
	}()
	mcpManager, err := mcp.NewFromConfig(ctx, cfg.MCP, logManager.Logger("mcp"))
	if err != nil {
		logger.Error("failed to initialize mcp manager", "error", err)
		sentry.CaptureException(err)

		return err
	}

	tools := tooluse.New(
		llmc,
		conversations,
		ext,
		searchSource,
		eventAPI,
		reminderService,
		logManager.Logger("tooluse"),
		tooluse.Config{
			BotIdentity: botIdentityFromUser(botUser),
			Dispatcher:  dispatcher,
		},
	)
	tools.AttachReactionAvailability(reactionavailability.New(telegramAPI, logManager.Logger("reactionavailability")))
	tools.AttachStickerCatalog(stickerService)
	// The feed tools share the article path's fetcher (same SSRF policy and
	// runtime fetch limits); the content kind is chosen per call.
	tools.AttachFeedFetcher(contentFetcher)
	// Image generation gets its own HTTP client (separate connection pool)
	// behind the secret-scrubbing transport; a disabled feature yields a nil
	// service and the tool stays unregistered.
	imageGenerator, err := imagegen.NewFromConfig(
		cfg.ImageGeneration,
		secretscrub.WrapDoer(scrubber, httpclient.New()),
		logManager.Logger("imagegen"),
	)
	if err != nil {
		logger.Error("failed to initialize image generation", "error", err)
		sentry.CaptureException(err)

		return err
	}
	attachImageGeneration(tools, imageGenerator)
	logImageGenerationConfig(logger, cfg)
	tools.AttachMCP("mcp", mcpManager)
	statsCollector := statistics.NewCollector(statistics.Config{
		RubricVersion: interactivity.RubricVersion,
	})
	// LLM request metrics (#194): every generation request of the main and
	// the dedicated image service, and every System One decision, feeds the
	// collector's LLM dataset. The observed System One client is shared by
	// the decision tools and the interaction engine.
	connectLLMMetrics(statsCollector, llmc, imageLLM)
	// The one observer slot of the main service also feeds the alert on a
	// failing chat model (#230).
	llmc.SetObserver(ops.llmObserver(statsCollector))
	systemOneDecisions := observedSystemOne{inner: systemOneClient, observer: statsCollector}
	// Decision tools are registered statically when the System One backend
	// is configured; their per-turn availability additionally requires an
	// effective System One model from the operation snapshot.
	if systemOneClient.Configured() {
		tools.AttachDecisionTools(systemOneDecisions)
	}
	defer tools.Close()
	// Persistent statistics datasets are restored synchronously before any
	// producer (bot handlers, admin UI) can record, and flushed on a ticker.
	// The persister is stopped before the store closes: it is deferred after
	// the store's defer, so LIFO runs it first on every exit path. The
	// ordinary shutdown path below stops it explicitly after every producer
	// has been joined.
	statsPersister := newStatisticsPersister(statistics.PersisterConfig{
		Store:  statisticsSnapshotStore{store: persistentStore},
		Logger: logManager.Logger("statistics/persistence"),
		Report: func(err error) { sentry.CaptureException(err) },
		Health: func(dataset string, err error) {
			ops.database(context.Background(), "statistics:"+dataset, err)
		},
	}, statsCollector)
	if err := statsPersister.Restore(ctx); err != nil {
		logger.Error("failed to restore persistent statistics", "error", err)
		sentry.CaptureException(err)

		return err
	}
	statsPersister.Start(ctx)
	defer func() { _ = statsPersister.Stop() }()
	botService := bot.NewBot(
		ctx,
		telegramAPI,
		llmc,
		visionService,
		ext,
		sanitizer,
		conversations,
		images,
		statsCollector,
		cfg.Bot,
		adminService,
		tools,
		logManager.Logger("telegram/bot"),
		bot.ImageRecognitionSettings{
			MaxImageBytes: cfg.LLM.ImageRecognition.MaxImageBytes,
		},
	)

	// The bot works with the identity verified at startup. It is set before the
	// scheduler or the tools can record a bot message, and before Run.
	botService.SetIdentity(botUser)
	botService.SetDatabaseHealth(func(op string, err error) {
		// The bot reports no cancelled update, so the context says nothing.
		ops.database(context.Background(), op, err)
	})
	// The update gate follows the history availability; reactions held for a
	// queued bot message are replayed once the outbox stores it.
	botService.SetAvailability(backend.availability)
	if backend.outbox != nil {
		backend.outbox.SetOnCommitted(botService.OnHistoryCommitted)
	}
	// One live status provider serves /stats and the admin Statistics screen
	// for both backends: each render computes the history and alerts block
	// afresh; it is never persisted or exported.
	liveStatus := newLiveStatus(liveStatusSources{
		backend:    backend,
		gate:       botService.GateStats,
		oldSkipped: botService.OldMessagesSkipped,
		alerts:     alerter.Snapshot,
	})
	botService.SetLiveStatus(liveStatus)

	// Interactive admin UI: controller (sessions, screens) plus the Telegram
	// adapter that renders it. Ephemeral by design — sessions and pendings
	// live in memory only. Model pickers discover from the backend actually
	// serving each feature: the main service for chat/summarize, the
	// dedicated image service when one is configured (else the shared
	// connection), the System One client when the decision backend is
	// configured, the image generation connection when generation is on. Each
	// list is narrowed to the models that may serve its feature. The image
	// model setting is hidden while the model-free MiniMax recognizer is
	// selected, and a recognizer this deployment cannot serve is shown as
	// unavailable.
	var controllerOpts []core.ControllerOption
	imageDiscovery := imageLLM
	if imageDiscovery == nil {
		imageDiscovery = llmc
	}
	// Generation, summarize, and image pickers discover from their serving
	// backends regardless of the decision backend: the optional System One
	// client contributes only its own provider (an untyped nil when
	// unconfigured — that field's picker falls back to manual entry).
	var systemOneDiscovery core.ModelDiscovery
	if systemOneClient.Configured() {
		systemOneDiscovery = purposeDiscovery{lister: systemOneClient, purpose: modelcaps.Decisions}
	}
	chatDiscovery := purposeDiscovery{lister: llmc, purpose: modelcaps.Chat}
	visionDiscovery := purposeDiscovery{lister: imageDiscovery, purpose: modelcaps.Vision}
	controllerOpts = append(controllerOpts, core.WithModelDiscovery(chatDiscovery, visionDiscovery, systemOneDiscovery))
	// The web settings pages suggest models from the same providers.
	var imageGenDiscovery core.ModelDiscovery
	if imageGenerator != nil {
		imageGenCfg := cfg.LLM
		imageGenCfg.Backends.OpenAICompat = config.OpenAICompatBackendConfig{
			BaseURL:  cfg.ImageGeneration.OpenAICompat.BaseURL,
			APIToken: cfg.ImageGeneration.OpenAICompat.APIToken,
		}
		// Listing only: generation requests stay with the imagegen backend.
		imageGenModels, err := llm.NewService(imageGenCfg, prompts, resolver, llmHTTP, logManager.Logger("llm/imagegen"))
		if err != nil {
			logger.Error("failed to initialize image generation model list", "error", err)
			sentry.CaptureException(err)

			return err
		}
		imageGenDiscovery = purposeDiscovery{lister: imageGenModels, purpose: modelcaps.ImageGeneration}
		controllerOpts = append(controllerOpts, core.WithImageGenerationDiscovery(imageGenDiscovery))
	}
	controllerOpts = append(controllerOpts, core.WithPrivacyModeCheck(botService.PrivacyModeBlocksParticipation))
	// The profile picker lists the custom profiles and re-checks a pick against the catalog.
	controllerOpts = append(controllerOpts, core.WithProfileCatalog(profileCatalog))
	controllerOpts = append(controllerOpts, core.WithLiveStatus(liveStatus))
	controllerOpts = append(controllerOpts, core.WithStickerAdmin(stickerService))
	controllerOpts = append(controllerOpts, core.WithStatsReport(pngreport.Render), core.WithToolStatsReport(pngreport.RenderTools), core.WithStatsPersistence(statsPersister))
	recognizers.markUnavailable(&adminDeployment)
	// Image generation settings hide the same way: the permission and the
	// model only narrow a configured backend.
	adminDeployment.HideImageGeneration = imageGenerator == nil
	controllerOpts = append(controllerOpts, core.WithDeployment(adminDeployment))
	// Statistics resets from the menu are audited like the web ones.
	controllerOpts = append(controllerOpts, core.WithAuditRecorder(auditService, logManager.Logger("telegram/adminui")))
	// The web admin UI shares the settings catalogue and the deployment with
	// the Telegram menu. It is built here, where an early return is still
	// clean (no worker has started), and mounted just before the bot runs.
	// Config validation guarantees the listener exists when it is enabled.
	var webHandler http.Handler
	if cfg.Web.Enabled && httpServer != nil {
		webHandler, err = newWebHandler(cfg.Web, botUser.ID, web.Deps{
			Admin:      adminService,
			AdminIDs:   cfg.Bot.AdminIDs,
			Deployment: adminDeployment,
			Stats:      statsCollector,
			// Custom profiles get their statistics threshold markers and
			// the web editor's pages.
			Profiles: profileCatalog,
			// Statistics resets and backup exports are audited from the web layer.
			Audit: auditService,
			// The audit log page reads the same service.
			AuditLog: auditService,
			// The same persister the Telegram menu uses acknowledges statistics resets.
			StatsPersistence: statsPersister,
			Models:           newWebModelLister(chatDiscovery, visionDiscovery, systemOneDiscovery, imageGenDiscovery),
			// The same service the model's schedule tools use; the schedule pages manage every chat's items.
			Schedule: reminderService,
			// The same catalog the model searches and the Telegram menu manages.
			Stickers:  stickerService,
			BuildInfo: web.BuildInfo{AppName: buildinfo.AppName, Version: buildinfo.Version},
			StartedAt: startedAt,
			UnreadEnv: config.UnreadEnvVars(os.Environ()),
			// The same live block as /stats and the Telegram statistics screen.
			LiveStatus: liveStatus,
			Logger:     logManager.Logger("web"),
		})
		if err != nil {
			logger.Error("failed to initialize web admin UI", "error", err)
			sentry.CaptureException(err)

			return err
		}
	}

	adminUIManager := core.NewManager(nil)
	adminUIController := core.NewController(adminUIManager, adminService, cfg.Bot.AdminIDs, statsCollector, controllerOpts...)
	adminAdapter := adminui.NewAdapter(
		adminUIController,
		adminUIManager,
		cfg.Bot.AdminIDs,
		logManager.Logger("telegram/adminui"),
		telegramAPI,
	)
	botService.SetAdminUI(adminAdapter)

	// Proactive participation: opt-in per chat through the interaction
	// profile. The engine evaluates eligible non-explicit group messages
	// only while the System One backend is configured; unconfigured keeps
	// the feature entirely off.
	var stopParticipation func()
	// The lookup also serves the privacy mode check, so it is installed
	// whether or not decisions are configured.
	botService.SetProfileLookup(profileCatalog.Lookup)
	if systemOneClient.Configured() {
		stopParticipation = botService.SetProactiveDecisions(
			systemOneDecisions,
			decisionPersonaSource{prompts: prompts},
		)
		// The main connector serves decisions by default; until a model is
		// selected such a deployment must behave as one without them.
		if cfg.SystemOne.BaseURL == "" {
			botService.RequireDecisionModelForParticipation()
		}
	}

	// The image tools are offered per run, while the run's image recognition
	// is on (the chat's switch with an available recognizer).
	tools.AttachImageAnalyzer(botService)
	// Confirmed non-text sends (polls, stickers, charts, ...) enter retained
	// history through the bot, which also applies reactions that arrived
	// while the message was still being sent.
	tools.AttachOutgoingRecorder(botService)
	// Delivered reminders are bot messages too; the scheduler is already
	// running, so the attachment is synchronized inside the service.
	reminderService.AttachDeliveryRecorder(botService)

	// Every tool is registered now (built-ins, MCP, decision and image
	// tools) and the catalog is static from here on: it lets the tool
	// statistics report registered tools with zero usage. Runs before the
	// bot starts handling updates.
	statsCollector.SetToolCatalog(tools.ToolNames())

	// Live previews subscribe to the execution events. At shutdown the
	// preview workers must be joined before the dispatcher drains and both
	// before the tool runtime closes (LIFO with the deferred tools.Close).
	stopPreviews := botService.SetExecutionDispatcher(dispatcher)
	// The admin UI watches MessageSent to re-create menus buried under newer
	// messages; its worker joins (unsubscribing first) before the preview
	// workers and the dispatcher drain. The worker is bound to the runtime
	// context so shutdown cancels a stalled menu send while handlers are
	// still being joined — a handler waiting on the render gate behind that
	// send cannot be interrupted itself, and would hold the handler join for
	// the whole re-creation send timeout.
	stopMenuRecreate := adminAdapter.StartWatching(ctx, dispatcher)

	// Scheduled tasks run as conversation turns, which need everything wired
	// above (previews, tool statistics catalog, the dispatcher), so the runner
	// is attached last; until then a due task is deferred, not failed.
	attachScheduledTasks(reminderService, botService, backend.availability, adminService)

	go pollingHealth.Monitor(ctx, pollingMonitorInterval)

	// Only mounting is left for here: the handler was built (the fallible
	// part) before any worker started, and the UI is reachable only from
	// this point, after the final early return. The listener stops after the
	// stores close, so nothing it serves may exist earlier.
	if webHandler != nil {
		httpServer.Mount(webHandler)
		logger.Info("web admin UI enabled", "public_url", cfg.Web.PublicURL)
	}

	if httpHealth != nil {
		// Paused follows the update gate: the bot is up, but holds updates
		// until the history backend can serve. Never for the memory backend.
		httpHealth.SetPausedSource(pausedWhileUnavailable(backend.availability))
		httpHealth.SetReady()
	}

	runErr = botService.Run()
	// Run may return without a signal (an error), and the AfterFunc above
	// runs on its own goroutine: set the flag here too before the rest of
	// the shutdown.
	alerts.beginShutdown()
	ops.beginShutdown()
	stopHTTP()
	// In-flight scheduled task runs are generation turns like the proactive
	// ones below and are joined first, for the same reason.
	stopScheduler()
	joinScheduler(schedulerDone, reminderService, botService.DrainTimeout(), logger, botService.MarkShuttingDown)
	// Proactive participation drains right after the scheduled task runs
	// above: its tasks run full generation turns that register preview runs,
	// publish events, and record history, so they must be joined while
	// previews, the dispatcher, the tool runtime, and the stores are all
	// still alive.
	if stopParticipation != nil {
		stopParticipation()
	}
	stopMenuRecreate()
	if stopPreviews != nil {
		stopPreviews()
	}
	dispatcher.Stop()
	// Every statistics producer has been joined: flush what is pending.
	if err := statsPersister.Stop(); err != nil {
		logger.Error("final statistics flush failed; recently collected statistics may be lost", "error", err)
		sentry.CaptureException(err)
	}
	// The history writers have been joined, the reminder scheduler included
	// (joinScheduler above; only a run that outlived its drain window is
	// still going, and its appends after the outbox's Close go straight to
	// the store): flush the outbox on a live, bounded context, then stop the
	// monitor and the alerter.
	shutdown.stopHistory(ctx)
	if runErr != nil {
		// Bot.Run already reports the underlying failure to Sentry on every
		// error path; a second generic event here carries no diagnostics.
		logger.Error("bot exited with error", "error", runErr)

		return runErr
	}

	return nil
}
