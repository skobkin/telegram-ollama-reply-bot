package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/support/errreport"
	"telegram-ollama-reply-bot/internal/support/modelcaps"
	"telegram-ollama-reply-bot/internal/support/safeerr"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/sashabaranov/go-openai"
)

type Service struct {
	prompts PromptRenderer
	// resolver resolves the selected models from the runtime settings. Nil,
	// or a resolver returning "" (unset), leaves a feature without a model:
	// its requests fail with ErrModelNotConfigured.
	resolver ModelResolver
	logger   *slog.Logger
	backend  backend
	// observer receives the request metrics; nil observes nothing.
	observer RequestObserver
}

// NewService builds a service. The resolver may be nil when the deployment
// runs without runtime model settings. httpClient, when non-nil, is
// injected as the backend's HTTP client (contract: nil keeps the SDK
// default); the app passes a secret-scrubbing doer so transport errors
// stay secret-free.
func NewService(cfg config.LLMConfig, prompts PromptRenderer, resolver ModelResolver, httpClient openai.HTTPDoer, logger *slog.Logger) (*Service, error) {
	if cfg.Backends.OpenAICompat.BaseURL == "" {
		return nil, errors.Join(ErrBackendNotConfigured, fmt.Errorf("%s base url is empty", config.LLMBackendOpenAICompat))
	}

	return &Service{
		prompts:  prompts,
		resolver: resolver,
		logger:   logger,
		backend:  newOpenAICompatBackend(cfg.Backends.OpenAICompat, httpClient, logger.With("backend", config.LLMBackendOpenAICompat)),
	}, nil
}

func (s *Service) Generate(ctx context.Context, req Request) (Response, error) {
	logger := logging.FromContext(ctx, s.logger)

	// Every request names its model: there is no environment route to fall
	// back to.
	if req.Model == "" {
		return Response{}, ErrModelNotConfigured
	}

	caps := s.backend.Capabilities()
	if len(req.Tools) > 0 && !caps.ToolCalls {
		return Response{}, errors.Join(ErrUnsupportedCapability, fmt.Errorf("backend=%s capability=tool_calls", s.backend.Name()))
	}

	if requestHasImage(req) && !caps.ImageInput {
		return Response{}, errors.Join(ErrUnsupportedCapability, fmt.Errorf("backend=%s capability=image_input", s.backend.Name()))
	}

	started := time.Now()
	resp, err := s.backend.Generate(ctx, req)
	s.observe(req, started, resp, err)
	if err != nil {
		// Image-recognition backend errors are sanitized before they reach
		// logs or Sentry: raw SDK errors can embed request URLs (which may
		// carry credentials) and provider bodies (which can echo prompts or
		// keys). The sanitized error discards the cause — Sentry traverses
		// error chains — while cancellation/deadline stay matchable via the
		// stdlib context sentinels. The same treatment applies to any
		// request that opted into silent errors (unsolicited proactive
		// turns): their provider bodies can echo chat content and nothing
		// user-initiated is waiting on the details. All other requests are
		// classified below, with the raw error at DEBUG only.
		if req.Feature == FeatureImageRecognition || req.SilentErrors {
			sanitized := safeerr.WrapTransport(ErrLlmBackendRequestFailed, err)
			logger.Error(
				"backend request failed",
				"backend", s.backend.Name(),
				"feature", req.Feature,
				"model", req.Model,
				"error", sanitized,
			)
			errreport.Capture(sanitized)

			return Response{}, sanitized
		}

		classified := classifyProviderError(err)
		logger.Error(
			"backend request failed",
			"backend", s.backend.Name(),
			"feature", req.Feature,
			"model", req.Model,
			"error", classified,
		)
		logger.Debug("backend request failed, raw error", "feature", req.Feature, "model", req.Model, "error", err)
		errreport.Capture(classified)

		return Response{}, classified
	}

	return resp, nil
}

// BuildChatToolRequest assembles one generation request for the chat tool
// loop. generationModel is the turn's resolved model: it drives both the
// wire request and the {{.Model}} prompt placeholder, keeping them
// consistent across every iteration of the turn; empty fails with
// ErrModelNotConfigured. silent marks unsolicited proactive
// turns: construction failures — template errors can quote operator
// template text — are sanitized before the log and Sentry, matching the
// SilentErrors treatment Generate applies to backend failures.
func (s *Service) BuildChatToolRequest(
	ctx context.Context,
	scope PromptScope,
	requestContext ChatReplyContext,
	generationModel string,
	tools []ToolDefinition,
	toolPolicy string,
	extraMessages []Message,
	silent bool,
) (Request, error) {
	messages, err := s.buildConversationMessages(ctx, scope, requestContext, generationModel, toolPolicy, silent)
	if err != nil {
		return Request{}, err
	}

	messages = append(messages, extraMessages...)

	return Request{
		Feature:      FeatureChat,
		Model:        generationModel,
		SilentErrors: silent,
		Messages:     messages,
		Tools:        tools,
	}, nil
}

