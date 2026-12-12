package tooluse

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/state"

	"telegram-ollama-reply-bot/internal/execution"
)

const (
	messageThreadChainLimit         = 8
	messageThreadAdjacentPerNodeMax = 3
	messageThreadAdjacentTotalMax   = 12
)

func (r *Runtime) getMessageThreadContext(ctx context.Context, callCtx CallContext, _ json.RawMessage) (toolResult, error) {
	overview, err := r.history.Overview(ctx, callCtx.Scope)
	if err != nil {
		return toolResult{}, fmt.Errorf("read history overview: %w", err)
	}
	if isEmptyThreadMessage(callCtx.Requester) {
		result := toolResult{
			Status:  execution.StatusEmpty,
			Summary: "No current message context is available for thread lookup",
			Data: map[string]any{
				"chat_id":  callCtx.Scope.ChatID,
				"topic_id": callCtx.Scope.TopicID,
			},
		}
		logToolResult(callCtx, result, "chain_count", 0, "adjacent_reply_groups_count", 0, "adjacent_replies_count", 0)

		return result, nil
	}

	lookup := func(id int) (state.Message, bool, error) {
		found, err := r.history.GetMessages(ctx, callCtx.Scope, []int{id})
		if err != nil || len(found) == 0 {
			return state.Message{}, false, err
		}

		return found[0], true, nil
	}
	chain, anchorReason, chainTruncated, err := reconstructThreadChain(callCtx.Requester, lookup)
	if err != nil {
		return toolResult{}, fmt.Errorf("read thread chain: %w", err)
	}
	listReplies := func(parentID int, excludeIDs []int, limit int) ([]state.Message, bool, error) {
		return r.history.ListReplies(ctx, callCtx.Scope, parentID, excludeIDs, limit)
	}
	adjacentReplies, adjacentTruncated, err := collectAdjacentReplies(chain, listReplies)
	if err != nil {
		return toolResult{}, fmt.Errorf("read thread replies: %w", err)
	}

	totalAdjacentReplies := 0
	for _, group := range adjacentReplies {
		replies, _ := group["replies"].([]map[string]any)
		totalAdjacentReplies += len(replies)
	}

	result := toolResult{
		Status:  "ok",
		Summary: "Message thread context retrieved",
		Data: map[string]any{
			"chat_id":                callCtx.Scope.ChatID,
			"topic_id":               callCtx.Scope.TopicID,
			"anchor_reason":          anchorReason,
			"anchor_message_id":      threadAnchorMessageID(chain),
			"snapshot_message_count": overview.Retained.Count,
			"chain":                  threadMessagesView(chain),
			"adjacent_replies":       adjacentReplies,
			"truncated": map[string]any{
				"chain_depth":      chainTruncated,
				"adjacent_replies": adjacentTruncated,
			},
		},
	}
	logToolResult(callCtx, result,
		"chain_count", len(chain),
		"adjacent_reply_groups_count", len(adjacentReplies),
		"adjacent_replies_count", totalAdjacentReplies,
		"snapshot_message_count", overview.Retained.Count,
	)

	return result, nil
}

// threadLookup returns the retained message with a positive Telegram message
// ID, reporting whether it is retained.
type threadLookup func(id int) (state.Message, bool, error)

// reconstructThreadChain follows the requester's reply chain upwards, one
// stored lookup per step, merging each node with its retained copy.
func reconstructThreadChain(requester state.Message, lookup threadLookup) ([]state.Message, string, bool, error) {
	anchorReason := "request_message"
	if requester.ReplyTo != nil {
		anchorReason = "request_reply_target"
	}

	current, err := enrichThreadMessage(requester, lookup)
	if err != nil {
		return nil, "", false, err
	}
	chainNewestFirst := make([]state.Message, 0, messageThreadChainLimit)
	seen := make(map[int]struct{}, messageThreadChainLimit)
	truncated := false

	for !isEmptyThreadMessage(current) {
		if current.MessageID != 0 {
			if _, ok := seen[current.MessageID]; ok {
				break
			}
			seen[current.MessageID] = struct{}{}
		}

		if len(chainNewestFirst) >= messageThreadChainLimit {
			truncated = true

			break
		}
		chainNewestFirst = append(chainNewestFirst, current)

		if current.ReplyTo == nil {
			break
		}

		if current, err = enrichThreadMessage(*current.ReplyTo, lookup); err != nil {
			return nil, "", false, err
		}
	}

	slices.Reverse(chainNewestFirst)

	return chainNewestFirst, anchorReason, truncated, nil
}

