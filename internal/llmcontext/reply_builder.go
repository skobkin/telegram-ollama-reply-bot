package llmcontext

import (
	"context"
	"fmt"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/state"
)

type TriggerKind string

const (
	TriggerMention TriggerKind = "mention"
	TriggerReply   TriggerKind = "reply"
	TriggerPrivate TriggerKind = "private"
	// TriggerProactive marks a turn the bot started on its own: the engine
	// evaluated a non-explicit message and decided to participate.
	TriggerProactive TriggerKind = "proactive"
)

type HydrateFunc func(context.Context, []state.Message, ImageRecognition) []state.Message

// ImageRecognition is one operation's image recognition setting, from its
// settings snapshot: whether images are described, and by which recognizer.
//
// REBASE(#231): the hydrate closure gets the image recognition setting of
// the operation's snapshot. Keep passing it when history reads gain a
// context and typed errors. The proactive decision hydrates with CachedOnly
// set while the "Describe images before deciding" switch is off: keep that
// variant on the decision-history read (#232). Remove this note after the
// rebase.
type ImageRecognition struct {
	Enabled    bool
	Recognizer string
	// CachedOnly limits description to what the image cache already holds:
	// the recognizer is never called, and an image without a cached
	// description is left as it is (an empty Image), so a later turn still
	// describes it. It has no effect while Enabled is false.
	CachedOnly bool
}

type ReplyInput struct {
	Chat           ChatContext
	User           UserContext
	Scope          state.ConversationScope
	CurrentMessage state.Message
	Trigger        TriggerKind
	// ReactionOnly marks the restricted proactive reaction turn: the only
	// permitted outcome is a set_reaction call on the trigger message or
	// doing nothing, and the system hint says so. Any text the run produces
	// is discarded by the pipeline.
	ReactionOnly bool
	// Window bounds the history of this operation, from its settings
	// snapshot.
	Window Window
	// Images is the operation's image recognition setting.
	Images ImageRecognition
}

// Window bounds the history one operation forwards to a model. It comes
// from the settings snapshot of the operation, so a settings change never
// resizes an operation already running.
//
// REBASE(#231): the window and the decision limit are per operation and come
// from the settings snapshot. Keep them per call when history reads gain a
// context and typed errors. Remove this note after the rebase.
type Window struct {
	// Recent is the newest messages kept while no summary exists; 0 keeps
	// the whole history (summarization off).
	Recent int
	// SummaryTail bounds the raw tail forwarded while a summary exists.
	// Normal operation keeps the unsummarized tail within the summarization
	// window, but a cleared-summary rebuild commits chunks incrementally, so
	// a partial summary can leave a long raw middle — forwarding all of it
	// to the reply model could exceed its context window. 0 means unbounded.
	SummaryTail int
}

// WindowFor derives the window from the history window and summarize
// threshold settings: the summary tail allows two summarize steps of slack.
// A history window of 0 keeps the whole history even after an earlier
// summary: summarization has stopped, so a clamped tail would drop messages
// for good.
func WindowFor(historyWindow, summaryThreshold int) Window {
	if historyWindow <= 0 {
		return Window{}
	}

	return Window{
		Recent:      max(historyWindow, 0),
		SummaryTail: max(historyWindow+2*summaryThreshold, 0),
	}
}

type ChatContext struct {
	Title       string
	Description string
	Type        string
}

type UserContext struct {
	Username  string
	FirstName string
	LastName  string
	IsPremium bool
}

type ReplyBuilder struct {
	history state.ConversationStore
	hydrate HydrateFunc
}

func NewReplyBuilder(history state.ConversationStore, hydrate HydrateFunc) *ReplyBuilder {
	if history == nil {
		panic("history store is required")
	}
	if hydrate == nil {
		panic("hydrate function is required")
	}

	return &ReplyBuilder{history: history, hydrate: hydrate}
}

// BuildReplyContext assembles the reply context from the stored history. A
// store error is returned as is: the reply must not be built from partial
// history.
func (b *ReplyBuilder) BuildReplyContext(ctx context.Context, input ReplyInput) (llm.ChatReplyContext, error) {
	snapshot, err := b.history.Snapshot(ctx, input.Scope)
	if err != nil {
		return llm.ChatReplyContext{}, fmt.Errorf("read history snapshot: %w", err)
	}
	metadata := retainedMetadata(snapshot.Messages)
	history := b.hydrate(ctx, boundedMessages(snapshot, input.Window), input.Images)
	current := hydrateOne(ctx, input.CurrentMessage, input.Images, b.hydrate)

	result := llm.ChatReplyContext{
		SystemHint:      renderSystemHint(input),
		EarlierSummary:  snapshot.EarlierSummary,
		RetainedHistory: metadata,
		History:         messagesToLLM(history),
		UserMessage:     messageToLLM(current),
	}

	return result, nil
}

