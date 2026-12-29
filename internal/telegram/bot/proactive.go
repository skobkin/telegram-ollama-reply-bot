package bot

import (
	"context"
	"errors"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"

	"github.com/getsentry/sentry-go"
	t "github.com/mymmrac/telego"
)

// interactionDecider is the decision engine contract the proactive path
// needs; *interactivity.Engine is the production implementation.
type interactionDecider interface {
	Decide(ctx context.Context, input interactivity.DecisionInput) (interactivity.ActionDecision, error)
}

// proactiveDecisions holds the proactive wiring. The engine builder is an
// indirection: production constructs interactivity.NewEngine over the shared
// boundaries per operation, and the model resolver is not stored at all —
// each operation adapts its own settings snapshot (snapshotModels), so the
// decision and its resulting action share one resolution without a second
// settings read inside the engine. The builder receives the operation's
// submission epoch and key snapshot so its instrumented client attributes
// every inference attempt to the operation.
type proactiveDecisions struct {
	engineFor func(resolved adminconfig.ResolvedChatConfig, epoch uint64, keys statistics.InteractionKeys, recognition *recognitionBudget) interactionDecider
	// persona renders decision personas and captures the operation's
	// template body at snapshot time.
	persona interactivity.PersonaSource
	// profiles resolves built-in and custom interaction profiles; nil
	// resolves the built-ins only.
	profiles func(id adminconfig.InteractionProfile) (interactivity.Profile, bool)
}

// SetProactiveDecisions wires the proactive participation feature: eligible
// non-explicit group messages are evaluated by the interaction decision
// engine, and a positive decision runs the proactive reaction or reply turn.
// The bot contributes the history source from its own reply-context builder;
// the caller contributes the shared System One client and the persona
// renderer. It returns the participation
// runner's stop function: call it at shutdown before previews, the
// dispatcher, and the tool runtime go away, so in-flight proactive turns
// drain while every dependency they use is still alive. A nil client or
// persona keeps the feature entirely off. The request size and timeout of
// each decision come from the operation's settings snapshot.
func (b *Bot) SetProactiveDecisions(client interactivity.DecisionClient, persona interactivity.PersonaSource) func() {
	if client == nil || persona == nil {
		return nil
	}

	runner := newParticipationRunner(b.ctx, b.logger)
	decisions := &proactiveDecisions{persona: persona, profiles: b.profileLookup}
	decisions.engineFor = func(resolved adminconfig.ResolvedChatConfig, epoch uint64, keys statistics.InteractionKeys, recognition *recognitionBudget) interactionDecider {
		engine, err := interactivity.NewEngine(interactivity.EngineDeps{
			Client: &instrumentedDecisionClient{
				inner: client,
				stats: b.stats,
				epoch: epoch,
				keys:  keys,
			},
			Models:   snapshotModels{resolved: resolved},
			Persona:  persona,
			Profiles: decisions.profiles,
			// The history source is built per operation: its window and
			// decision limit come from the operation's settings snapshot.
			History: botDecisionHistory{
				builder: b.replyCtx,
				window:  llmcontext.WindowFor(resolved.Runtime.HistoryWindow, resolved.Runtime.HistorySummaryThreshold),
				limit:   resolved.Runtime.DecisionHistoryLimit,
				images:  decisionImageRecognitionOf(resolved),
				// Recognition before the decision runs under the
				// operation's shared recognition deadline.
				recognition: recognition,
			},
			InputBudgetBytes: resolved.Runtime.DecisionInputBudgetBytes,
			// The decision phase runs on its own budgets, not on the
			// processing timeout: reads are bounded like the preflight,
			// the request by the decision timeout.
			Timeout:     resolved.Runtime.DecisionTimeout,
			ReadTimeout: decisionReadTimeout(b.history),
		}, b.logger)
		if err != nil {
			// Wiring misconfiguration: treated as feature-off for this task.
			b.logger.Error("proactive participation disabled by wiring error", "error", err)

			return nil
		}

		return engine
	}
	b.decisions = decisions
	b.participation = runner

	return runner.Close
}