// replyLister lists the retained direct replies to a message (see
// state.ConversationStore.ListReplies).
type replyLister func(parentID int, excludeIDs []int, limit int) ([]state.Message, bool, error)

// collectAdjacentReplies lists, per chain node, the replies that are not part
// of the chain itself: at most messageThreadAdjacentPerNodeMax per node and
// messageThreadAdjacentTotalMax in all.
func collectAdjacentReplies(chain []state.Message, list replyLister) ([]map[string]any, bool, error) {
	if len(chain) == 0 {
		return make([]map[string]any, 0), false, nil
	}

	chainIDs := make([]int, 0, len(chain))
	for _, msg := range chain {
		if msg.MessageID != 0 {
			chainIDs = append(chainIDs, msg.MessageID)
		}
	}

	total := 0
	truncated := false
	result := make([]map[string]any, 0, len(chain))

	for _, parent := range chain {
		if parent.MessageID == 0 {
			continue
		}
		if total >= messageThreadAdjacentTotalMax {
			truncated = true

			break
		}

		children, more, err := list(parent.MessageID, chainIDs, min(messageThreadAdjacentPerNodeMax, messageThreadAdjacentTotalMax-total))
		if err != nil {
			return nil, false, err
		}
		total += len(children)
		truncated = truncated || more

		if len(children) == 0 {
			continue
		}

		result = append(result, map[string]any{
			"parent_message_id": parent.MessageID,
			"replies":           threadMessagesView(children),
		})
	}

	return result, truncated, nil
}

func enrichThreadMessage(msg state.Message, lookup threadLookup) (state.Message, error) {
	if msg.MessageID > 0 {
		stored, ok, err := lookup(msg.MessageID)
		if err != nil {
			return state.Message{}, err
		}
		if ok {
			return mergeThreadMessage(stored, msg), nil
		}
	}

	return cloneThreadMessage(msg), nil
}

func mergeThreadMessage(primary, secondary state.Message) state.Message {
	result := cloneThreadMessage(primary)

	if len(secondary.Text) > len(result.Text) {
		result.Text = secondary.Text
	}
	if result.Name == "" {
		result.Name = secondary.Name
	}
	if result.Username == "" {
		result.Username = secondary.Username
	}
	if result.Image == "" {
		result.Image = secondary.Image
	}
	if result.Attachment == nil && secondary.Attachment != nil {
		attachment := *secondary.Attachment
		result.Attachment = &attachment
	}
	if result.MessageID == 0 {
		result.MessageID = secondary.MessageID
	}
	if result.FromID == 0 {
		result.FromID = secondary.FromID
	}
	if result.ChatID == 0 {
		result.ChatID = secondary.ChatID
	}
	if result.TopicID == 0 {
		result.TopicID = secondary.TopicID
	}
	if result.CreatedAt.IsZero() {
		result.CreatedAt = secondary.CreatedAt
	}
	result.IsMe = result.IsMe || secondary.IsMe
	result.IsUserRequest = result.IsUserRequest || secondary.IsUserRequest
	result.HasImage = result.HasImage || secondary.HasImage

	if result.ImageMeta == nil && secondary.ImageMeta != nil {
		meta := *secondary.ImageMeta
		result.ImageMeta = &meta
	}

	switch {
	case result.ReplyTo == nil && secondary.ReplyTo != nil:
		reply := cloneThreadMessage(*secondary.ReplyTo)
		result.ReplyTo = &reply
	case result.ReplyTo != nil && secondary.ReplyTo != nil:
		merged := mergeThreadMessage(*result.ReplyTo, *secondary.ReplyTo)
		result.ReplyTo = &merged
	}

	return result
}

