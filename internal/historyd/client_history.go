package historyd

import (
	"context"
	"time"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// remoteConversations is the daemon's history as a state.ConversationStore.
// It only converts: the engine behind the daemon does the work, so nothing
// here reads before it writes or clamps a limit. Each method says to call how
// it may be retried and what it does with the turn's epoch pin (callKind).
type remoteConversations struct{ c *Client }

var _ state.ConversationStore = remoteConversations{}

// OperationTimeout is the client's budget of one call, for state.RecordBudget.
func (h remoteConversations) OperationTimeout() time.Duration { return h.c.timeout }

// Conversations returns the daemon's conversation history.
func (c *Client) Conversations() state.ConversationStore {
	return remoteConversations{c: c}
}

// AppendMessage cuts msg to the daemon's bounds first, so that an oversized
// message is recorded rather than refused. A message with an ID is retried,
// as the engine deduplicates it; AlreadyPresent after a retry is the echo of
// the lost attempt and is reported as AppendStored.
func (h remoteConversations) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	fitted, cut := fitMessage(msg)
	if cut {
		h.c.logger.WarnContext(ctx, "historyd message cut to fit",
			"chat_id", scope.ChatID, "topic_id", scope.TopicID, "message_id", msg.MessageID)
	}
	kind := callWriteIdempotent
	if msg.MessageID <= 0 {
		kind = callWriteOnce
	}
	res, retried, err := call(ctx, h.c, "AppendMessage", kind, h.c.history.AppendMessage,
		&historydv1.AppendMessageRequest{Scope: toProtoScope(scope), Message: toProtoMessage(fitted)})
	if err != nil {
		return state.AppendResult{}, err
	}
	status, err := toStateAppendStatus(res.GetStatus())
	if err != nil {
		return state.AppendResult{}, failPin(ctx, err)
	}
	if retried && status == state.AppendAlreadyPresent {
		status = state.AppendStored
	}

	return state.AppendResult{Status: status}, nil
}

func (h remoteConversations) Overview(ctx context.Context, scope state.ConversationScope) (state.Overview, error) {
	res, _, err := call(ctx, h.c, "Overview", callRead, h.c.history.Overview,
		&historydv1.OverviewRequest{Scope: toProtoScope(scope)})
	if err != nil {
		return state.Overview{}, err
	}

	return toStateOverview(res.GetOverview()), nil
}

func (h remoteConversations) ReadTail(ctx context.Context, scope state.ConversationScope, q state.TailQuery) (state.Tail, error) {
	res, _, err := call(ctx, h.c, "ReadTail", callRead, h.c.history.ReadTail,
		&historydv1.ReadTailRequest{Scope: toProtoScope(scope), Query: toProtoTailQuery(q)})
	if err != nil {
		return state.Tail{}, err
	}

	return toStateTail(res.GetTail()), nil
}

func (h remoteConversations) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	res, _, err := call(ctx, h.c, "ReadRange", callRead, h.c.history.ReadRange,
		&historydv1.ReadRangeRequest{Scope: toProtoScope(scope), AfterSeq: afterSeq, Limit: int64(limit)})
	if err != nil {
		return state.Range{}, err
	}

	return toStateRange(res.GetRange()), nil
}

func (h remoteConversations) GetMessages(ctx context.Context, scope state.ConversationScope, ids []int) ([]state.Message, error) {
	res, _, err := call(ctx, h.c, "GetMessages", callRead, h.c.history.GetMessages,
		&historydv1.GetMessagesRequest{Scope: toProtoScope(scope), Ids: toProtoIDs(ids)})
	if err != nil {
		return nil, err
	}

	return toStateMessages(res.GetMessages()), nil
}

func (h remoteConversations) GetMessageWindow(ctx context.Context, scope state.ConversationScope, messageID, before, after int) (state.Window, error) {
	res, _, err := call(ctx, h.c, "GetMessageWindow", callRead, h.c.history.GetMessageWindow,
		&historydv1.GetMessageWindowRequest{
			Scope: toProtoScope(scope), MessageId: int64(messageID), Before: int64(before), After: int64(after),
		})
	if err != nil {
		return state.Window{}, err
	}

	return toStateWindow(res.GetWindow()), nil
}

func (h remoteConversations) ListReplies(ctx context.Context, scope state.ConversationScope, parentID int, excludeIDs []int, limit int) ([]state.Message, bool, error) {
	res, _, err := call(ctx, h.c, "ListReplies", callRead, h.c.history.ListReplies,
		&historydv1.ListRepliesRequest{
			Scope: toProtoScope(scope), ParentId: int64(parentID), ExcludeIds: toProtoIDs(excludeIDs), Limit: int64(limit),
		})
	if err != nil {
		return nil, false, err
	}

	return toStateMessages(res.GetReplies()), res.GetMore(), nil
}