// SetProfileLookup installs the resolver of custom interaction profiles (the
// profile catalog's Lookup) that proactive decisions use, next to the
// built-ins. The same resolver serves the privacy-mode check (a custom profile
// with both actions off counts as non-interactive) and the statistics
// (decision scores and the profile of each observation). Call it before
// SetProactiveDecisions; without it only the built-in profiles resolve and a
// custom profile ID decides Ignore.
func (b *Bot) SetProfileLookup(lookup func(id adminconfig.InteractionProfile) (interactivity.Profile, bool)) {
	b.profileLookup = lookup
}

// RequireDecisionModelForParticipation makes a scope without a decision model
// ineligible: nothing is queued, counted, or logged for it. It is meant for a
// decision backend nobody configured explicitly (the main LLM connector),
// where such a scope never asked for participation. Call it before Run.
func (b *Bot) RequireDecisionModelForParticipation() {
	b.participationNeedsModel = true
}

// shouldEvaluateParticipation is the proactive eligibility gate applied to
// every message that did not produce an explicit turn. Private chats are
// excluded by design: private messages are inherently addressed to the bot,
// so their explicit-trigger semantics are unchanged and the engine never
// evaluates them. The disabled interactivity mode blocks the engine entirely
// (the existing admin-DM explicit exception is unaffected — it is an
// explicit turn, never an engine candidate), bot senders are never
// evaluated, and the feature must be wired.
func (b *Bot) shouldEvaluateParticipation(resolved adminconfig.ResolvedChatConfig, message t.Message) bool {
	if !b.participationEnabled(resolved) {
		return false
	}
	if message.From != nil && message.From.IsBot {
		return false
	}
	if b.isPrivateWithMe(message) {
		return false
	}

	return true
}

// participationEnabled is the part of the gate that depends on the wiring and
// the chat's configuration only.
func (b *Bot) participationEnabled(resolved adminconfig.ResolvedChatConfig) bool {
	if b.decisions == nil {
		return false
	}
	if b.participationNeedsModel && resolved.SystemOneModel == "" {
		return false
	}
	// Without a chat model no reply can be generated: deciding to speak
	// would only spend a decision call.
	if resolved.ChatModel == "" {
		return false
	}
	// Only the interactive modes enable proactive participation. This
	// excludes disabled outright (the admin-DM explicit exception lives in
	// the explicit gate, never here) and any unknown mode value: an
	// unrecognized configuration must not silently open the engine.
	return resolved.InteractivityMode == adminconfig.InteractivityMentionsOnly ||
		resolved.InteractivityMode == adminconfig.InteractivityMentionsReplies
}

// evaluateProactiveParticipation queues the decision task for the message's
// chat. Per-chat serialization bounds concurrency to one in-flight decision
// per chat; every eligible message is evaluated, nothing is dropped, and
// the handler goroutine never blocks on the engine. Explicit turns do not
// touch the slots and are never delayed by a waiting proactive task.
//
// The submission is recorded and its statistics epoch captured atomically
// BEFORE Submit: the runner may launch the task goroutine before Submit
// returns, so the epoch must already exist when the first observation of
// the operation lands. Submit returns false only for a closed runner;
// accepted tasks discarded before their callback (slot-park or re-check
// cancellation) surface through the runner's discard hook — the ledger's
// accepted_then_cancelled class.
func (b *Bot) evaluateProactiveParticipation(ctx context.Context, message t.Message) {
	if b.participation == nil {
		return
	}

	// The task outlives the request context, so only the ingress epoch pin is
	// taken from it: the decision and the turn fail closed when the history
	// backend restarted since the message was recorded.
	pinOnly := state.CarryEpochPin(context.Background(), ctx)
	epoch := b.stats.BeginSubmission(message.Chat.ID)
	submitted := b.participation.Submit(message.Chat.ID, func(taskCtx context.Context) {
		b.evaluateParticipation(state.CarryEpochPin(taskCtx, pinOnly), message, epoch)
	}, func() {
		b.stats.RecordAcceptedCancelled(epoch, message.Chat.ID)
	})
	if !submitted {
		b.stats.RecordSubmitRejected(epoch, message.Chat.ID)
	}
}

