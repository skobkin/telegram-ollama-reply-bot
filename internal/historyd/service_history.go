package historyd

import (
	"context"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
)

// historyServer serves state.ConversationStore as historyd.v1.HistoryService.
// Limits, cursors and ID lists pass through unchanged: the engine clamps
// them. Seq, ChatID and TopicID of an appended message are the engine's.
type historyServer struct{ *Service }

var _ historydv1connect.HistoryServiceHandler = historyServer{}

func (h historyServer) AppendMessage(ctx context.Context, req *connect.Request[historydv1.AppendMessageRequest]) (*connect.Response[historydv1.AppendMessageResponse], error) {
	c := h.begin("AppendMessage", req.Msg.GetScope())
	if err := validateAppendMessage(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	res, err := h.conv.AppendMessage(ctx, validScope(req.Msg.GetScope()), toStateMessage(req.Msg.GetMessage()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.AppendMessageResponse{Status: toProtoAppendStatus(res.Status)}), nil
}

func (h historyServer) Overview(ctx context.Context, req *connect.Request[historydv1.OverviewRequest]) (*connect.Response[historydv1.OverviewResponse], error) {
	c := h.begin("Overview", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	ov, err := h.conv.Overview(ctx, validScope(req.Msg.GetScope()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.OverviewResponse{Overview: toProtoOverview(ov)}), nil
}

func (h historyServer) ReadTail(ctx context.Context, req *connect.Request[historydv1.ReadTailRequest]) (*connect.Response[historydv1.ReadTailResponse], error) {
	c := h.begin("ReadTail", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	tail, err := h.conv.ReadTail(ctx, validScope(req.Msg.GetScope()), toStateTailQuery(req.Msg.GetQuery()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "messages", len(tail.Messages))

	return connect.NewResponse(&historydv1.ReadTailResponse{Tail: toProtoTail(tail)}), nil
}

func (h historyServer) ReadRange(ctx context.Context, req *connect.Request[historydv1.ReadRangeRequest]) (*connect.Response[historydv1.ReadRangeResponse], error) {
	c := h.begin("ReadRange", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	rng, err := h.conv.ReadRange(ctx, validScope(req.Msg.GetScope()), req.Msg.GetAfterSeq(), int(req.Msg.GetLimit()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "messages", len(rng.Messages))

	return connect.NewResponse(&historydv1.ReadRangeResponse{Range: toProtoRange(rng)}), nil
}

func (h historyServer) GetMessages(ctx context.Context, req *connect.Request[historydv1.GetMessagesRequest]) (*connect.Response[historydv1.GetMessagesResponse], error) {
	c := h.begin("GetMessages", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	msgs, err := h.conv.GetMessages(ctx, validScope(req.Msg.GetScope()), toStateIDs(req.Msg.GetIds()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "ids", len(req.Msg.GetIds()), "messages", len(msgs))

	return connect.NewResponse(&historydv1.GetMessagesResponse{Messages: toProtoMessages(msgs)}), nil
}

func (h historyServer) GetMessageWindow(ctx context.Context, req *connect.Request[historydv1.GetMessageWindowRequest]) (*connect.Response[historydv1.GetMessageWindowResponse], error) {
	c := h.begin("GetMessageWindow", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	w, err := h.conv.GetMessageWindow(ctx, validScope(req.Msg.GetScope()),
		int(req.Msg.GetMessageId()), int(req.Msg.GetBefore()), int(req.Msg.GetAfter()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "found", w.Found, "before", len(w.Before), "after", len(w.After))

	return connect.NewResponse(&historydv1.GetMessageWindowResponse{Window: toProtoWindow(w)}), nil
}

func (h historyServer) ListReplies(ctx context.Context, req *connect.Request[historydv1.ListRepliesRequest]) (*connect.Response[historydv1.ListRepliesResponse], error) {
	c := h.begin("ListReplies", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	replies, more, err := h.conv.ListReplies(ctx, validScope(req.Msg.GetScope()),
		int(req.Msg.GetParentId()), toStateIDs(req.Msg.GetExcludeIds()), int(req.Msg.GetLimit()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "messages", len(replies), "more", more)

	return connect.NewResponse(&historydv1.ListRepliesResponse{Replies: toProtoMessages(replies), More: more}), nil
}

func (h historyServer) ScanBackward(ctx context.Context, req *connect.Request[historydv1.ScanBackwardRequest]) (*connect.Response[historydv1.ScanBackwardResponse], error) {
	c := h.begin("ScanBackward", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	page, err := h.conv.ScanBackward(ctx, validScope(req.Msg.GetScope()),
		toStateScanFilter(req.Msg.GetFilter()), req.Msg.GetBeforeSeq(), int(req.Msg.GetLimit()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "messages", len(page.Messages))

	return connect.NewResponse(&historydv1.ScanBackwardResponse{Page: toProtoScanPage(page)}), nil
}

func (h historyServer) Search(ctx context.Context, req *connect.Request[historydv1.SearchRequest]) (*connect.Response[historydv1.SearchResponse], error) {
	c := h.begin("Search", req.Msg.GetScope())
	if err := validateSearch(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	res, err := h.conv.Search(ctx, validScope(req.Msg.GetScope()), toStateSearchQuery(req.Msg.GetQuery()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "keywords", len(req.Msg.GetQuery().GetKeywords()), "matches", len(res.Matches), "searched", res.Searched)

	return connect.NewResponse(&historydv1.SearchResponse{Result: toProtoSearchResult(res)}), nil
}

func (h historyServer) SetEarlierSummary(ctx context.Context, req *connect.Request[historydv1.SetEarlierSummaryRequest]) (*connect.Response[historydv1.SetEarlierSummaryResponse], error) {
	c := h.begin("SetEarlierSummary", req.Msg.GetScope())
	if err := validateSetEarlierSummary(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	if err := h.conv.SetEarlierSummary(ctx, validScope(req.Msg.GetScope()), toStateSummaryCommit(req.Msg.GetCommit())); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.SetEarlierSummaryResponse{}), nil
}

func (h historyServer) SetMessageReactions(ctx context.Context, req *connect.Request[historydv1.SetMessageReactionsRequest]) (*connect.Response[historydv1.SetMessageReactionsResponse], error) {
	c := h.begin("SetMessageReactions", &historydv1.Scope{ChatId: req.Msg.GetChatId()})
	if err := validateSetMessageReactions(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	res, err := h.conv.SetMessageReactions(ctx, req.Msg.GetChatId(), int(req.Msg.GetMessageId()),
		req.Msg.GetUserId(), req.Msg.GetUpdateSeq(), toStateReactions(req.Msg.GetReactions()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "reactions", len(req.Msg.GetReactions()))

	return connect.NewResponse(&historydv1.SetMessageReactionsResponse{Status: toProtoReactionStatus(res.Status)}), nil
}

func (h historyServer) SetBotReaction(ctx context.Context, req *connect.Request[historydv1.SetBotReactionRequest]) (*connect.Response[historydv1.SetBotReactionResponse], error) {
	c := h.begin("SetBotReaction", req.Msg.GetScope())
	if err := validateSetBotReaction(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	res, err := h.conv.SetBotReaction(ctx, validScope(req.Msg.GetScope()), int(req.Msg.GetMessageId()),
		toStateReaction(req.Msg.GetReaction()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.SetBotReactionResponse{Status: toProtoReactionStatus(res.Status)}), nil
}

func (h historyServer) RememberSearchURLs(ctx context.Context, req *connect.Request[historydv1.RememberSearchURLsRequest]) (*connect.Response[historydv1.RememberSearchURLsResponse], error) {
	c := h.begin("RememberSearchURLs", req.Msg.GetScope())
	if err := validateRememberSearchURLs(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	if err := h.conv.RememberSearchURLs(ctx, validScope(req.Msg.GetScope()), toStateStrings(req.Msg.GetUrls())); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "urls", len(req.Msg.GetUrls()))

	return connect.NewResponse(&historydv1.RememberSearchURLsResponse{}), nil
}

func (h historyServer) SearchURLs(ctx context.Context, req *connect.Request[historydv1.SearchURLsRequest]) (*connect.Response[historydv1.SearchURLsResponse], error) {
	c := h.begin("SearchURLs", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	urls, err := h.conv.SearchURLs(ctx, validScope(req.Msg.GetScope()))
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c, "urls", len(urls))

	return connect.NewResponse(&historydv1.SearchURLsResponse{Urls: urls}), nil
}

func (h historyServer) Reset(ctx context.Context, req *connect.Request[historydv1.ResetRequest]) (*connect.Response[historydv1.ResetResponse], error) {
	c := h.begin("Reset", req.Msg.GetScope())
	if err := validateScoped(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	if err := h.conv.Reset(ctx, validScope(req.Msg.GetScope())); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.ResetResponse{}), nil
}

func (h historyServer) ResetChat(ctx context.Context, req *connect.Request[historydv1.ResetChatRequest]) (*connect.Response[historydv1.ResetChatResponse], error) {
	c := h.begin("ResetChat", &historydv1.Scope{ChatId: req.Msg.GetChatId()})
	if err := validateResetChat(req.Msg); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	if err := h.conv.ResetChat(ctx, req.Msg.GetChatId()); err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.ResetChatResponse{}), nil
}

func (h historyServer) Stats(ctx context.Context, _ *connect.Request[historydv1.StatsRequest]) (*connect.Response[historydv1.StatsResponse], error) {
	c := h.begin("Stats", nil)
	st, err := h.conv.Stats(ctx)
	if err != nil {
		return nil, h.fail(ctx, c, err)
	}
	h.done(ctx, c)

	return connect.NewResponse(&historydv1.StatsResponse{Stats: toProtoConversationStats(st)}), nil
}