// DecisionHistory returns the bounded, hydrated history snapshot of one
// conversation: the reply window's bounding and hydration, without a system
// hint or a current-message slot — a proactive decision carries its target
// separately and excludes it by message ID — then capped to the newest limit
// messages (0 means no cap), hydrated with the operation's image setting.
// The second value is the committed summary of the trimmed prefix ("" when
// the full history is present). Messages between that summary and a cap
// below the window are not shown to the decision. A store error is returned
// as is. ctx bounds the store read; hydrationCtx bounds the image recognition
// of the hydration, which a proactive decision runs on its own shared
// recognition deadline.
func (b *ReplyBuilder) DecisionHistory(ctx, hydrationCtx context.Context, scope state.ConversationScope, window Window, limit int, images ImageRecognition) ([]state.Message, string, error) {
	snapshot, err := b.history.Snapshot(ctx, scope)
	if err != nil {
		return nil, "", fmt.Errorf("read history snapshot: %w", err)
	}
	messages := boundedMessages(snapshot, window)
	if limit > 0 && len(messages) > limit {
		// Capped before hydration: images outside the cap are never described.
		messages = messages[len(messages)-limit:]
	}

	return b.hydrate(hydrationCtx, messages, images), snapshot.EarlierSummary, nil
}

// boundedMessages applies a window to one store snapshot: from the summary
// boundary, or the recent window when no summary exists, with the
// partial-summary tail clamp mid-rebuild.
func boundedMessages(snapshot state.ConversationSnapshot, window Window) []state.Message {
	start := snapshot.SummaryMessageCount
	if start < 0 {
		start = 0
	}
	if start > len(snapshot.Messages) {
		start = len(snapshot.Messages)
	}
	if snapshot.EarlierSummary == "" {
		// No summary: bound to the recent window when one is configured.
		// With summarization disabled entirely (limit 0) the full history
		// stays available — nothing omitted here ever returns via a summary.
		if window.Recent > 0 {
			start = len(snapshot.Messages) - window.Recent
			if start < 0 {
				start = 0
			}
		}
	} else if window.SummaryTail > 0 && len(snapshot.Messages)-start > window.SummaryTail {
		// Partial summary mid-rebuild: the committed prefix is covered by
		// the summary, so keep the reply context on the newest tail instead
		// of forwarding the whole unsummarized middle. The middle returns as
		// summarization catches up.
		start = len(snapshot.Messages) - window.SummaryTail
	}

	return snapshot.Messages[start:]
}

func RenderMessagesPlainText(messages []state.Message) string {
	var sb strings.Builder

	for _, msg := range messages {
		sb.WriteString(renderMessagePlainText(msg))
		sb.WriteString("\n")
	}

	return sb.String()
}

func hydrateOne(ctx context.Context, msg state.Message, images ImageRecognition, hydrate HydrateFunc) state.Message {
	hydrated := hydrate(ctx, []state.Message{msg}, images)
	if len(hydrated) == 0 {
		return msg
	}

	return hydrated[0]
}

func renderSystemHint(input ReplyInput) string {
	var lines []string

	lines = append(lines, "Context hints:")
	lines = append(lines, "- Chat type: "+quotedOrUnknown(input.Chat.Type)+".")

	if input.Chat.Title != "" {
		lines = append(lines, "- Chat title: "+quoteValue(input.Chat.Title)+".")
	}

	if input.Chat.Description != "" {
		lines = append(lines, "- Chat description: "+quoteValue(input.Chat.Description)+".")
	}

	if input.Trigger != "" {
		lines = append(lines, "- Trigger: "+string(input.Trigger)+".")
	}

	if input.ReactionOnly {
		lines = append(lines, "- Reaction-only run: the only permitted outcomes are a set_reaction call on the current message or no action at all. Do not write a text reply — any text is discarded and never delivered.")
	}

	if input.Scope.TopicID != 0 {
		lines = append(lines, "- The current request is inside a Telegram topic. Use only this topic's context.")
	}

	switch input.Chat.Type {
	case "group", "supergroup":
		lines = append(lines, "- In group chats, reply only to the addressed user and current topic. Avoid summarizing the whole chat unless asked.")
	}

	lines = append(lines, "- User profile:")
	if input.User.FirstName != "" {
		lines = append(lines, "  First name: "+quoteValue(input.User.FirstName)+".")
	}
	if input.User.LastName != "" {
		lines = append(lines, "  Last name: "+quoteValue(input.User.LastName)+".")
	}
	if input.User.Username != "" {
		lines = append(lines, "  Username: @"+input.User.Username+".")
	}

	return strings.Join(lines, "\n")
}

func messagesToLLM(messages []state.Message) []llm.Message {
	if len(messages) == 0 {
		return make([]llm.Message, 0)
	}

	result := make([]llm.Message, 0, len(messages))
	for _, msg := range messages {
		result = append(result, messageToLLM(msg))
	}

	return result
}

