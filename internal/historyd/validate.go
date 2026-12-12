package historyd

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// The daemon rejects only what it cannot represent or what would hurt it:
// a missing scope, an over-deep reply chain, invalid UTF-8 and the byte bounds
// below. Limits, cursors, ID lists and empty keywords pass through to the
// engine, which clamps them as the storage contract (spec §5) says, so both
// backends behave alike. A negative chat ID is a group chat, never invalid.
const (
	// maxReplyDepth bounds the nested ReplyTo chain of an appended message.
	maxReplyDepth = 3
	// maxMessageTextBytes bounds the text of every message in an append.
	maxMessageTextBytes = 64 << 10
	// maxImageDescriptionBytes bounds an image description, on a message
	// (Message.Image) and in the image cache.
	maxImageDescriptionBytes = 64 << 10
	// maxSummaryBytes bounds a summary commit.
	maxSummaryBytes = 1 << 20
	// maxURLs and maxURLBytes bound RememberSearchURLs.
	maxURLs     = 64
	maxURLBytes = 4096
	// maxKeywordBytes bounds one search keyword.
	maxKeywordBytes = 256
)

// MaxURLsPerRemember is the most URLs one RememberSearchURLs call carries to
// the daemon: the client keeps the newest ones (fitURLs), so a tool that
// remembers more in one call loses the oldest of what it just showed. The
// per-stream bound is the engine's own, as the daemon runs the memory store.
const MaxURLsPerRemember = maxURLs

// Validation errors wrap state.ErrInvalid with constant text: request content
// never reaches an error message.
var (
	errMissingScope         = invalid("missing scope or chat id")
	errInvalidUTF8          = invalid("string is not valid UTF-8")
	errReplyTooDeep         = invalid("reply chain too deep")
	errTextTooLarge         = invalid("message text too large")
	errDescriptionTooLarge  = invalid("image description too large")
	errSummaryTooLarge      = invalid("summary too large")
	errTooManyURLs          = invalid("too many URLs")
	errURLTooLarge          = invalid("URL too large")
	errKeywordTooLarge      = invalid("search keyword too large")
	errMissingRequestFields = invalid("missing request")
)

func invalid(text string) error {
	return fmt.Errorf("%w: %w", state.ErrInvalid, errors.New(text))
}

// scopedRequest is every request that carries a scope.
type scopedRequest interface {
	proto.Message
	GetScope() *historydv1.Scope
}

// validateScoped checks the scope and the strings of a request; it is the
// whole validation of the requests that carry nothing else to bound
// (Overview, ReadTail, ReadRange, GetMessages, GetMessageWindow, ListReplies,
// ScanBackward, SearchURLs, Reset) and the first step of the others.
func validateScoped(req scopedRequest) error {
	if _, err := scopeFromProto(req.GetScope()); err != nil {
		return err
	}

	return validateStrings(req)
}

func validateAppendMessage(req *historydv1.AppendMessageRequest) error {
	if _, err := scopeFromProto(req.GetScope()); err != nil {
		return err
	}
	// The chain is bounded before the string walk descends into it.
	depth := 0
	for m := req.GetMessage(); m != nil; m = m.GetReplyTo() {
		if depth > maxReplyDepth {
			return errReplyTooDeep
		}
		if len(m.GetText()) > maxMessageTextBytes {
			return errTextTooLarge
		}
		if len(m.GetImage()) > maxImageDescriptionBytes {
			return errDescriptionTooLarge
		}
		depth++
	}

	return validateStrings(req)
}

func validateSearch(req *historydv1.SearchRequest) error {
	if err := validateScoped(req); err != nil {
		return err
	}
	for _, kw := range req.GetQuery().GetKeywords() {
		if len(kw) > maxKeywordBytes {
			return errKeywordTooLarge
		}
	}

	return nil
}

func validateSetEarlierSummary(req *historydv1.SetEarlierSummaryRequest) error {
	if err := validateScoped(req); err != nil {
		return err
	}
	if len(req.GetCommit().GetText()) > maxSummaryBytes {
		return errSummaryTooLarge
	}

	return nil
}

// validateSetMessageReactions checks the chat: reaction updates carry no
// topic, so the request has a chat ID instead of a scope.
func validateSetMessageReactions(req *historydv1.SetMessageReactionsRequest) error {
	if _, err := scopeFromProto(&historydv1.Scope{ChatId: req.GetChatId()}); err != nil {
		return err
	}

	return validateStrings(req)
}

func validateSetBotReaction(req *historydv1.SetBotReactionRequest) error {
	return validateScoped(req)
}

func validateRememberSearchURLs(req *historydv1.RememberSearchURLsRequest) error {
	if err := validateScoped(req); err != nil {
		return err
	}
	if len(req.GetUrls()) > maxURLs {
		return errTooManyURLs
	}
	for _, u := range req.GetUrls() {
		if len(u) > maxURLBytes {
			return errURLTooLarge
		}
	}

	return nil
}

func validateResetChat(req *historydv1.ResetChatRequest) error {
	_, err := scopeFromProto(&historydv1.Scope{ChatId: req.GetChatId()})

	return err
}

// validateImageGet checks the strings only: a missing meta or an empty cache
// key is a miss, not an error.
func validateImageGet(req *historydv1.ImageGetRequest) error {
	return validateStrings(req)
}

func validateImageGetMany(req *historydv1.ImageGetManyRequest) error {
	return validateStrings(req)
}

func validateImageSet(req *historydv1.ImageSetRequest) error {
	if err := validateStrings(req); err != nil {
		return err
	}
	if len(req.GetDescription()) > maxImageDescriptionBytes {
		return errDescriptionTooLarge
	}

	return nil
}

// validateStrings reports ErrInvalid when any string in m, however deeply
// nested (repeated fields and map keys and values included), is not valid
// UTF-8. It walks the message by reflection, so a field added to the protocol
// is covered without a change here. A nil request is invalid.
func validateStrings(m proto.Message) error {
	if m == nil || !m.ProtoReflect().IsValid() {
		return errMissingRequestFields
	}
	if !stringsValid(m.ProtoReflect()) {
		return errInvalidUTF8
	}

	return nil
}

func stringsValid(m protoreflect.Message) bool {
	ok := true
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			list := v.List()
			for i := 0; i < list.Len() && ok; i++ {
				ok = valueValid(fd, list.Get(i))
			}
		case fd.IsMap():
			v.Map().Range(func(k protoreflect.MapKey, mv protoreflect.Value) bool {
				ok = valueValid(fd.MapKey(), k.Value()) && valueValid(fd.MapValue(), mv)

				return ok
			})
		default:
			ok = valueValid(fd, v)
		}

		return ok
	})

	return ok
}

// valueValid checks one singular value of the field's kind.
func valueValid(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return utf8.ValidString(v.String())
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return stringsValid(v.Message())
	default:
		return true
	}
}
