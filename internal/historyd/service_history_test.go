package historyd

import (
	"reflect"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

var baseTime = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// appendMsg appends m to the test scope and returns the status.
func appendMsg(t *testing.T, c testClients, m *historydv1.Message) historydv1.AppendStatus {
	t.Helper()
	res, err := c.history.AppendMessage(t.Context(), connect.NewRequest(&historydv1.AppendMessageRequest{Scope: testScope, Message: m}))
	if err != nil {
		t.Fatalf("AppendMessage %d: %v", m.GetMessageId(), err)
	}

	return res.Msg.GetStatus()
}

// seedConversation appends messages 1..5 to the test scope: odd IDs from a
// user, even IDs from the bot, 4 and 5 replying to 2.
func seedConversation(t *testing.T, c testClients) {
	t.Helper()
	texts := []string{"alpha one", "beta two", "alpha three https://example.com", "gamma four", "alpha five"}
	for i, text := range texts {
		id := int64(i + 1)
		m := &historydv1.Message{
			MessageId: id,
			Text:      text,
			Name:      "user",
			FromId:    100,
			IsMe:      id%2 == 0,
			CreatedAt: timestamppb.New(baseTime.Add(time.Duration(id) * time.Minute)),
		}
		if id >= 4 {
			m.ReplyTo = &historydv1.Message{MessageId: 2, Text: "beta two", IsMe: true}
		}
		if got := appendMsg(t, c, m); got != historydv1.AppendStatus_APPEND_STATUS_STORED {
			t.Fatalf("append %d: status %v", id, got)
		}
	}
}

func messageIDs(ms []*historydv1.Message) []int64 {
	ids := make([]int64, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.GetMessageId())
	}

	return ids
}

func seqs(ms []*historydv1.Message) []int64 {
	out := make([]int64, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.GetSeq())
	}

	return out
}

func assertIDs(t *testing.T, what string, got, want []int64) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestAppendStoresThenReportsAlreadyPresent(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	m := &historydv1.Message{MessageId: 9, Text: "hi"}
	if got := appendMsg(t, c, m); got != historydv1.AppendStatus_APPEND_STATUS_STORED {
		t.Errorf("first append = %v, want STORED", got)
	}
	if got := appendMsg(t, c, m); got != historydv1.AppendStatus_APPEND_STATUS_ALREADY_PRESENT {
		t.Errorf("second append = %v, want ALREADY_PRESENT", got)
	}
}

func TestAppendIgnoresClientAssignedFields(t *testing.T) {
	stores, c := serveMemory(t, ServiceOptions{})
	appendMsg(t, c, &historydv1.Message{MessageId: 1, Text: "first"})
	appendMsg(t, c, &historydv1.Message{MessageId: 2, Text: "second", Seq: 999, ChatId: 555, TopicId: 66})

	res, err := c.history.GetMessages(t.Context(), connect.NewRequest(&historydv1.GetMessagesRequest{Scope: testScope, Ids: []int64{2}}))
	if err != nil {
		t.Fatal(err)
	}
	msgs := res.Msg.GetMessages()
	if len(msgs) != 1 {
		t.Fatalf("messages = %d, want 1", len(msgs))
	}
	got := msgs[0]
	if got.GetSeq() != 2 || got.GetChatId() != testScope.GetChatId() || got.GetTopicId() != testScope.GetTopicId() {
		t.Errorf("seq/chat/topic = %d/%d/%d, want 2/%d/%d", got.GetSeq(), got.GetChatId(), got.GetTopicId(),
			testScope.GetChatId(), testScope.GetTopicId())
	}
	if got.GetCreatedAt() == nil {
		t.Errorf("created_at not assigned by the engine")
	}
	// Nothing was stored under the client's bogus chat and topic.
	bogus, err := stores.Conversations().Overview(t.Context(), state.ConversationScope{ChatID: 555, TopicID: 66})
	if err != nil {
		t.Fatal(err)
	}
	if bogus.Retained.Count != 0 {
		t.Errorf("bogus scope holds %d messages", bogus.Retained.Count)
	}
}