// Summarize renders the summarize prompt and generates one summary. The
// summarize model resolves once per call; an unset model fails with
// ErrModelNotConfigured and a resolution failure is an error.
func (s *Service) Summarize(ctx context.Context, scope PromptScope, text string, instructions string) (string, *TokenUsage, error) {
	return s.summarize(ctx, scope, text, instructions, false)
}

// SummarizeSilent is Summarize with content-free failure diagnostics: the
// generation request carries SilentErrors, so backend errors are sanitized
// before logging, capture, and return. Unsolicited proactive turns
// summarize history through it — their provider bodies can echo chat
// content.
func (s *Service) SummarizeSilent(ctx context.Context, scope PromptScope, text string, instructions string) (string, *TokenUsage, error) {
	return s.summarize(ctx, scope, text, instructions, true)
}

// templateFailure is the error a prompt-rendering failure returns: the stable
// ErrTemplateProcessing kind, so raw template text never reaches callers' logs
// or Sentry. When the render failed because the request ended (deadline or
// cancellation while reading settings), the context sentinel stays matchable so
// the capture sites downstream can tell an expired request from a defective
// template instead of reporting the bare kind.
func templateFailure(err error) error {
	if errreport.IsContextError(err) {
		return safeerr.WrapTransport(ErrTemplateProcessing, err)
	}

	return ErrTemplateProcessing
}

func (s *Service) summarize(ctx context.Context, scope PromptScope, text string, instructions string, silent bool) (string, *TokenUsage, error) {
	logger := logging.FromContext(ctx, s.logger)

	systemPrompt, err := s.prompts.RenderSummarizeSystemPrompt(ctx, scope)
	if err != nil {
		// Silent runs sanitize construction diagnostics: template errors can
		// quote operator template text, so only the stable kind reaches the
		// log and Sentry on unsolicited proactive turns.
		failure := templateFailure(err)
		diagnostic := err
		if silent {
			diagnostic = failure
		}
		logger.Error("summarize template processing failed", "error", diagnostic)
		errreport.Capture(diagnostic)

		return "", nil, failure
	}

	if instructions != "" {
		systemPrompt = systemPrompt + "\n\nAdditional instruction from user:\n\n>" + instructions
	}

	model := ""
	if s.resolver != nil {
		model, err = s.resolver.ResolveModel(ctx, FeatureSummarize, scope.ChatID)
		if err != nil {
			logger.Error("summarize model resolution failed", "error", err)
			errreport.Capture(err)

			return "", nil, err
		}
	}

	resp, err := s.Generate(ctx, Request{
		Feature:      FeatureSummarize,
		Model:        model,
		SilentErrors: silent,
		// Summaries are measured as housekeeping with no conversational
		// trigger, whoever asked for or scheduled them (request metrics).
		Origin: OriginNone,
		Messages: []Message{
			TextMessage(RoleSystem, systemPrompt),
			TextMessage(RoleUser, text),
		},
	})
	if err != nil {
		return "", nil, err
	}

	if resp.Message.Text() == "" && len(resp.Message.ToolCalls) == 0 {
		logger.Error("summarize completion has no choices", "model", resp.Model, "backend", resp.Backend)
		sentry.CaptureMessage("LLM back-end reply has no choices")

		return "", nil, ErrNoChoices
	}

	usage := resp.Usage

	return resp.Message.Text(), &usage, nil
}

