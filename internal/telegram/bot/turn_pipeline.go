package bot

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/support/errreport"
	"telegram-ollama-reply-bot/internal/tooluse"

	t "github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// turnDeliveryPolicy selects what happens to a produced text reply.
type turnDeliveryPolicy uint8

const (
	// deliverAndRecord sends the final text and records it in history —
	// the explicit and proactive-reply behavior.
	deliverAndRecord turnDeliveryPolicy = iota
	// discardText suppresses the produced text: it is never published and
	// never recorded (the restricted reaction-only turn).
	discardText
)

// turnErrorPolicy selects how a failed turn surfaces to chat participants.
type turnErrorPolicy uint8

const (
	// explicitErrors keeps the existing user-facing fallbacks: timeout and
	// generic error notices, and a reply-failure notice.
	explicitErrors turnErrorPolicy = iota
	// silentErrors presents nothing user-visible: content-free diagnostics
	// to logs and Sentry plus preview cleanup only (proactive turns).
	silentErrors
)

// turnOptions select the behavior of one shared pipeline invocation. They
// separate the explicit-turn behavior (unchanged) from the proactive turn
// policies decided at planning: previews on for replies and off for
// reactions, silent failures for everything proactive, text delivered and
// recorded only for replies.
type turnOptions struct {
	trigger llmcontext.TriggerKind
	// errorPolicy picks the user-facing error presentation.
	errorPolicy turnErrorPolicy
	// delivery picks the text outcome on success.
	delivery turnDeliveryPolicy
	// withPreview registers a live preview run for this turn; reactions run
	// without one (no RunFor, no typing fallback beyond the deadline
	// wrapper's default).
	withPreview bool
	// allowedTools restricts the turn's tool advertisement and execution;
	// nil keeps the full registry (explicit and proactive replies).
	allowedTools []string
	// completeAfterSideEffect ends a restricted run on the first
	// successfully applied side effect (reaction-only turns).
	completeAfterSideEffect bool
	// typingFallback lets the no-preview typing indicator run. Only the
	// explicit turn sets it: unsolicited proactive participation must not
	// announce itself with a typing indicator, with or without previews.
	typingFallback bool
	// persona carries the proactive operation's captured persona into the
	// generation request: every tool-loop iteration renders the system
	// prompt from it instead of resolving settings and the template body
	// live, so the turn keeps describing the character its operation
	// started with. Nil keeps the ordinary live rendering (explicit turns).
	persona *llm.CapturedPersona
	// scheduled is the scheduled task a TriggerScheduled turn runs; its
	// instruction block replaces the triggering message in the reply
	// context. Nil for every other turn.
	scheduled *llmcontext.ScheduledTask
	// replyPrefix starts the delivered text and its history record (a
	// scheduled task's post). Empty keeps the model's text as it is.
	replyPrefix string
}

// turnFailure is the bounded failure classification of one conversation
// turn, computed inside the pipeline where the error is fresh.
type turnFailure uint8

const (
	turnFailureNone turnFailure = iota
	turnFailureTimeout
	turnFailureCancelled
	turnFailureGeneration
	turnFailureDelivery
	// turnFailureHistory marks a turn that could not read the conversation
	// history, or whose history backend restarted under it. The turn fails
	// closed and shows nothing to the chat; the model and tools may have run
	// before that, and side effects already applied stay.
	turnFailureHistory
)

// errHistoryUnreadable tags a reply-context failure caused by the history
// store, as opposed to cancellation or a deadline. The pipeline answers it
// with silence instead of a generic generation error.
var errHistoryUnreadable = errors.New("conversation history is unreadable")

// turnEffects is the statistics-facing summary of one conversation turn.
// The per-call classifications are mutually exclusive at the tool level
// (each successful call contributes to exactly one of reaction confirmed /
// other side effect / neither), while the turn-level flags may co-occur: a
// reply turn with a successful reaction and another side-effecting tool
// sets both. Effect flags are counted regardless of completion — a partial
// success (reaction applied, generation failed) reports both the flag and
// the failure.
type turnEffects struct {
	ReactionConfirmed         bool
	TextConfirmed             bool
	OtherSideEffectsConfirmed bool
	Failure                   turnFailure
}