// decisionReadTimeout bounds each read of the decision context. With the
// remote history backend it covers one daemon operation with its retries, like
// a confirmed send's record budget, so a slow daemon fails as a history error
// rather than as a decision timeout.
func decisionReadTimeout(history state.ConversationStore) time.Duration {
	return max(participationPreflightTimeout, state.RecordBudget(history, 0))
}

// participationPreflightTimeout bounds the reads before a proactive
// operation's processing deadline exists: the access check and the settings
// snapshot that gives that deadline its length. They are local store reads,
// so the bound only matters when the store stalls; it then releases the
// chat's proactive slot instead of holding it.
const participationPreflightTimeout = 10 * time.Second

// evaluateParticipation decides whether and how the bot participates
// proactively in response to one non-explicit message, then runs the
// matching proactive turn. All failures are silent by design: a failed
// decision and an ignored one are equally invisible to chat participants.
//
// epoch is the statistics generation captured at submission; every
// preflight, decision, inference, and execution observation of this
// operation carries it.
func (b *Bot) evaluateParticipation(ctx context.Context, message t.Message, epoch uint64) {
	logger := b.loggerFromContext(ctx)

	// Re-run the ingress access decision before any work: a task can sit
	// queued behind the chat slot while the operator removes the chat from
	// the allowed set, and hard access restrictions stay effective at
	// execution time. Same decision point, same arguments as the middleware
	// gate. The preflight reads get their own short deadline: the processing
	// deadline comes from the snapshot they read.
	preflightCtx, cancelPreflight := context.WithTimeout(ctx, participationPreflightTimeout)
	defer cancelPreflight()
	allowed, err := b.admin.ShouldAllowChat(preflightCtx, message.Chat.ID, b.isAdminDM(&message))
	if err != nil {
		logger.Warn("proactive participation skipped", "reason", "chat access check failed")
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightAccessDenied})

		return
	}
	if !allowed {
		logger.Debug("proactive participation skipped", "reason", "chat not authorized")
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightAccessDenied})

		return
	}

	// The operation snapshot: one settings read, taken after slot
	// acquisition. The decision and its resulting action share it — the
	// engine cannot evaluate one model pair while the action executes with
	// another.
	resolved, ok := b.resolveChatConfig(preflightCtx, message)
	if !ok {
		// Content-free class only: no chat identifier — proactive failure
		// diagnostics must not link decisions to conversations.
		logger.Warn("proactive participation skipped", "reason", "chat config resolution failed")
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightConfigResolutionFailed})

		return
	}

	// Re-check eligibility against the operation snapshot: the pre-Submit
	// gate read the handler's resolve, and a task can sit queued behind the
	// chat slot while the mode flips to disabled. Hard access restrictions
	// stay effective at execution time; no extra settings reads are needed —
	// this consumes the snapshot above.
	if !b.shouldEvaluateParticipation(resolved, message) {
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightEligibilityLost})

		return
	}

	// A task can also wait behind the chat slot until its message is old:
	// each operation ahead of it may spend recognition + decision + action.
	// The old-message age bounds that wait as it bounds a backlog at ingress,
	// and the message, already recorded, just gets no proactive answer.
	if age, old := b.messageOldNow(preflightCtx, logger, message); old {
		b.oldMessagesSkipped.Add(1)
		logger.Info("proactive participation skipped", "reason", "message became old in the queue", "age", age.Round(time.Second))
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightEligibilityLost})

		return
	}

	// The operation runs on sequential budgets, none of which wraps the
	// others (#232): the preflight reads (the one deadline above, which also
	// covers the persona capture below), the image recognition before the
	// decision (recognition, started at its first use), the decision itself
	// (the engine's decision timeout), and — on a react or reply — a fresh
	// processing deadline for the action turn. The slot wait and the
	// preflight reads never consume an inference budget.
	recognition := b.newRecognitionBudget(ctx, resolved.Runtime.ProcessingTimeout)
	defer recognition.release()

	// The operation's bucket identity: fixed from the snapshot for every
	// observation of this operation.
	keys := interactionKeysOf(message.Chat.ID, resolved)

	engine := b.decisionEngineFor(resolved, epoch, keys, recognition)
	if engine == nil {
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightEngineWiringFailed})

		return
	}

	// The operation's persona template body, captured once at snapshot time:
	// the decision context renders from it, and the resulting action turn
	// renders from the same body across every tool-loop iteration — a
	// template or settings change mid-operation cannot split the persona
	// between the decision and the action. A capture failure fails the
	// operation silently: proceeding with a live-resolved body would risk
	// exactly the drift the capture exists to prevent.
	templateBody, err := b.decisions.persona.CapturePersonaTemplate(preflightCtx, message.Chat.ID)
	cancelPreflight()
	if err != nil {
		logger.Warn("proactive participation skipped", "reason", "persona template capture failed")
		b.stats.RecordPreflight(statistics.PreflightObservation{Epoch: epoch, ChatID: message.Chat.ID, Kind: statistics.PreflightPersonaCaptureFailed})

		return
	}
	capturedPersona := llm.CapturedPersona{
		TemplateBody:            templateBody,
		Language:                resolved.Language,
		Gender:                  resolved.Gender,
		CharacterName:           resolved.CharacterName,
		ImageRecognitionEnabled: resolved.ImageRecognitionEnabled,
	}

	// Target preparation is the engine's boundary, not the bot's: it may
	// download the photo and run vision inference, so the engine invokes it
	// only after its NoOp and decision-model gates pass. Memoized once per
	// operation, the resulting action reuses the work without repeating it.
	var (
		hydrateOnce sync.Once
		target      state.Message
		hydrateErr  error
	)
	hydrate := func(taskCtx context.Context) (state.Message, error) {
		hydrateOnce.Do(func() {
			// The target renders exactly once in the decision context: the
			// engine excludes it from the history snapshot by chat and
			// message ID.
			prepared := b.tgUserMessageToMessageData(taskCtx, message, true)
			// Recognition runs under the operation's shared recognition
			// deadline, never under the engine's context: the decision
			// timeout is about the decision backend only.
			images := decisionImageRecognitionOf(resolved)
			b.ensureMessageImageDescription(recognition.contextFor(taskCtx, images), &prepared, images)
			target = prepared
		})

		return target, hydrateErr
	}

	started := time.Now()
	decision, decideErr := engine.Decide(ctx, interactivity.DecisionInput{
		ChatID:        message.Chat.ID,
		TopicID:       message.MessageThreadID,
		TargetID:      message.MessageID,
		HydrateTarget: hydrate,
		Profile:       resolved.InteractionProfile,
		Instructions:  resolved.DecisionInstructions,
		BotUserID:     b.me.ID,
		// The persona comes from the same snapshot — settings plus the
		// captured template body: the decision and the action must describe
		// the same character even if settings change while the decision
		// request is in flight.
		Persona: interactivity.PersonaSettings{
			Language:                resolved.Language,
			Gender:                  resolved.Gender,
			CharacterName:           resolved.CharacterName,
			TemplateBody:            templateBody,
			ImageRecognitionEnabled: resolved.ImageRecognitionEnabled,
		},
	})
	if decideErr != nil {
		// The engine returns typed, content-free errors only, and the log
		// carries no chat identifier: proactive failure diagnostics must
		// not link decisions to conversations. Expected outage classes stay
		// out of Sentry; response-validation anomalies are captured
		// sanitized.
		logger.Warn("proactive decision failed",
			"duration", time.Since(started).Round(time.Millisecond).String(),
			"error", decideErr)
		if errors.Is(decideErr, interactivity.ErrInvalidResponse) {
			sentry.CaptureException(decideErr)
		}

		// Terminal decision-phase classification of the failed decision.
		b.stats.RecordDecision(statistics.DecisionObservation{
			Epoch:           epoch,
			Keys:            keys,
			Outcome:         decisionOutcome(decideErr, decision),
			Scores:          nil, // no usable evidence — no scores
			DecisionLatency: time.Since(started),
		})

		return
	}

	// Terminal decision-phase classification of the completed decision:
	// every callback run records exactly one outcome. Only evaluated
	// decisions (usable evidence) carry scores — the NoOp, unconfigured,
	// and evidence-invalid short-circuits record none.
	latency := time.Since(started)
	logProactiveDecision(ctx, logger, resolved, b.profileOf(resolved.InteractionProfile), decision, latency)
	b.stats.RecordDecision(statistics.DecisionObservation{
		Epoch:           epoch,
		Keys:            keys,
		Outcome:         decisionOutcome(nil, decision),
		Scores:          decisionScoresOf(b.profileOf(resolved.InteractionProfile), decision),
		DecisionLatency: latency,
	})

	if decision.Action == interactivity.ActionIgnore {
		return
	}

	// A positive decision implies the engine prepared the target already:
	// the memoized provider returns it without repeating the work.
	target, hydrateErr = hydrate(ctx)
	if hydrateErr != nil {
		logger.Warn("proactive participation dropped", "reason", "target preparation failed")

		return
	}

	// The action receives the same resolved config and captured persona the
	// engine consumed. Dispatch is recorded BEFORE the turn starts and the
	// completion observation AFTER it returns — the two ledger entries bound
	// every in-flight execution, and the duration spans exactly that range.
	actionCtx, cancelAction := b.withProcessingDeadline(ctx, resolved.Runtime.ProcessingTimeout)
	defer cancelAction()
	generationModel := resolved.ChatModel
	switch decision.Action {
	case interactivity.ActionReact:
		b.stats.RecordExecutionDispatch(statistics.ExecutionDispatch{
			Epoch: epoch, Keys: keys, GenerationModel: generationModel, Action: statistics.ActionReact,
		})
		dispatchedAt := time.Now()
		effects := b.runProactiveReaction(actionCtx, message, target, resolved, &capturedPersona)
		b.stats.RecordExecution(executionObservationOf(epoch, keys, generationModel, statistics.ActionReact, effects, time.Since(dispatchedAt)))
	case interactivity.ActionReply:
		b.stats.RecordExecutionDispatch(statistics.ExecutionDispatch{
			Epoch: epoch, Keys: keys, GenerationModel: generationModel, Action: statistics.ActionReply,
		})
		dispatchedAt := time.Now()
		effects := b.runProactiveReply(actionCtx, message, target, resolved, &capturedPersona)
		b.stats.RecordExecution(executionObservationOf(epoch, keys, generationModel, statistics.ActionReply, effects, time.Since(dispatchedAt)))
	case interactivity.ActionIgnore:
	}
}

