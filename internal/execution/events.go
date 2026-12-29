// Package execution provides a small, typed, in-process event mechanism for
// observing the bot's conversation runs, LLM generation steps, tool calls,
// and Telegram interaction observations such as reaction changes. Producers
// publish events through a Dispatcher; subscribers (such as the Telegram
// progress-preview renderer) consume them without coupling execution logic
// to presentation.
//
// Events describe execution state and completed actions. They are transient:
// nothing in this package persists anything, and event payloads deliberately
// exclude tool arguments, tool results, prompts, secrets, and raw error
// strings. Failure events carry short stable reason classifiers only.
package execution

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

const runIDLengthBytes = 8

// Event is the sealed set of execution events. The unexported marker keeps
// the set closed; new event families (e.g. interaction events) join this
// package without changes to the delivery machinery.
type Event interface {
	isExecutionEvent()
}

// RunContext correlates every event of one processing run. It is embedded by
// value in every event so subscribers can group events per run and keep
// concurrent runs in the same chat isolated from each other. Interaction
// events (ReactionChanged) embed it with only ChatID set: they are
// observations of Telegram activity, not correlated to a run.
type RunContext struct {
	// RunID uniquely identifies one processing run.
	RunID string
	// ChatID is the Telegram chat the run serves.
	ChatID int64
	// TopicID is the forum topic of the run (0 when the chat has no topics).
	TopicID int
	// MessageID is the originating user message (0 when not message-bound).
	MessageID int
}

// Tool completion statuses. A tool is successful only when its actual result
// indicates success — a nil Go error with a structured error result is still
// a failure.
//
// StatusEmpty is a SUCCESSFUL status: the tool ran and validly found nothing
// (an empty search or listing). Statistics count it as a success, never a
// failure.
const (
	StatusOK    = "ok"
	StatusEmpty = "empty"
	StatusError = "error"
)

// Succeeded reports whether a completion status is a successful one.
func Succeeded(status string) bool {
	return status == StatusOK || status == StatusEmpty
}

// Run failure reason classifiers. RunFailed never carries raw error strings.
const (
	// ReasonPrepare: building the LLM request failed before any generation.
	ReasonPrepare = "prepare"
	// ReasonBackend: the LLM backend returned an error.
	ReasonBackend = "backend"
	// ReasonTimeout: the processing deadline was exceeded.
	ReasonTimeout = "timeout"
	// ReasonCancelled: the run was cancelled via its context.
	ReasonCancelled = "cancelled"
	// ReasonLoopLimit: the tool loop iteration limit was reached.
	ReasonLoopLimit = "loop_limit"
	// ReasonNoChoices: the backend returned no usable choices.
	ReasonNoChoices = "no_choices"
)

// NewRunID returns a random run identifier (hex, mirroring the request ID
// format). It never fails: if the cryptographic source is unavailable it
// degrades to a time-based value, because a run ID only needs uniqueness
// within the process lifetime.
func NewRunID() string {
	buf := make([]byte, runIDLengthBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("run-%x", time.Now().UnixNano())
	}

	return hex.EncodeToString(buf)
}

// RunStarted marks the beginning of a processing run.
type RunStarted struct {
	RunContext
	At time.Time
}

// RunCompleted marks a successful run completion. ReplyLength is the length
// of the final answer text in runes; it is 0 for side-effect-only completions
// (e.g. a tool performed an action and no text was produced).
type RunCompleted struct {
	RunContext
	At          time.Time
	Duration    time.Duration
	ReplyLength int
}

// RunFailed marks a failed run. Reason is a short stable classifier (see the
// Reason* constants) — never a raw error string, which could expose backend
// or tool internals.
type RunFailed struct {
	RunContext
	At       time.Time
	Duration time.Duration
	Reason   string
}

// GenerationStarted marks the beginning of one LLM generation step within a
// run. Iteration is the zero-based tool-loop iteration index.
type GenerationStarted struct {
	RunContext
	At        time.Time
	Iteration int
}

// GenerationCompleted marks one successful LLM generation step. FinishReason
// is the backend finish reason (e.g. "stop", "tool_calls"); ToolCallCount is
// the number of tool calls requested by the step.
type GenerationCompleted struct {
	RunContext
	At            time.Time
	Iteration     int
	Duration      time.Duration
	FinishReason  string
	ToolCallCount int
}

// ToolStarted marks the beginning of one tool invocation within a run.
// Internal reports whether the tool is classified as internal (context
// management); it is presentation metadata only.
type ToolStarted struct {
	RunContext
	At       time.Time
	CallID   string
	ToolName string
	Internal bool
}

// ToolCompleted marks the end of one tool invocation. Status is StatusOK or
// StatusError; Duration is the monotonic elapsed execution time. Events
// carry no arguments, results, or error details.
type ToolCompleted struct {
	RunContext
	At       time.Time
	CallID   string
	ToolName string
	Internal bool
	Duration time.Duration
	Status   string
	// Safe classifications only; never explanations, arguments or raw causes.
	ErrorCode  string
	ErrorClass string
	Retryable  bool
}

// TextDelta carries a fragment of streamed user-facing answer text. It is
// transient by nature: subscribers must never persist it. In the current
// phase there is no producer — it is the extension point for the deferred
// LLM streaming work.
type TextDelta struct {
	RunContext
	At   time.Time
	Text string
}

