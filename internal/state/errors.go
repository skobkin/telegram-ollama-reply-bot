package state

import "errors"

// Storage errors. They are the typed vocabulary of the storage contract (see
// docs/specs/history_storage_contract.md §6); callers match them with
// errors.Is. Cancellation and deadline errors pass through unchanged.
var (
	// ErrNotFound reports a missing stream or message where absence is not an
	// in-band result. It is reserved: no current operation returns it (a
	// summary commit to a missing stream is ErrStale, reads report absence
	// in-band).
	ErrNotFound = errors.New("state: not found")
	// ErrStale reports a conflicting or outdated mutation, for example a
	// summary commit against a changed history revision.
	ErrStale = errors.New("state: stale")
	// ErrUnavailable reports that the backend cannot be reached. Retryable
	// within the caller's deadline.
	ErrUnavailable = errors.New("state: unavailable")
	// ErrIncompatible reports rejected credentials or a protocol mismatch.
	// Never retried.
	ErrIncompatible = errors.New("state: incompatible")
	// ErrEpochChanged reports that the backend restarted since the caller's
	// expected epoch.
	ErrEpochChanged = errors.New("state: epoch changed")
	// ErrInvalid reports invalid input.
	ErrInvalid = errors.New("state: invalid")
)

// AppendStatus is the in-band outcome of an append.
type AppendStatus int

const (
	// AppendStored means the message was added to the history.
	AppendStored AppendStatus = iota + 1
	// AppendAlreadyPresent means a message with the same chat and message ID
	// was already stored; nothing changed.
	AppendAlreadyPresent
	// AppendQueued means a write outbox accepted the message and will store
	// it later; it cannot be read yet. Only the outbox returns it.
	AppendQueued
)

// AppendResult is the result of ConversationStore.AppendMessage.
type AppendResult struct {
	Status AppendStatus
}

// ReactionStatus is the in-band outcome of a reaction update.
type ReactionStatus int

const (
	// ReactionTargetMissing means the target message is not retained (or is
	// not a valid target); nothing was recorded.
	ReactionTargetMissing ReactionStatus = iota + 1
	// ReactionApplied means the reaction change was recorded.
	ReactionApplied
	// ReactionUnchanged means the identical reaction was already recorded.
	ReactionUnchanged
	// ReactionStale means a newer update for the same user and message was
	// already applied; nothing changed.
	ReactionStale
)

// ReactionResult is the result of SetMessageReactions and SetBotReaction.
type ReactionResult struct {
	Status ReactionStatus
}

// Resolved reports whether the update was settled: everything except a
// missing target counts, including stale and unchanged outcomes.
func (r ReactionResult) Resolved() bool {
	return r.Status != ReactionTargetMissing
}