// turnFailureFromError classifies a turn's terminal error. The pipeline's
// processing deadline surfaces as ErrRequestTimeout (not the bare
// context sentinel) on two of its three branches, so that identity leads;
// in-flight backend aborts keep context.Canceled in their chain.
func turnFailureFromError(err error) turnFailure {
	switch {
	case err == nil:
		return turnFailureNone
	case errors.Is(err, errHistoryUnreadable):
		return turnFailureHistory
	case errors.Is(err, ErrRequestTimeout):
		return turnFailureTimeout
	case errors.Is(err, context.Canceled):
		return turnFailureCancelled
	default:
		return turnFailureGeneration
	}
}

// turnEffectsFromToolCalls derives the effect flags from the run's
// authoritative tool-call records. set_reaction success is the reaction
// fact; any OTHER successful side-effecting definition is the other-side
// effect fact (read-only tools also return OK and are excluded by the
// SideEffecting metadata).
func turnEffectsFromToolCalls(records []tooluse.ToolCallRecord) (reaction, other bool) {
	for _, record := range records {
		if record.Status != execution.StatusOK {
			continue
		}
		if record.Name == "set_reaction" {
			reaction = true

			continue
		}
		if record.SideEffecting {
			other = true
		}
	}

	return reaction, other
}

// effectsFromCalls builds the summary from the run's tool records plus the
// text-delivery fact.
func effectsFromCalls(records []tooluse.ToolCallRecord, textConfirmed bool) turnEffects {
	effects := turnEffects{TextConfirmed: textConfirmed}
	effects.ReactionConfirmed, effects.OtherSideEffectsConfirmed = turnEffectsFromToolCalls(records)

	return effects
}

// turnTarget is everything the conversation-turn core needs to know about
// where a turn runs and who triggered it, so that the core never reads a
// Telegram message itself. The explicit and proactive wrappers fill it from
// the triggering message (turnTargetFromMessage); a turn without a triggering
// message (a scheduled task) fills it directly: its chat and topic, no
// ReplyToMessageID, no User, no MediaGroupID and no ReplyToMessage.
type turnTarget struct {
	// ChatID is the chat the turn runs in and delivers to.
	ChatID int64
	// ChatType and ChatTitle describe the chat in the reply context and the
	// preview run.
	ChatType  string
	ChatTitle string
	// TopicID is the forum topic of the conversation scope; 0 outside topics.
	TopicID int
	// ReplyToMessageID is the message every reply of the turn answers: the
	// trigger message's ID, also the preview run's trigger.
	ReplyToMessageID int
	// ReplyToMessage is the message the trigger itself replied to; it is
	// stored as the quote of the recorded bot reply. Nil when absent.
	ReplyToMessage *t.Message
	// User is the sender shown to the model in the reply context; zero when
	// the turn has no human sender.
	User llmcontext.UserContext
	// MediaGroupID is the trigger's media group, handed to the tools as the
	// requester's media group.
	MediaGroupID string
}

// turnTargetFromMessage builds the target of a turn triggered by message: the
// chat, topic, reply-to ID, sender and media group are copied verbatim.
func turnTargetFromMessage(message t.Message) turnTarget {
	var user llmcontext.UserContext
	if message.From != nil {
		user = llmcontext.UserContext{
			Username:  message.From.Username,
			FirstName: message.From.FirstName,
			LastName:  message.From.LastName,
			IsPremium: message.From.IsPremium,
		}
	}

	return turnTarget{
		ChatID:           message.Chat.ID,
		ChatType:         message.Chat.Type,
		ChatTitle:        message.Chat.Title,
		TopicID:          message.MessageThreadID,
		ReplyToMessageID: message.MessageID,
		ReplyToMessage:   message.ReplyToMessage,
		User:             user,
		MediaGroupID:     message.MediaGroupID,
	}
}