// HasModelsFor reports, per feature, whether the feature's selected model
// is offered by the backend. An unset or unserved model is reported as
// false: the startup check warns about it, and the feature fails with
// ErrModelNotConfigured or a backend error when used. A failed model list or
// a failed settings read is an error, since nothing can be verified.
// Callers decide which features to check: the startup check passes chat and
// summarize always, and image_recognition only for a model-routed
// recognizer on its actual connection. The models are global defaults
// (chat 0); per-chat overrides are verified when used.
func (s *Service) HasModelsFor(ctx context.Context, features ...Feature) (map[string]bool, error) {
	logger := logging.FromContext(ctx, s.logger)

	selected := make(map[Feature]string, len(features))
	for _, feature := range features {
		if s.resolver == nil {
			selected[feature] = ""

			continue
		}
		model, err := s.resolver.ResolveModel(ctx, feature, 0)
		if err != nil {
			logger.Error("runtime model resolution failed", "feature", feature, "error", err)
			sentry.CaptureException(err)

			return nil, fmt.Errorf("resolve the %s model: %w", feature, err)
		}
		selected[feature] = model
	}

	listed, err := s.backend.ListModels(ctx)
	if err != nil {
		// Model-check failures of the image-only connection are sanitized
		// before the log and Sentry: raw transport errors carry the endpoint
		// URL, which can hold credentials there. The cause is discarded. A
		// check that also covers chat or summarize runs on the main
		// connection and keeps its diagnostics, even when image recognition
		// shares that connection: without them a failed boot names no cause.
		logErr := err
		if onlyImageRecognition(features) {
			logErr = safeerr.WrapTransport(ErrLlmBackendRequestFailed, err)
		}

		logger.Error("model list request failed", "backend", s.backend.Name(), "features", features, "error", logErr)
		// Startup only, outside any request: a transport timeout here
		// (the backend does not answer) is a real problem even though net
		// timeouts match context.DeadlineExceeded, so it bypasses
		// errreport's request-deadline filter.
		sentry.CaptureException(logErr)

		return nil, logErr
	}

	// Availability only: capability metadata filters the pickers and never
	// fails the startup check.
	served := make(map[string]bool, len(listed))
	for _, model := range listed {
		served[model.ID] = true
	}

	result := make(map[string]bool, len(features))
	for _, feature := range features {
		model := selected[feature]
		result[string(feature)] = model != "" && served[model]
	}

	return result, nil
}

// onlyImageRecognition reports whether a model check covers nothing but
// image recognition: the check of the dedicated image connection.
func onlyImageRecognition(features []Feature) bool {
	return len(features) > 0 && !slices.ContainsFunc(features, func(feature Feature) bool {
		return feature != FeatureImageRecognition
	})
}

// ListModels returns the backend's served model list with its capability
// metadata, used by the admin UI model pickers. Transport errors are sanitized
// before returning: the raw client error can embed the endpoint URL, which may
// carry credentials, and the list feeds UI flows that must never surface it.
func (s *Service) ListModels(ctx context.Context) ([]modelcaps.Model, error) {
	models, err := s.backend.ListModels(ctx)
	if err != nil {
		return nil, safeerr.WrapTransport(ErrLlmBackendRequestFailed, err)
	}

	return models, nil
}

func (s *Service) buildConversationMessages(ctx context.Context, scope PromptScope, requestContext ChatReplyContext, generationModel string, toolPolicy string, silent bool) ([]Message, error) {
	logger := logging.FromContext(ctx, s.logger)
	model := generationModel
	if model == "" {
		return nil, ErrModelNotConfigured
	}

	// A captured persona freezes the character for the whole turn; without
	// one the ordinary live rendering applies (explicit turns).
	var (
		systemPrompt string
		err          error
	)
	if requestContext.Persona != nil {
		systemPrompt, err = s.prompts.RenderCapturedChatSystemPrompt(ctx, *requestContext.Persona, scope.ChatID, model, requestContext.SystemHint, toolPolicy)
	} else {
		systemPrompt, err = s.prompts.RenderChatSystemPrompt(ctx, scope, model, requestContext.SystemHint, toolPolicy)
	}
	if err != nil {
		// Silent runs sanitize construction diagnostics too: template
		// errors can quote operator template text and renderer internals,
		// so only the stable kind reaches the log and Sentry. Explicit
		// turns keep the raw error for operators.
		failure := templateFailure(err)
		diagnostic := err
		if silent {
			diagnostic = failure
		}
		logger.Error("chat template processing failed", "error", diagnostic)
		errreport.Capture(diagnostic)

		return nil, failure
	}

	// The system prompt must stay byte-identical between turns of the same
	// kind in one conversation (chat and topic), so the backend can reuse its
	// prompt cache: nothing that changes per turn goes in here (#260).
	messages := []Message{TextMessage(RoleSystem, systemPrompt+"\n\n"+turnContextSentence)}
	if requestContext.EarlierSummary != "" {
		messages = append(messages, TextMessage(RoleUser, summaryPrefix+" "+requestContext.EarlierSummary+"]"))
	}
	messages = append(messages, requestContext.History...)
	messages = append(messages, finalUserMessage(requestContext))

	return messages, nil
}

func requestHasImage(req Request) bool {
	for _, message := range req.Messages {
		for _, part := range message.Parts {
			if part.Type == PartTypeImage {
				return true
			}
		}
	}

	return false
}