// executionObservationOf builds the completion observation of one
// dispatched proactive turn.
func executionObservationOf(epoch uint64, keys statistics.InteractionKeys, generationModel string, action statistics.InteractionAction, effects turnEffects, duration time.Duration) statistics.ExecutionObservation {
	return statistics.ExecutionObservation{
		Epoch:                     epoch,
		Keys:                      keys,
		GenerationModel:           generationModel,
		Action:                    action,
		ReactionConfirmed:         effects.ReactionConfirmed,
		TextConfirmed:             effects.TextConfirmed,
		OtherSideEffectsConfirmed: effects.OtherSideEffectsConfirmed,
		Failure:                   execFailureOf(effects.Failure),
		Duration:                  duration,
	}
}

// decisionEngineFor builds the engine for one operation through the wiring's
// builder. The shared boundaries (client, persona, history, budget) come
// from the wiring; the model resolver adapts the operation snapshot, so
// decision and action see the same model pair without a second settings
// read inside the engine. The epoch and bucket keys thread the operation's
// submission identity into the instrumented decision client.
func (b *Bot) decisionEngineFor(resolved adminconfig.ResolvedChatConfig, epoch uint64, keys statistics.InteractionKeys, recognition *recognitionBudget) interactionDecider {
	if b.decisions == nil {
		return nil
	}

	return b.decisions.engineFor(resolved, epoch, keys, recognition)
}