func TestHistoryReads(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	ctx := t.Context()

	ov, err := c.history.Overview(ctx, connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))
	if err != nil {
		t.Fatal(err)
	}
	if o := ov.Msg.GetOverview(); o.GetRetained().GetCount() != 5 || o.GetFirstSeq() != 1 || o.GetLastSeq() != 5 {
		t.Errorf("overview = %v", o)
	}

	for _, tc := range []struct {
		limit int64
		want  []int64
	}{{2, []int64{4, 5}}, {0, []int64{1, 2, 3, 4, 5}}, {10, []int64{1, 2, 3, 4, 5}}} {
		tail, err := c.history.ReadTail(ctx, connect.NewRequest(&historydv1.ReadTailRequest{
			Scope: testScope, Query: &historydv1.TailQuery{RecentLimit: tc.limit},
		}))
		if err != nil {
			t.Fatal(err)
		}
		assertIDs(t, "ReadTail ids", messageIDs(tail.Msg.GetTail().GetMessages()), tc.want)
		if tail.Msg.GetTail().GetOverview().GetLastSeq() != 5 {
			t.Errorf("ReadTail overview = %v", tail.Msg.GetTail().GetOverview())
		}
	}

	rng, err := c.history.ReadRange(ctx, connect.NewRequest(&historydv1.ReadRangeRequest{Scope: testScope, AfterSeq: 1, Limit: 2}))
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, "ReadRange seqs", seqs(rng.Msg.GetRange().GetMessages()), []int64{2, 3})

	got, err := c.history.GetMessages(ctx, connect.NewRequest(&historydv1.GetMessagesRequest{Scope: testScope, Ids: []int64{3, 99, 1}}))
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, "GetMessages ids", messageIDs(got.Msg.GetMessages()), []int64{3, 1})

	win, err := c.history.GetMessageWindow(ctx, connect.NewRequest(&historydv1.GetMessageWindowRequest{
		Scope: testScope, MessageId: 3, Before: 2, After: 1,
	}))
	if err != nil {
		t.Fatal(err)
	}
	w := win.Msg.GetWindow()
	if !w.GetFound() || w.GetTarget().GetMessageId() != 3 {
		t.Errorf("window target = %v", w.GetTarget())
	}
	// Asymmetric before/after pin the field mapping (nearest first): a swap
	// returns [2] and [4 5].
	assertIDs(t, "window before", messageIDs(w.GetBefore()), []int64{2, 1})
	assertIDs(t, "window after", messageIDs(w.GetAfter()), []int64{4})

	replies, err := c.history.ListReplies(ctx, connect.NewRequest(&historydv1.ListRepliesRequest{Scope: testScope, ParentId: 2, Limit: 1}))
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, "ListReplies ids", messageIDs(replies.Msg.GetReplies()), []int64{4})
	if !replies.Msg.GetMore() {
		t.Errorf("ListReplies more = false, want true")
	}
	excluded, err := c.history.ListReplies(ctx, connect.NewRequest(&historydv1.ListRepliesRequest{
		Scope: testScope, ParentId: 2, ExcludeIds: []int64{4},
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, "ListReplies ids excluding 4", messageIDs(excluded.Msg.GetReplies()), []int64{5})

	search, err := c.history.Search(ctx, connect.NewRequest(&historydv1.SearchRequest{
		Scope: testScope, Query: &historydv1.SearchQuery{Keywords: []string{"alpha"}, MatchMode: "any"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if r := search.Msg.GetResult(); r.GetSearched() != 5 || len(r.GetMatches()) == 0 {
		t.Errorf("search = searched %d, %d matches", r.GetSearched(), len(r.GetMatches()))
	}
}

func TestReadRangeClampsToMaxReadMessages(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	for i := range state.MaxReadMessages + 5 {
		appendMsg(t, c, &historydv1.Message{MessageId: int64(i + 1), Text: "m"})
	}
	rng, err := c.history.ReadRange(t.Context(), connect.NewRequest(&historydv1.ReadRangeRequest{Scope: testScope, Limit: 10_000}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(rng.Msg.GetRange().GetMessages()); n != state.MaxReadMessages {
		t.Errorf("ReadRange returned %d messages, want the %d cap", n, state.MaxReadMessages)
	}
}

func TestScanBackwardPagesUntilNextBeforeIsZero(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	var (
		got    []int64
		before int64
	)
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("paging did not end")
		}
		res, err := c.history.ScanBackward(t.Context(), connect.NewRequest(&historydv1.ScanBackwardRequest{
			Scope: testScope, BeforeSeq: before, Limit: 2,
		}))
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, seqs(res.Msg.GetPage().GetMessages())...)
		before = res.Msg.GetPage().GetNextBefore()
		if before == 0 {
			break
		}
	}
	assertIDs(t, "scanned seqs", got, []int64{5, 4, 3, 2, 1})

	res, err := c.history.ScanBackward(t.Context(), connect.NewRequest(&historydv1.ScanBackwardRequest{
		Scope: testScope, Filter: &historydv1.ScanFilter{HasUrl: true},
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertIDs(t, "HasUrl scan ids", messageIDs(res.Msg.GetPage().GetMessages()), []int64{3})
}

func TestSetEarlierSummaryStaleThenCommitted(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	ctx := t.Context()
	ov, err := c.history.Overview(ctx, connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))
	if err != nil {
		t.Fatal(err)
	}
	rev := ov.Msg.GetOverview().GetRevision()
	commit := func(rev int64) error {
		_, err := c.history.SetEarlierSummary(ctx, connect.NewRequest(&historydv1.SetEarlierSummaryRequest{
			Scope: testScope, Commit: &historydv1.SummaryCommit{Text: "summary", FromSeq: 1, ThroughSeq: 2, Revision: rev},
		}))

		return err
	}
	assertWireError(t, commit(rev+100), connect.CodeAborted, ReasonStale)
	if err := commit(rev); err != nil {
		t.Fatalf("commit at the read revision: %v", err)
	}
	tail, err := c.history.ReadTail(ctx, connect.NewRequest(&historydv1.ReadTailRequest{Scope: testScope}))
	if err != nil {
		t.Fatal(err)
	}
	if got := tail.Msg.GetTail(); got.GetSummary() != "summary" || !got.GetOverview().GetHasSummary() ||
		got.GetOverview().GetSummarizedThrough() != 2 {
		t.Errorf("tail after commit = summary %q, overview %v", got.GetSummary(), got.GetOverview())
	}
}

func TestReactionStatuses(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	ctx := t.Context()
	userReaction := func(msgID, userID, updateSeq int64) historydv1.ReactionStatus {
		t.Helper()
		res, err := c.history.SetMessageReactions(ctx, connect.NewRequest(&historydv1.SetMessageReactionsRequest{
			ChatId: testScope.GetChatId(), MessageId: msgID, UserId: userID, UpdateSeq: updateSeq,
			Reactions: []*historydv1.Reaction{{UserId: userID, Name: "u", Emoji: "👍"}},
		}))
		if err != nil {
			t.Fatal(err)
		}

		return res.Msg.GetStatus()
	}
	botReaction := func(msgID int64) historydv1.ReactionStatus {
		t.Helper()
		res, err := c.history.SetBotReaction(ctx, connect.NewRequest(&historydv1.SetBotReactionRequest{
			Scope: testScope, MessageId: msgID, Reaction: &historydv1.Reaction{Emoji: "🔥"},
		}))
		if err != nil {
			t.Fatal(err)
		}

		return res.Msg.GetStatus()
	}

	for _, tc := range []struct {
		name string
		got  func() historydv1.ReactionStatus
		want historydv1.ReactionStatus
	}{
		{"user on bot message", func() historydv1.ReactionStatus { return userReaction(2, 7, 100) }, historydv1.ReactionStatus_REACTION_STATUS_APPLIED},
		{"user replayed update", func() historydv1.ReactionStatus { return userReaction(2, 7, 100) }, historydv1.ReactionStatus_REACTION_STATUS_STALE},
		// An older update of the same user is stale; with user_id and
		// update_seq swapped it would look like a new user (50) and apply.
		{"user older update", func() historydv1.ReactionStatus { return userReaction(2, 7, 50) }, historydv1.ReactionStatus_REACTION_STATUS_STALE},
		{"user on missing message", func() historydv1.ReactionStatus { return userReaction(99, 7, 101) }, historydv1.ReactionStatus_REACTION_STATUS_TARGET_MISSING},
		{"bot on user message", func() historydv1.ReactionStatus { return botReaction(1) }, historydv1.ReactionStatus_REACTION_STATUS_APPLIED},
		{"bot same reaction", func() historydv1.ReactionStatus { return botReaction(1) }, historydv1.ReactionStatus_REACTION_STATUS_UNCHANGED},
		{"bot on missing message", func() historydv1.ReactionStatus { return botReaction(99) }, historydv1.ReactionStatus_REACTION_STATUS_TARGET_MISSING},
	} {
		if got := tc.got(); got != tc.want {
			t.Errorf("%s: status = %v, want %v", tc.name, got, tc.want)
		}
	}

	got, err := c.history.GetMessages(ctx, connect.NewRequest(&historydv1.GetMessagesRequest{Scope: testScope, Ids: []int64{2}}))
	if err != nil {
		t.Fatal(err)
	}
	rs := got.Msg.GetMessages()[0].GetReactions()
	if len(rs) != 1 || rs[0].GetUserId() != 7 || rs[0].GetEmoji() != "👍" || rs[0].GetUpdatedAt() == nil {
		t.Errorf("stored reactions = %v, want one with an engine-assigned updated_at", rs)
	}
}

func TestSearchURLsRoundTrip(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	ctx := t.Context()
	urls := []string{"https://a.example/1", "https://b.example/2"}
	if _, err := c.history.RememberSearchURLs(ctx, connect.NewRequest(&historydv1.RememberSearchURLsRequest{Scope: testScope, Urls: urls})); err != nil {
		t.Fatal(err)
	}
	res, err := c.history.SearchURLs(ctx, connect.NewRequest(&historydv1.SearchURLsRequest{Scope: testScope}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Msg.GetUrls(), urls) {
		t.Errorf("SearchURLs = %v, want %v", res.Msg.GetUrls(), urls)
	}
}

func TestResetAndResetChat(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	ctx := t.Context()
	other := &historydv1.Scope{ChatId: testScope.GetChatId(), TopicId: 99}
	if _, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{
		Scope: other, Message: &historydv1.Message{MessageId: 50, Text: "other topic"},
	})); err != nil {
		t.Fatal(err)
	}
	count := func(scope *historydv1.Scope) int64 {
		t.Helper()
		ov, err := c.history.Overview(ctx, connect.NewRequest(&historydv1.OverviewRequest{Scope: scope}))
		if err != nil {
			t.Fatal(err)
		}

		return ov.Msg.GetOverview().GetRetained().GetCount()
	}

	if _, err := c.history.Reset(ctx, connect.NewRequest(&historydv1.ResetRequest{Scope: testScope})); err != nil {
		t.Fatal(err)
	}
	if count(testScope) != 0 || count(other) != 1 {
		t.Errorf("after Reset: counts %d/%d, want 0/1", count(testScope), count(other))
	}
	if _, err := c.history.ResetChat(ctx, connect.NewRequest(&historydv1.ResetChatRequest{ChatId: testScope.GetChatId()})); err != nil {
		t.Fatal(err)
	}
	if count(other) != 0 {
		t.Errorf("after ResetChat: other topic still holds %d messages", count(other))
	}
}

func TestConversationStats(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	res, err := c.history.Stats(t.Context(), connect.NewRequest(&historydv1.StatsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if st := res.Msg.GetStats(); st.GetStreams() != 1 || st.GetMessages() != 5 || st.GetApproxBytes() <= 0 {
		t.Errorf("stats = %v", st)
	}
}

// TestEngineClampsAreNotErrors proves the daemon passes out-of-range limits,
// IDs and empty keywords to the engine, whose clamped result is returned.
func TestEngineClampsAreNotErrors(t *testing.T) {
	stores, c := serveMemory(t, ServiceOptions{})
	seedConversation(t, c)
	ctx := t.Context()
	engine := stores.Conversations()
	scope := validScope(testScope)

	search := func(q *historydv1.SearchQuery) {
		t.Helper()
		res, err := c.history.Search(ctx, connect.NewRequest(&historydv1.SearchRequest{Scope: testScope, Query: q}))
		if err != nil {
			t.Fatalf("Search %v: %v", q, err)
		}
		want, err := engine.Search(ctx, scope, toStateSearchQuery(q))
		if err != nil {
			t.Fatal(err)
		}
		assertEqual(t, want, toStateSearchResult(res.Msg.GetResult()))
	}
	search(&historydv1.SearchQuery{Keywords: []string{"alpha"}, Limit: -1})
	search(&historydv1.SearchQuery{})

	rng, err := c.history.ReadRange(ctx, connect.NewRequest(&historydv1.ReadRangeRequest{Scope: testScope, Limit: -1}))
	if err != nil {
		t.Fatal(err)
	}
	wantRange, err := engine.ReadRange(ctx, scope, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, wantRange, toStateRange(rng.Msg.GetRange()))
	if len(wantRange.Messages) != 5 {
		t.Errorf("ReadRange limit -1 returned %d messages, want 5", len(wantRange.Messages))
	}

	replies, err := c.history.ListReplies(ctx, connect.NewRequest(&historydv1.ListRepliesRequest{Scope: testScope, ParentId: 2, Limit: -1}))
	if err != nil {
		t.Fatal(err)
	}
	wantReplies, wantMore, err := engine.ListReplies(ctx, scope, 2, nil, -1)
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, wantReplies, toStateMessages(replies.Msg.GetReplies()))
	if replies.Msg.GetMore() != wantMore || len(wantReplies) != 2 {
		t.Errorf("ListReplies limit -1 = %d replies, more %v", len(wantReplies), replies.Msg.GetMore())
	}

	page, err := c.history.ScanBackward(ctx, connect.NewRequest(&historydv1.ScanBackwardRequest{Scope: testScope, Limit: -1}))
	if err != nil {
		t.Fatal(err)
	}
	wantPage, err := engine.ScanBackward(ctx, scope, state.ScanFilter{}, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, wantPage, toStateScanPage(page.Msg.GetPage()))

	msgs, err := c.history.GetMessages(ctx, connect.NewRequest(&historydv1.GetMessagesRequest{Scope: testScope, Ids: []int64{0, -1, 3}}))
	if err != nil {
		t.Fatal(err)
	}
	wantMsgs, err := engine.GetMessages(ctx, scope, []int{0, -1, 3})
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, wantMsgs, toStateMessages(msgs.Msg.GetMessages()))
	assertIDs(t, "GetMessages ids", messageIDs(msgs.Msg.GetMessages()), []int64{3})
}