// scope is the conversation scope of the target.
func (tg turnTarget) scope() state.ConversationScope {
	return state.ConversationScope{ChatID: tg.ChatID, TopicID: tg.TopicID}
}

// sendMessage is the minimal Telegram message the shared send, reply-
// parameter and history-recording helpers read: chat, topic, reply-to ID and
// the quoted message. Those helpers take a message because many other
// callers pass a real one; the core hands them this projection of its target
// and never the trigger message.
func (tg turnTarget) sendMessage() t.Message {
	return t.Message{
		MessageID:       tg.ReplyToMessageID,
		MessageThreadID: tg.TopicID,
		Chat:            t.Chat{ID: tg.ChatID, Type: tg.ChatType, Title: tg.ChatTitle},
		ReplyToMessage:  tg.ReplyToMessage,
	}
}

// runConversationTurn runs the shared generation-turn pipeline for a turn
// triggered by message: it builds the turn target from the message and runs
// the message-free core. Explicit and proactive turns call it.
func (b *Bot) runConversationTurn(ctx context.Context, message t.Message, userMessageData state.Message, resolved adminconfig.ResolvedChatConfig, opts turnOptions) turnEffects {
	return b.runTurn(ctx, turnTargetFromMessage(message), userMessageData, resolved, opts)
}