// runProactiveReaction runs the restricted reaction-only turn: previews
// off, failures silent, the only advertised and executable tool is
// set_reaction, and the run completes on the first successfully applied
// reaction. Any produced text is discarded — never published, never
// recorded. Album targets are refused by the tool itself via the media
// group ID the pipeline forwards. persona is the operation's captured
// persona: every generation iteration of the turn renders it. The returned
// effect summary feeds the execution ledger.
func (b *Bot) runProactiveReaction(ctx context.Context, message t.Message, userMessageData state.Message, resolved adminconfig.ResolvedChatConfig, persona *llm.CapturedPersona) turnEffects {
	return b.runConversationTurn(ctx, message, userMessageData, resolved, turnOptions{
		trigger:                 llmcontext.TriggerProactive,
		errorPolicy:             silentErrors,
		delivery:                discardText,
		withPreview:             false,
		allowedTools:            []string{"set_reaction"},
		completeAfterSideEffect: true,
		persona:                 persona,
	})
}

// runProactiveReply runs the ordinary turn with proactive policies: previews
// on, the full tool set, text delivered and recorded, and failures silent —
// an unsolicited answer never surfaces error notices or fallbacks. persona
// is the operation's captured persona: every generation iteration of the
// turn renders it. The returned effect summary feeds the execution ledger.
func (b *Bot) runProactiveReply(ctx context.Context, message t.Message, userMessageData state.Message, resolved adminconfig.ResolvedChatConfig, persona *llm.CapturedPersona) turnEffects {
	return b.runConversationTurn(ctx, message, userMessageData, resolved, turnOptions{
		trigger:     llmcontext.TriggerProactive,
		errorPolicy: silentErrors,
		delivery:    deliverAndRecord,
		withPreview: true,
		persona:     persona,
	})
}