// ReactionChanged reports one authorized, relevant incoming Telegram
// reaction update targeting a message in a chat the bot serves. The
// handler does not verify the target is a stored bot reply — an eligible
// update on an unknown or no-longer-stored message still publishes.
//
// It is an interaction observation, not a run event: the embedded
// RunContext carries only ChatID (RunID empty — not run-bound; TopicID 0 —
// Telegram reaction updates carry no topic). TargetMessageID identifies
// the message targeted by the incoming reaction, not an originating
// message (contrast RunContext.MessageID).
//
// The event is published exactly once per eligible incoming update, after
// the synchronous history-mutation attempt, and never again during
// pending-reaction replay. It does NOT guarantee that the target message
// existed in history, that the change was applied rather than rejected as
// stale, or that a newer state was not committed afterwards: conversation
// history remains the authoritative state, mutated synchronously by the
// reaction pipeline, while delivery of this event is best-effort like
// every execution event. Nothing here triggers model generation.
//
// Reactions is the actor's complete tracked (whitelist-filtered) reaction
// set after the change, as exact Telegram emoji strings; an empty set
// means the actor's reactions were removed. Name and Username carry the
// display attribution the conversation-history rendering needs.
//
// The payload is immutable after publication: the publisher constructs a
// fresh Reactions slice and never mutates it afterwards. Events are
// transient and in-process; do not log actor names, usernames, or
// reaction payloads.
type ReactionChanged struct {
	RunContext
	At time.Time
	// TargetMessageID is the Telegram message ID of the message the
	// incoming reaction targets.
	TargetMessageID int
	// UserID is the reacting Telegram user.
	UserID int64
	// Name and Username are the actor's display attribution.
	Name     string
	Username string
	// UpdateID is Telegram's sequential update ID of the update the change
	// arrived in: the ordering authority for stale-update rejection per
	// user and target message.
	UpdateID int64
	// Reactions is the tracked emoji set after the change; empty = removal.
	Reactions []string
}

// MessageSent reports that a message became visible in a chat the bot
// serves — either a message the bot itself sent (ordinary replies, command
// answers, error notices, reminders, tool-created polls and dice) or a
// message a user sent (published at the update ingress). It exists so
// in-process consumers can react to chat activity without coupling send
// paths to them; the admin UI uses it to re-create a scrolled-away menu
// message.
//
// Like ReactionChanged it is an interaction observation, not a run event:
// the embedded RunContext carries only ChatID (RunID empty — sends are not
// run-bound; TopicID 0 — consumers key on the chat). MessageID is the
// Telegram message ID of the sent message, 0 when unknown (user ingress
// publishes before handler dispatch, and some send paths have no message
// ID). At carries no payload text — the event never includes message
// content.
//
// Delivery is best-effort and observational: publication never blocks or
// fails a send, subscribers must not treat it as a delivery receipt, and a
// dropped event is invisible. Nothing here triggers model generation.
type MessageSent struct {
	RunContext
	At time.Time
	// MessageID is the Telegram message ID of the message that was sent,
	// when the publisher knows it.
	MessageID int
}

// BotReactionSet reports that the bot itself set an outgoing reaction on a
// Telegram message, on behalf of a model-authored set_reaction tool call
// (issue #135). Unlike ReactionChanged it is not an incoming observation:
// it records a completed outgoing side effect.
//
// It is published only after Telegram confirmed the reaction and after the
// synchronous best-effort history-mutation attempt — even when the target
// message was no longer stored, so the event means "Telegram confirmed",
// not "history retained it". It is observational: delivery never influences
// the Telegram outcome, the stored state, or the run result, and the
// history write is never driven through this event. A failed or rejected
// reaction publishes nothing.
//
// The embedded RunContext is run-bound: it correlates the set_reaction call
// with the run that issued it, and its MessageID is the run's triggering
// message — which coincides with TargetMessageID in the current design
// (reactions always target the triggering message). This is the contrast
// with ReactionChanged, whose RunContext carries only ChatID.
//
// Never synthesized for incoming Telegram updates, and no Telegram UpdateID
// exists for it (bots do not observe their own reactions; the authoritative
// local record is written synchronously by the sender). Emoji is the exact
// whitelisted string sent to Telegram; no message text, user data, or raw
// API errors are included.
type BotReactionSet struct {
	RunContext
	At time.Time
	// TargetMessageID is the Telegram message ID the reaction was set on.
	TargetMessageID int
	// BotUserID is the bot's own Telegram user ID.
	BotUserID int64
	// Emoji is the exact supported emoji string that was set.
	Emoji string
}

func (RunStarted) isExecutionEvent()          {}
func (RunCompleted) isExecutionEvent()        {}
func (RunFailed) isExecutionEvent()           {}
func (GenerationStarted) isExecutionEvent()   {}
func (GenerationCompleted) isExecutionEvent() {}
func (ToolStarted) isExecutionEvent()         {}
func (ToolCompleted) isExecutionEvent()       {}
func (TextDelta) isExecutionEvent()           {}
func (ReactionChanged) isExecutionEvent()     {}
func (MessageSent) isExecutionEvent()         {}
func (BotReactionSet) isExecutionEvent()      {}

// RunContextOf extracts the run context carried by any event. Every event
// embeds one, so the switch is exhaustive over the sealed set.
func RunContextOf(event Event) RunContext {
	switch e := event.(type) {
	case RunStarted:
		return e.RunContext
	case RunCompleted:
		return e.RunContext
	case RunFailed:
		return e.RunContext
	case GenerationStarted:
		return e.RunContext
	case GenerationCompleted:
		return e.RunContext
	case ToolStarted:
		return e.RunContext
	case ToolCompleted:
		return e.RunContext
	case TextDelta:
		return e.RunContext
	case ReactionChanged:
		return e.RunContext
	case MessageSent:
		return e.RunContext
	case BotReactionSet:
		return e.RunContext
	default:
		return RunContext{}
	}
}