// runTurn is the shared generation-turn pipeline: preview
// registration, history summarization, reply-context construction, the
// tool loop, error presentation, delivery, and history recording. Explicit
// and proactive turns share it; the options carry the per-kind policies.
// The caller supplies the base context (the handler context for explicit
// turns, the task deadline context for proactive ones), the target and the
// message data built once for the operation. It returns the turn's effect
// summary for statistics; explicit callers may ignore it.
func (b *Bot) runTurn(ctx context.Context, target turnTarget, userMessageData state.Message, resolved adminconfig.ResolvedChatConfig, opts turnOptions) turnEffects {
	// The send, reply and history helpers below take a message; they read
	// only what the target carries (see turnTarget.sendMessage).
	message := target.sendMessage()
	chatID := tu.ID(target.ChatID)

	// The turn's epoch pin: the one set at ingress, or a new one. Every
	// history read of the turn checks it, and it fails when the history
	// backend restarted under the turn (docs/specs/history_service_integration.md §3).
	ctx, pin := state.WithEpochPin(ctx)

	// The preview starts before preprocessing so the neutral indicator
	// covers the entire run, history summarization included. It returns nil
	// (and everything below no-ops) when previews are off or the turn runs
	// without one.
	var run *previewRun
	if opts.withPreview {
		run = b.previews.RunFor(RunInfo{
			RunID:            execution.NewRunID(),
			ChatID:           target.ChatID,
			TopicID:          target.TopicID,
			TriggerMessageID: target.ReplyToMessageID,
			ChatType:         target.ChatType,
			Mode:             resolved.PreviewMode,
			KeepToolHistory:  resolved.KeepToolHistory,
		})
		defer run.Close() // safety net: state cleanup on every exit path
	}

	// One settings snapshot bounds the whole turn: its deadline and its
	// history window.
	runtime := resolved.Runtime
	timeout := runtime.ProcessingTimeout
	b.maybeSummarizeHistory(ctx, message, opts.errorPolicy == silentErrors, runtime, imageRecognitionOf(resolved))
	logger := b.loggerFromContext(ctx)
	logger.Debug("handling mention")

	var llmReply string
	var usage *llm.TokenUsage
	var toolCalls []tooluse.ToolCallRecord
	var advertisedTools []string
	var intentionalSilence bool
	var err error

	// The tool statistics epoch is captured BEFORE the run: a reset while the
	// turn is in flight drops the whole turn's tool observation.
	toolEpoch := b.stats.ToolEpoch()

	turnWork := func(ctx context.Context) error {
		requestContext, ctxErr := b.replyCtx.BuildReplyContext(ctx, llmcontext.ReplyInput{
			Chat: llmcontext.ChatContext{
				Title: target.ChatTitle,
				Type:  target.ChatType,
			},
			User:           target.User,
			Scope:          target.scope(),
			CurrentMessage: userMessageData,
			Trigger:        opts.trigger,
			Scheduled:      opts.scheduled,
			// Only the restricted reaction turn completes on a side effect;
			// its model must know text is pointless before it writes any.
			ReactionOnly: opts.completeAfterSideEffect,
			Window:       llmcontext.WindowFor(runtime.HistoryWindow, runtime.HistorySummaryThreshold),
			Images:       imageRecognitionOf(resolved),
		})
		if ctxErr != nil {
			if errreport.IsContextError(ctxErr) {
				return ctxErr
			}

			return fmt.Errorf("%w: %w", errHistoryUnreadable, ctxErr)
		}

		// A captured persona freezes the character for the whole proactive
		// operation, across every tool-loop iteration; nil keeps the
		// ordinary live rendering (explicit turns).
		requestContext.Persona = opts.persona

		llmCtx, cancel := b.withProcessingDeadline(ctx, timeout)
		defer cancel()

		result, runErr := b.tools.ReplyWithTools(llmCtx, tooluse.ChatRequest{
			ChatTitle:      target.ChatTitle,
			Scope:          target.scope(),
			PromptScope:    llm.PromptScope{ChatID: target.ChatID},
			ReplyContext:   requestContext,
			RequestMessage: userMessageData,
			RunID:          run.ID(),
			// The model selection comes from the chat config resolved when
			// this message was accepted; it stays fixed for the whole turn.
			TurnConfig: llm.TurnConfig{
				GenerationModel:         resolved.ChatModel,
				SystemOneModel:          resolved.SystemOneModel,
				WebSearchEnabled:        resolved.WebSearchEnabled,
				URLFetchPolicy:          resolved.URLFetchPolicy,
				ImageGenerationEnabled:  resolved.ImageGenerationEnabled,
				ImageGenerationModel:    resolved.ImageGenerationModel,
				ImageRecognitionEnabled: resolved.ImageRecognitionEnabled,
				ScheduledTasksEnabled:   resolved.ScheduledTasksEnabled,
				Runtime:                 &runtime,
			},
			RequesterMediaGroupID:   target.MediaGroupID,
			AllowedTools:            opts.allowedTools,
			CompleteAfterSideEffect: opts.completeAfterSideEffect,
			// Silent turns sanitize generation diagnostics at every layer:
			// provider error bodies can echo chat content, and nothing
			// user-initiated is waiting on the details.
			SilentErrors: opts.errorPolicy == silentErrors,
			// The trigger is derived from Telegram metadata (mention, reply,
			// private chat vs the participation engine), never from the model.
			Proactive: opts.trigger == llmcontext.TriggerProactive,
			// Likewise the scheduled origin of the request metrics.
			Scheduled: opts.trigger == llmcontext.TriggerScheduled,
		})
		llmReply, usage, err = result.Reply, result.Usage, runErr
		toolCalls = result.ToolCalls
		advertisedTools = result.AdvertisedTools
		intentionalSilence = result.IntentionalSilence

		return runErr
	}

	// The typing fallback covers turns without an active preview run
	// (explicit turns, and replies when previews are off). Proactive turns
	// suppress it entirely: a silent reaction must not announce itself as
	// an incoming reply.
	if opts.typingFallback {
		err = b.runWithPreviewTimeout(ctx, chatID, run, timeout, turnWork, func() bool { return intentionalSilence })
	} else {
		deadlineCtx, cancel := b.withProcessingDeadline(ctx, timeout)
		defer cancel()
		err = b.withinProcessingDeadline(deadlineCtx, turnWork, func() bool { return intentionalSilence })
	}

	// A turn that never read its history never ran the model or any tool:
	// it is a storage failure, not a tool-run observation.
	historyFailed := errors.Is(err, errHistoryUnreadable)

	// One authoritative tool-statistics observation per turn on every exit
	// path (success, silence, failure, cancellation, timeout), recorded after
	// the loop and before any final text delivery.
	if !historyFailed {
		b.recordToolTurn(toolEpoch, target.ChatID, opts.trigger, resolved.ChatModel, advertisedTools, toolCalls, err)
	}

	// A history backend that restarted under the turn is treated as
	// unreadable history, ahead of any generation error: what the turn read
	// may come from two histories. Side effects already applied stay.
	var generationErr error
	if pinErr := pin.Err(); pinErr != nil {
		// A generation error the restart overrides is still worth a log field.
		if !historyFailed && !errors.Is(err, pinErr) {
			generationErr = err
		}
		historyFailed, err = true, pinErr
	}

	if historyFailed {
		// Fail closed: with unreadable history any answer would be built on
		// partial context. The preview is removed and nothing is sent — no
		// error notice, for explicit and proactive turns alike. The log
		// carries error classes and identifiers only: a generation error is
		// as content-free here as in the failure logs below (silent turns
		// sanitize it at the source).
		run.Fail()
		fields := []any{"chat_id", target.ChatID, "topic_id", target.TopicID}
		if generationErr != nil {
			fields = append(fields, "generation_error", generationErr)
		}
		b.reportError(logger, "cannot read history for turn", err, fields...)

		// Tools that ran before the restart did apply their side effects.
		effects := effectsFromCalls(toolCalls, false)
		effects.Failure = turnFailureHistory

		return effects
	}

	if err != nil {
		effects := effectsFromCalls(toolCalls, false)
		effects.Failure = turnFailureFromError(err)

		if opts.errorPolicy == silentErrors {
			// Proactive turns fail silent: no user-facing notices, no
			// fallback provider — content-free diagnostics only. The failed
			// turn's preview message is deleted: an unsolicited working
			// indicator must not outlive an unsolicited turn.
			run.Fail()
			// A timeout is already counted in the LLM timeout statistics and
			// is not reported as a defect, as on the explicit path below;
			// neither is a model cleared after the operation started.
			// The turn is unsolicited (proactive or scheduled), so the
			// message names neither. A cancelled turn is the shutdown (or a
			// cancelled caller) ending it, an expected end that is not an
			// error.
			switch {
			case effects.Failure == turnFailureCancelled:
				logger.Info("unsolicited turn cancelled", "trigger", opts.trigger, "error", err)
			case errors.Is(err, ErrRequestTimeout) || errors.Is(err, llm.ErrModelNotConfigured):
				logger.Error("unsolicited turn failed", "trigger", opts.trigger, "error", err)
			default:
				b.reportError(logger, "unsolicited turn failed", err, "trigger", opts.trigger)
			}

			return effects
		}

		run.Discard()

		if errors.Is(err, ErrRequestTimeout) {
			logger.Error("llm request timed out", "chat_id", target.ChatID, "error", err)
			_, _ = b.sendMessage(ctx, b.reply(message, tu.Message(
				chatID,
				fmt.Sprintf("LLM request timed out after %s. Try again later.", adminconfig.FormatDuration(timeout)),
			)))

			return effects
		}

		if errors.Is(err, llm.ErrModelNotConfigured) {
			// TODO(#230): this is the operator state a models.unavailable
			// adminalert should surface; the user only gets the hint.
			logger.Warn("reply refused: no chat model is selected", "chat_id", target.ChatID)
			_, _ = b.sendMessage(ctx, b.reply(message, tu.Message(chatID, noChatModelText)))

			return effects
		}

		b.reportError(logger, "cannot get reply from llm connector", err)

		_, _ = b.sendMessage(ctx, b.reply(message, tu.Message(
			chatID,
			"LLM request error. Try again later.",
		)))

		return effects
	}

	if usage != nil {
		b.stats.AddUsage(usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, usage.Cost)
	}
	if intentionalSilence {
		run.Discard()

		return effectsFromCalls(toolCalls, false)
	}

	logger.Debug("sending llm reply", "reply_length", len(llmReply))

	if strings.TrimSpace(llmReply) == "" {
		logger.Debug("llm interaction completed without final text reply")
		run.CompleteNoText(toolCalls)

		return effectsFromCalls(toolCalls, false)
	}

	if opts.delivery == discardText {
		// The suppressed text is never published and never recorded in
		// history: the reaction-only outcome is the applied side effect, or
		// nothing.

		return effectsFromCalls(toolCalls, false)
	}

	// The prefix belongs to the post: what is delivered is what is recorded.
	llmReply = prefixReply(opts.replyPrefix, llmReply)

	// Join all preview writes before delivery: a 429 landing on a
	// still-in-flight preview call closes the chat's wire window only
	// through the gate, so it must be harvested into the gate before
	// delivery looks at it — otherwise the answer walks into a window that
	// had already opened. Quiescing also keeps a slow private draft from
	// landing after the answer and resurrecting the working preview below
	// it; group previews freeze at their last state until FinalDelivered
	// deletes them. With previews off this is a no-op.
	run.Quiesce()

	// The gate itself is consulted inside deliverFinalReply, under its
	// bounded delivery budget: an outstanding backoff is waited out there,
	// and a 429 the send draws is absorbed, waited, and redelivered by the
	// same helper — a preliminary wait here would run unbounded against a
	// backoff larger than the budget.
	sent, err := b.deliverFinalReply(ctx, message, llmReply, toolCalls, resolved)
	if err != nil {
		if opts.errorPolicy == silentErrors {
			run.Fail()
		} else {
			run.Discard()
		}

		b.reportError(logger, "cannot send reply message", err, "reply_length", len(llmReply))

		if opts.errorPolicy == explicitErrors {
			b.trySendReplyError(ctx, message)
		}

		effects := effectsFromCalls(toolCalls, false)
		effects.Failure = turnFailureDelivery

		return effects
	}

	run.FinalDelivered()

	replyMessageID := 0
	if sent != nil {
		replyMessageID = sent.MessageID
	}

	b.saveBotReplyToHistory(ctx, message, llmReply, replyMessageID)

	return effectsFromCalls(toolCalls, true)
}