// snapshotModels adapts the operation-level settings snapshot to the
// engine's model resolver. Unset (empty) and failed are distinct by
// construction: the snapshot was taken once, and an empty field means the
// unset setting (no model selected), never a resolution error.
type snapshotModels struct {
	resolved adminconfig.ResolvedChatConfig
}

func (s snapshotModels) GenerationModel(_ context.Context, _ int64) (string, error) {
	return s.resolved.ChatModel, nil
}

func (s snapshotModels) DecisionModel(_ context.Context, _ int64) (string, error) {
	return s.resolved.SystemOneModel, nil
}

// botDecisionHistory adapts the reply-context builder to the engine's
// history source: the reply window's bounding and hydration, without a
// context hints or a current-message slot, capped to the decision history
// limit. Decisions see far fewer messages than replies: the decision backend
// fails on long requests. A store error is returned to the engine as is.
type botDecisionHistory struct {
	builder *llmcontext.ReplyBuilder
	window  llmcontext.Window
	limit   int
	images  llmcontext.ImageRecognition
	// recognition is the operation's shared deadline for the image
	// recognition this read may run; nil uses the engine's read context.
	recognition *recognitionBudget
}

// DecisionHistory hydrates under the shared recognition deadline: the
// engine's read context bounds the read itself, not the recognizer calls.
func (h botDecisionHistory) DecisionHistory(ctx context.Context, scope state.ConversationScope) (interactivity.HistorySnapshot, error) {
	hydrationCtx := h.recognition.contextFor(ctx, h.images)
	messages, earlierSummary, err := h.builder.DecisionHistory(ctx, hydrationCtx, scope, h.window, h.limit, h.images)
	if err != nil {
		return interactivity.HistorySnapshot{}, err
	}

	return interactivity.HistorySnapshot{Messages: messages, EarlierSummary: earlierSummary}, nil
}