func (h remoteConversations) ScanBackward(ctx context.Context, scope state.ConversationScope, f state.ScanFilter, beforeSeq int64, limit int) (state.ScanPage, error) {
	res, _, err := call(ctx, h.c, "ScanBackward", callRead, h.c.history.ScanBackward,
		&historydv1.ScanBackwardRequest{
			Scope: toProtoScope(scope), Filter: toProtoScanFilter(f), BeforeSeq: beforeSeq, Limit: int64(limit),
		})
	if err != nil {
		return state.ScanPage{}, err
	}

	return toStateScanPage(res.GetPage()), nil
}

// Search sends the keywords as they are: the daemon refuses an over-long one
// with ErrInvalid, which the search tool reports to the model.
func (h remoteConversations) Search(ctx context.Context, scope state.ConversationScope, query state.HistorySearchQuery) (state.SearchResult, error) {
	res, _, err := call(ctx, h.c, "Search", callRead, h.c.history.Search,
		&historydv1.SearchRequest{Scope: toProtoScope(scope), Query: toProtoSearchQuery(query)})
	if err != nil {
		return state.SearchResult{}, err
	}

	return toStateSearchResult(res.GetResult()), nil
}

// SetEarlierSummary cuts the summary to the daemon's bound.
func (h remoteConversations) SetEarlierSummary(ctx context.Context, scope state.ConversationScope, commit state.SummaryCommit) error {
	commit.Text, _ = fitText(commit.Text, maxSummaryBytes)
	_, _, err := call(ctx, h.c, "SetEarlierSummary", callCommit, h.c.history.SetEarlierSummary,
		&historydv1.SetEarlierSummaryRequest{Scope: toProtoScope(scope), Commit: toProtoSummaryCommit(commit)})

	return err
}

func (h remoteConversations) SetMessageReactions(ctx context.Context, chatID int64, messageID int, userID int64, updateSeq int64, reactions []state.Reaction) (state.ReactionResult, error) {
	res, _, err := call(ctx, h.c, "SetMessageReactions", callWriteIdempotent, h.c.history.SetMessageReactions,
		&historydv1.SetMessageReactionsRequest{
			ChatId: chatID, MessageId: int64(messageID), UserId: userID, UpdateSeq: updateSeq,
			Reactions: toProtoReactions(reactions),
		})
	if err != nil {
		return state.ReactionResult{}, err
	}

	return reactionResult(ctx, res.GetStatus())
}

func (h remoteConversations) SetBotReaction(ctx context.Context, scope state.ConversationScope, messageID int, reaction state.Reaction) (state.ReactionResult, error) {
	res, _, err := call(ctx, h.c, "SetBotReaction", callWriteIdempotent, h.c.history.SetBotReaction,
		&historydv1.SetBotReactionRequest{
			Scope: toProtoScope(scope), MessageId: int64(messageID), Reaction: toProtoReaction(reaction),
		})
	if err != nil {
		return state.ReactionResult{}, err
	}

	return reactionResult(ctx, res.GetStatus())
}

// failPin fails the turn's epoch pin with err and returns err: an answer the
// client cannot read is as incompatible as a rejected call (see call).
func failPin(ctx context.Context, err error) error {
	state.EpochPinFrom(ctx).Fail(err)

	return err
}

func reactionResult(ctx context.Context, s historydv1.ReactionStatus) (state.ReactionResult, error) {
	status, err := toStateReactionStatus(s)
	if err != nil {
		return state.ReactionResult{}, failPin(ctx, err)
	}

	return state.ReactionResult{Status: status}, nil
}

// RememberSearchURLs leaves out the URLs the daemon would refuse (fitURLs).
func (h remoteConversations) RememberSearchURLs(ctx context.Context, scope state.ConversationScope, urls []string) error {
	_, _, err := call(ctx, h.c, "RememberSearchURLs", callWriteOnce, h.c.history.RememberSearchURLs,
		&historydv1.RememberSearchURLsRequest{Scope: toProtoScope(scope), Urls: fitURLs(urls)})

	return err
}

func (h remoteConversations) SearchURLs(ctx context.Context, scope state.ConversationScope) ([]string, error) {
	res, _, err := call(ctx, h.c, "SearchURLs", callRead, h.c.history.SearchURLs,
		&historydv1.SearchURLsRequest{Scope: toProtoScope(scope)})
	if err != nil {
		return nil, err
	}

	return toStateStrings(res.GetUrls()), nil
}

func (h remoteConversations) Reset(ctx context.Context, scope state.ConversationScope) error {
	_, _, err := call(ctx, h.c, "Reset", callWriteOnce, h.c.history.Reset,
		&historydv1.ResetRequest{Scope: toProtoScope(scope)})

	return err
}

func (h remoteConversations) ResetChat(ctx context.Context, chatID int64) error {
	_, _, err := call(ctx, h.c, "ResetChat", callWriteOnce, h.c.history.ResetChat,
		&historydv1.ResetChatRequest{ChatId: chatID})

	return err
}

func (h remoteConversations) Stats(ctx context.Context) (state.ConversationStats, error) {
	res, _, err := call(ctx, h.c, "Stats", callPlainRead, h.c.history.Stats, &historydv1.StatsRequest{})
	if err != nil {
		return state.ConversationStats{}, err
	}

	return toStateConversationStats(res.GetStats()), nil
}