// blockMarkdownStart matches a first line that opens a markdown block: a
// heading, a list item, a quote, a code fence or indented code, a table row
// or a thematic break. A prefix glued to such a line would end the block
// syntax.
var blockMarkdownStart = regexp.MustCompile("^(?:" +
	`\s{4,}\S|\t|` + // indented code
	`\s*#{1,6}(?:\s|$)|` + // heading
	`\s*[-*+]\s|` + // bullet
	`\s*\d{1,9}[.)]\s|` + // ordered item
	`\s*>|` + // quote
	"\\s*(?:```|~~~)|" + // code fence
	`\s*\||` + // table row
	`\s*(?:-{3,}|\*{3,}|_{3,})\s*$` + // thematic break
	")")

// prefixReply puts a post's prefix in front of the model's text. On the same
// line it would turn a reply that starts with a block marker (a heading, a
// list item, a quote, a code fence) into plain text, so such a reply gets the
// prefix on a line of its own, followed by a blank line.
func prefixReply(prefix, reply string) string {
	if prefix == "" {
		return reply
	}

	firstLine, _, _ := strings.Cut(reply, "\n")
	if blockMarkdownStart.MatchString(firstLine) {
		return strings.TrimRight(prefix, " ") + "\n\n" + reply
	}

	return prefix + reply
}