func messageToLLM(message state.Message) llm.Message {
	role := llm.RoleUser
	if message.IsMe {
		role = llm.RoleAssistant
	}

	text := renderMessageForModel(message)

	return llm.Message{
		Role: role,
		Parts: []llm.Part{
			{Type: llm.PartTypeText, Text: text},
		},
	}
}

func renderMessageForModel(message state.Message) string {
	if message.IsMe {
		return renderAssistantMessage(message)
	}

	return renderMessagePlainText(message)
}

func renderAssistantMessage(message state.Message) string {
	var sb strings.Builder

	if message.HasImage {
		if message.Image != "" {
			sb.WriteString("[Image: ")
			sb.WriteString(message.Image)
			sb.WriteString("] ")
		} else {
			sb.WriteString("[Image] ")
		}
	}
	// The bot's own media is narrated as an action, not shown as a bracketed
	// placeholder: in an assistant turn the placeholder reads as something the
	// model wrote, and it learns to type `[Sticker: …]` instead of calling
	// send_sticker.
	if narration := message.Attachment.SentNarration(); narration != "" {
		sb.WriteString(narration)
		sb.WriteString(" ")
	}

	sb.WriteString(message.Text)
	sb.WriteString(renderReactionsSuffix(message.Reactions))

	return sb.String()
}

// renderReactionsSuffix renders the reactions stored on a history message so
// the model can take them into account, e.g. "\n[reactions: 👍 Alice, 👎 Bob]".
// Both directions are rendered identically: users' feedback on the bot's own
// messages, and reactions the bot itself set on a user's message via the
// set_reaction tool (where the displayed name is the bot's own).
func renderReactionsSuffix(reactions []state.Reaction) string {
	if len(reactions) == 0 {
		return ""
	}

	parts := make([]string, 0, len(reactions))
	for _, reaction := range reactions {
		parts = append(parts, reaction.Emoji+" "+reactionDisplayName(reaction))
	}

	return "\n[reactions: " + strings.Join(parts, ", ") + "]"
}

func reactionDisplayName(reaction state.Reaction) string {
	if name := strings.TrimSpace(reaction.Name); name != "" {
		return name
	}
	if reaction.Username != "" {
		return "@" + reaction.Username
	}

	return fmt.Sprintf("user #%d", reaction.UserID)
}

func renderMessagePlainText(message state.Message) string {
	var sb strings.Builder

	if message.ReplyTo != nil {
		sb.WriteString("> ")
		sb.WriteString(renderMessagePlainText(*message.ReplyTo))
		sb.WriteString("\n")
	}

	sb.WriteString(presentMessage(message))

	return sb.String()
}

func presentMessage(message state.Message) string {
	var sb strings.Builder

	sb.WriteString(message.Name)
	if message.Username != "" {
		sb.WriteString(" (@")
		sb.WriteString(message.Username)
		sb.WriteString(")")
	}
	sb.WriteString(": ")

	if message.HasImage {
		if message.Image != "" {
			sb.WriteString("[Image: ")
			sb.WriteString(message.Image)
			sb.WriteString("] ")
		} else {
			sb.WriteString("[Image] ")
		}
	}
	writeAttachment(&sb, message)

	sb.WriteString(message.Text)
	sb.WriteString(renderReactionsSuffix(message.Reactions))

	return sb.String()
}

// writeAttachment renders the non-text content of a message inline, in the
// same place and style as the image placeholder: `[Poll: "Dinner?" — Pizza /
// Sushi] `. Attachment-only messages (a bot-sent poll, a user's sticker) are
// thereby never empty in the prompt.
func writeAttachment(sb *strings.Builder, message state.Message) {
	if placeholder := message.Attachment.Placeholder(); placeholder != "" {
		sb.WriteString(placeholder)
		sb.WriteString(" ")
	}
}

func quoteValue(value string) string {
	return `"` + value + `"`
}

func quotedOrUnknown(value string) string {
	if value == "" {
		return `"unknown"`
	}

	return quoteValue(value)
}

func retainedMetadata(messages []state.Message) *llm.ConversationMetadata {
	result := &llm.ConversationMetadata{RetainedMessages: len(messages)}
	missingTime := false
	for _, message := range messages {
		at := message.CreatedAt
		if at.IsZero() {
			missingTime = true

			continue
		}
		if result.OldestMessageAt.IsZero() || at.Before(result.OldestMessageAt) {
			result.OldestMessageAt = at.UTC()
		}
		if result.NewestMessageAt.IsZero() || at.After(result.NewestMessageAt) {
			result.NewestMessageAt = at.UTC()
		}
	}
	// With unknown timestamps, exact retained bounds cannot be asserted.
	if missingTime {
		result.OldestMessageAt = time.Time{}
		result.NewestMessageAt = time.Time{}
	}

	return result
}