func cloneThreadMessage(msg state.Message) state.Message {
	cloned := msg
	if msg.ReplyTo != nil {
		reply := cloneThreadMessage(*msg.ReplyTo)
		cloned.ReplyTo = &reply
	}
	if msg.ImageMeta != nil {
		meta := *msg.ImageMeta
		cloned.ImageMeta = &meta
	}
	if msg.Attachment != nil {
		attachment := *msg.Attachment
		cloned.Attachment = &attachment
	}

	return cloned
}

func isEmptyThreadMessage(msg state.Message) bool {
	return msg.MessageID == 0 &&
		msg.FromID == 0 &&
		msg.Name == "" &&
		msg.Username == "" &&
		msg.Text == "" &&
		msg.ReplyTo == nil &&
		msg.CreatedAt.IsZero() &&
		!msg.HasImage &&
		msg.Attachment == nil
}

func threadAnchorMessageID(chain []state.Message) int {
	if len(chain) == 0 {
		return 0
	}
	if len(chain) >= 2 {
		return chain[len(chain)-2].MessageID
	}

	return chain[len(chain)-1].MessageID
}

func threadMessagesView(messages []state.Message) []map[string]any {
	result := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		result = append(result, threadMessageView(msg))
	}

	return result
}

func threadMessageView(msg state.Message) map[string]any {
	preview, shortened := threadMessagePreview(msg)

	view := map[string]any{
		"message_id":          msg.MessageID,
		"reply_to_message_id": replyToMessageID(msg),
		"from_id":             msg.FromID,
		"name":                msg.Name,
		"username":            msg.Username,
		"created_at":          threadMessageTime(msg.CreatedAt),
		"is_me":               msg.IsMe,
		"is_user_request":     msg.IsUserRequest,
		"has_image":           msg.HasImage,
		"text_preview":        preview,
		"text_truncated":      shortened,
	}
	if msg.Attachment != nil {
		view["attachment_kind"] = string(msg.Attachment.Kind)
	}

	return view
}

func replyToMessageID(msg state.Message) int {
	if msg.ReplyTo == nil {
		return 0
	}

	return msg.ReplyTo.MessageID
}

func threadMessageTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}

	return value.UTC().Format(time.RFC3339)
}

// threadMessagePreview returns the bounded preview and whether the text was
// actually shortened to fit it (not merely whether it ends with an ellipsis).
func threadMessagePreview(msg state.Message) (string, bool) {
	text := normalizeWhitespace(msg.Text)
	switch {
	case msg.HasImage && msg.Image != "" && text != "":
		text = "[Image: " + normalizeWhitespace(msg.Image) + "] " + text
	case msg.HasImage && msg.Image != "":
		text = "[Image: " + normalizeWhitespace(msg.Image) + "]"
	case msg.HasImage && text != "":
		text = "[Image] " + text
	case msg.HasImage:
		text = "[Image]"
	}
	text = withAttachmentPlaceholder(msg, text)

	return truncateUTF8(text, messageThreadSnippetCharLimit), utf8.RuneCountInString(text) > messageThreadSnippetCharLimit
}

// withAttachmentPlaceholder prefixes text with the message's attachment
// placeholder (`[Poll: ...]`), so attachment-only messages — a bot-sent poll, a
// user's sticker — are never empty in tool results. It shares the renderer
// the prompt context uses, keeping both views identical.
func withAttachmentPlaceholder(msg state.Message, text string) string {
	placeholder := msg.Attachment.Placeholder()

	switch {
	case placeholder == "":
		return text
	case text == "":
		return placeholder
	default:
		return placeholder + " " + text
	}
}
