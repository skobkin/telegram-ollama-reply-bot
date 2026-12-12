package statetest

import (
	"fmt"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func getMessages(t *testing.T, store state.ConversationStore, scope state.ConversationScope, ids ...int) []state.Message {
	t.Helper()

	got, err := store.GetMessages(t.Context(), scope, ids)
	if err != nil {
		t.Fatalf("GetMessages(scope %+v, %v): %v", scope, ids, err)
	}

	return got
}

func window(t *testing.T, store state.ConversationStore, scope state.ConversationScope, messageID, before, after int) state.Window {
	t.Helper()

	got, err := store.GetMessageWindow(t.Context(), scope, messageID, before, after)
	if err != nil {
		t.Fatalf("GetMessageWindow(scope %+v, id %d, %d, %d): %v", scope, messageID, before, after, err)
	}

	return got
}

func listReplies(t *testing.T, store state.ConversationStore, scope state.ConversationScope, parentID int, exclude []int, limit int) ([]state.Message, bool) {
	t.Helper()

	got, more, err := store.ListReplies(t.Context(), scope, parentID, exclude, limit)
	if err != nil {
		t.Fatalf("ListReplies(scope %+v, parent %d): %v", scope, parentID, err)
	}

	return got, more
}

func scan(t *testing.T, store state.ConversationStore, scope state.ConversationScope, filter state.ScanFilter, beforeSeq int64, limit int) state.ScanPage {
	t.Helper()

	got, err := store.ScanBackward(t.Context(), scope, filter, beforeSeq, limit)
	if err != nil {
		t.Fatalf("ScanBackward(scope %+v, %+v, before %d, limit %d): %v", scope, filter, beforeSeq, limit, err)
	}

	return got
}

// scanAll pages through ScanBackward the way callers must: until NextBefore
// is 0. It fails on a runaway loop.
func scanAll(t *testing.T, store state.ConversationStore, scope state.ConversationScope, filter state.ScanFilter, limit int) ([]state.Message, int) {
	t.Helper()

	var (
		all    []state.Message
		before int64
	)
	for pages := 1; pages <= 100; pages++ {
		page := scan(t, store, scope, filter, before, limit)
		all = append(all, page.Messages...)
		if page.NextBefore == 0 {
			return all, pages
		}
		if before != 0 && page.NextBefore >= before {
			t.Fatalf("cursor did not move back: %d after %d", page.NextBefore, before)
		}
		before = page.NextBefore
	}
	t.Fatal("ScanBackward never reported the end")

	return nil, 0
}

func requireIDs(t *testing.T, what string, messages []state.Message, want ...int) {
	t.Helper()

	if got := messageIDs(messages); !slices.Equal(got, want) {
		t.Fatalf("%s = ids %v, want %v", what, got, want)
	}
}

func testGetMessagesSkipsMissing(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	otherTopic := state.ConversationScope{ChatID: 1, TopicID: 7}
	appendN(t, store, scope, 5)
	mustStore(t, store, scope, state.Message{Text: "no id"})
	mustStore(t, store, otherTopic, userMsg(9, "elsewhere"))

	got := getMessages(t, store, scope, 4, 99, 2, 9, 0, -1)
	requireIDs(t, "GetMessages", got, 4, 2)
	if got[0].Text != "m4" || got[0].Seq != 4 || got[0].ChatID != 1 {
		t.Fatalf("GetMessages returned %+v, want message 4 as stored", got[0])
	}

	// A copy: changing it changes nothing stored.
	got[0].Text = "changed"
	if again := getMessages(t, store, scope, 4); again[0].Text != "m4" {
		t.Fatalf("a changed result leaked into the store: %q", again[0].Text)
	}

	if got := getMessages(t, store, state.ConversationScope{ChatID: 404}, 1); len(got) != 0 {
		t.Fatalf("a scope without a conversation returned ids %v", messageIDs(got))
	}
	if got := getMessages(t, store, scope); len(got) != 0 {
		t.Fatalf("no ids returned ids %v", messageIDs(got))
	}

	t.Run("capped", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		total := state.MaxReadMessages + 5
		appendN(t, store, scope, total)
		ids := make([]int, 0, total)
		for id := 1; id <= total; id++ {
			ids = append(ids, id)
		}
		got := getMessages(t, store, scope, ids...)
		if len(got) != state.MaxReadMessages || got[0].MessageID != 1 || got[len(got)-1].MessageID != state.MaxReadMessages {
			t.Fatalf("GetMessages of %d ids returned %d, want the first %d", total, len(got), state.MaxReadMessages)
		}
	})
}

func testWindowOrdersByMessageID(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	// Stored out of Telegram order on purpose, with one message without an ID.
	for _, id := range []int{10, 30, 20, 50, 40} {
		mustStore(t, store, scope, userMsg(id, fmt.Sprintf("m%d", id)))
	}
	mustStore(t, store, scope, state.Message{Text: "no id"})

	whole := window(t, store, scope, 30, 2, 2)
	if !whole.Found || whole.Target.MessageID != 30 || whole.Target.Text != "m30" {
		t.Fatalf("target = %+v (found %t), want message 30", whole.Target, whole.Found)
	}
	requireIDs(t, "before", whole.Before, 20, 10)
	requireIDs(t, "after", whole.After, 40, 50)
	if !whole.StartReached || !whole.EndReached {
		t.Fatalf("a window over everything must reach both ends, got start %t end %t", whole.StartReached, whole.EndReached)
	}
	if whole.Overview.Retained.Count != 6 || whole.Overview.LastSeq != 6 {
		t.Fatalf("window overview = %+v, want 6 retained messages", whole.Overview)
	}
	if got := overview(t, store, scope); got != whole.Overview {
		t.Fatalf("Overview = %+v, want the window's %+v", got, whole.Overview)
	}

	narrow := window(t, store, scope, 30, 1, 1)
	requireIDs(t, "narrow before", narrow.Before, 20)
	requireIDs(t, "narrow after", narrow.After, 40)
	if narrow.StartReached || narrow.EndReached {
		t.Fatalf("a narrow window must not reach either end, got start %t end %t", narrow.StartReached, narrow.EndReached)
	}
}

func testWindowEdges(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	appendN(t, store, scope, 5)

	missing := window(t, store, scope, 99, 3, 3)
	if missing.Found || len(missing.Before) != 0 || len(missing.After) != 0 {
		t.Fatalf("a missing target = %+v, want not found", missing)
	}
	if missing.Overview.Retained.Count != 5 {
		t.Fatalf("a missing target must still report the overview, got %+v", missing.Overview)
	}
	if got := window(t, store, state.ConversationScope{ChatID: 404}, 1, 3, 3); got.Found || got.Overview != (state.Overview{}) {
		t.Fatalf("a scope without a conversation = %+v, want not found and the zero overview", got)
	}

	oldest := window(t, store, scope, 1, 3, 1)
	requireIDs(t, "before the oldest", oldest.Before)
	requireIDs(t, "after the oldest", oldest.After, 2)
	if !oldest.StartReached || oldest.EndReached {
		t.Fatalf("oldest: start %t end %t, want true false", oldest.StartReached, oldest.EndReached)
	}

	newest := window(t, store, scope, 5, 1, 3)
	requireIDs(t, "before the newest", newest.Before, 4)
	requireIDs(t, "after the newest", newest.After)
	if newest.StartReached || !newest.EndReached {
		t.Fatalf("newest: start %t end %t, want false true", newest.StartReached, newest.EndReached)
	}

	// Zero and negative counts ask for no neighbours on that side.
	bare := window(t, store, scope, 3, 0, -2)
	if !bare.Found || len(bare.Before) != 0 || len(bare.After) != 0 || bare.StartReached || bare.EndReached {
		t.Fatalf("a bare window = before %v after %v start %t end %t, want only the target",
			messageIDs(bare.Before), messageIDs(bare.After), bare.StartReached, bare.EndReached)
	}

	t.Run("capped", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		total := state.MaxReadMessages + 5
		appendN(t, store, scope, total)
		got := window(t, store, scope, total, total, total)
		if len(got.Before) != state.MaxReadMessages || got.StartReached {
			t.Fatalf("window before = %d messages (start %t), want the %d nearest and more remaining", len(got.Before), got.StartReached, state.MaxReadMessages)
		}
	})
}

func testListRepliesBounded(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	replyTo := func(id, parent int) state.Message {
		msg := userMsg(id, fmt.Sprintf("m%d", id))
		msg.ReplyTo = &state.Message{MessageID: parent}

		return msg
	}
	mustStore(t, store, scope, userMsg(1, "parent"))
	mustStore(t, store, scope, replyTo(2, 1))
	mustStore(t, store, scope, replyTo(3, 1))
	mustStore(t, store, scope, replyTo(6, 2))
	mustStore(t, store, scope, replyTo(4, 1))
	mustStore(t, store, scope, replyTo(5, 1))

	got, more := listReplies(t, store, scope, 1, []int{3}, 2)
	requireIDs(t, "first two replies", got, 2, 4)
	if !more {
		t.Fatal("a reply beyond the limit must be reported")
	}

	got, more = listReplies(t, store, scope, 1, []int{3}, 3)
	requireIDs(t, "all replies", got, 2, 4, 5)
	if more {
		t.Fatal("no reply remains beyond the limit")
	}

	// A limit below 1 asks for the cap.
	got, _ = listReplies(t, store, scope, 1, nil, 0)
	requireIDs(t, "uncapped replies", got, 2, 3, 4, 5)

	got, more = listReplies(t, store, scope, 6, nil, 3)
	if len(got) != 0 || more {
		t.Fatalf("a message without replies returned ids %v (more %t)", messageIDs(got), more)
	}
	if got, more := listReplies(t, store, state.ConversationScope{ChatID: 404}, 1, nil, 3); len(got) != 0 || more {
		t.Fatalf("a scope without a conversation returned ids %v (more %t)", messageIDs(got), more)
	}

	t.Run("capped", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		mustStore(t, store, scope, userMsg(1, "parent"))
		for id := 2; id <= state.MaxReadMessages+5; id++ {
			mustStore(t, store, scope, replyTo(id, 1))
		}
		got, more := listReplies(t, store, scope, 1, nil, 1000)
		if len(got) != state.MaxReadMessages || !more {
			t.Fatalf("ListReplies(limit 1000) = %d replies (more %t), want %d and more", len(got), more, state.MaxReadMessages)
		}
	})

	t.Run("exclude list capped", func(t *testing.T) {
		t.Parallel()

		// Only the first MaxReadMessages excluded IDs are honoured; the rest
		// are ignored, as GetMessages ignores IDs beyond the cap.
		store := newStore(t, Limits{})
		mustStore(t, store, scope, userMsg(1, "parent"))
		mustStore(t, store, scope, replyTo(2, 1))
		mustStore(t, store, scope, replyTo(3, 1))
		exclude := make([]int, 0, state.MaxReadMessages+1)
		for id := 1000; len(exclude) < state.MaxReadMessages; id++ {
			exclude = append(exclude, id)
		}
		exclude = append(exclude, 3)
		got, _ := listReplies(t, store, scope, 1, exclude, 10)
		requireIDs(t, "replies with an overlong exclude list", got, 2, 3)
	})
}

// scanFixture stores one message of each kind the scan filters tell apart.
func scanFixture(t *testing.T, store state.ConversationStore, scope state.ConversationScope) {
	t.Helper()

	mustStore(t, store, scope, userMsg(1, "plain words"))
	image := userMsg(2, "look")
	image.HasImage = true
	mustStore(t, store, scope, image)
	mustStore(t, store, scope, userMsg(3, "see https://example.com/a"))
	mustStore(t, store, scope, botMsg(4, "my link http://bot.example/"))
	quoting := userMsg(5, "this one")
	quoting.ReplyTo = &state.Message{MessageID: 3, Text: "see https://example.com/a"}
	mustStore(t, store, scope, quoting)
	botImage := botMsg(6, "")
	botImage.HasImage = true
	mustStore(t, store, scope, botImage)
	mustStore(t, store, scope, userMsg(7, "ftp://files.example/ and www.example.com"))
}

func testScanFilters(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	scanFixture(t, store, scope)

	cases := []struct {
		name   string
		filter state.ScanFilter
		want   []int
	}{
		{"everything", state.ScanFilter{}, []int{7, 6, 5, 4, 3, 2, 1}},
		{"exclude own", state.ScanFilter{ExcludeOwn: true}, []int{7, 5, 3, 2, 1}},
		{"has image", state.ScanFilter{HasImage: true}, []int{6, 2}},
		{"has image, not own", state.ScanFilter{HasImage: true, ExcludeOwn: true}, []int{2}},
		{"has URL", state.ScanFilter{HasURL: true}, []int{5, 4, 3}},
		{"has URL, not own", state.ScanFilter{HasURL: true, ExcludeOwn: true}, []int{5, 3}},
		{"has image and URL", state.ScanFilter{HasImage: true, HasURL: true}, nil},
	}
	for _, tc := range cases {
		page := scan(t, store, scope, tc.filter, 0, 50)
		requireIDs(t, tc.name, page.Messages, tc.want...)
		if page.NextBefore != 0 {
			t.Fatalf("%s: NextBefore = %d after the whole history, want 0", tc.name, page.NextBefore)
		}
	}

	// beforeSeq excludes that message and everything newer.
	requireIDs(t, "before seq 4", scan(t, store, scope, state.ScanFilter{}, 4, 50).Messages, 3, 2, 1)

	empty := scan(t, store, state.ConversationScope{ChatID: 404}, state.ScanFilter{}, 0, 50)
	if len(empty.Messages) != 0 || empty.NextBefore != 0 {
		t.Fatalf("a scope without a conversation = ids %v next %d, want nothing", messageIDs(empty.Messages), empty.NextBefore)
	}
}

func testScanPagesToTheEnd(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	const total = 450
	var want []int
	for id := 1; id <= total; id++ {
		msg := userMsg(id, fmt.Sprintf("m%d", id))
		msg.HasImage = id%2 == 0
		mustStore(t, store, scope, msg)
		if msg.HasImage {
			want = append(want, id)
		}
	}
	slices.Reverse(want)

	got, pages := scanAll(t, store, scope, state.ScanFilter{HasImage: true}, 100)
	requireIDs(t, "paged image scan", got, want...)
	if pages != 3 {
		t.Fatalf("225 matches in pages of 100 took %d pages, want 3", pages)
	}

	// A page that takes the last match reports the end at once.
	got, pages = scanAll(t, store, scope, state.ScanFilter{HasImage: true}, 75)
	if len(got) != len(want) || pages != 3 {
		t.Fatalf("pages of 75 = %d messages in %d pages, want %d in 3", len(got), pages, len(want))
	}

	// The store caps a page whatever the limit.
	for _, limit := range []int{1000, 0, -1} {
		page := scan(t, store, scope, state.ScanFilter{}, 0, limit)
		if len(page.Messages) != state.MaxReadMessages || page.NextBefore == 0 {
			t.Fatalf("ScanBackward(limit %d) = %d messages next %d, want %d and more", limit, len(page.Messages), page.NextBefore, state.MaxReadMessages)
		}
	}
}

func testHasURLMatchesUpperCaseAndQuotedText(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	mustStore(t, store, scope, userMsg(1, "SEE HTTP://EXAMPLE.COM/A"))
	mustStore(t, store, scope, userMsg(2, "mixed hTtPs://example.com/b"))
	quoted := userMsg(3, "what about this")
	quoted.ReplyTo = &state.Message{MessageID: 1, Text: "SEE HTTP://EXAMPLE.COM/A"}
	mustStore(t, store, scope, quoted)
	// The bot's own message quoting a user link still matches without
	// ExcludeOwn: the fetch policy trusts the quoted user text.
	ownQuote := botMsg(4, "noted")
	ownQuote.ReplyTo = &state.Message{MessageID: 2, Text: "mixed hTtPs://example.com/b"}
	mustStore(t, store, scope, ownQuote)
	mustStore(t, store, scope, userMsg(5, "no scheme example.com, half a scheme https:/x"))

	requireIDs(t, "has URL", scan(t, store, scope, state.ScanFilter{HasURL: true}, 0, 50).Messages, 4, 3, 2, 1)
	requireIDs(t, "has URL, not own", scan(t, store, scope, state.ScanFilter{HasURL: true, ExcludeOwn: true}, 0, 50).Messages, 3, 2, 1)
}

func testSearchReportsSearchedCount(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	mustStore(t, store, scope, userMsg(1, "friday dentist"))
	mustStore(t, store, scope, userMsg(2, "lunch at noon"))
	mustStore(t, store, scope, userMsg(3, "friday football"))

	for _, tc := range []struct {
		name    string
		query   state.HistorySearchQuery
		matches int
	}{
		{"matches", state.HistorySearchQuery{Keywords: []string{"friday"}}, 2},
		{"no match", state.HistorySearchQuery{Keywords: []string{"zebra"}}, 0},
		{"no keywords", state.HistorySearchQuery{}, 0},
	} {
		got := searchResult(t, store, scope, tc.query)
		if len(got.Matches) != tc.matches || got.Searched != 3 {
			t.Fatalf("%s: %d matches over %d searched, want %d over 3", tc.name, len(got.Matches), got.Searched, tc.matches)
		}
	}

	if got := searchResult(t, store, state.ConversationScope{ChatID: 404}, state.HistorySearchQuery{Keywords: []string{"friday"}}); len(got.Matches) != 0 || got.Searched != 0 {
		t.Fatalf("a scope without a conversation = %d matches over %d searched, want none", len(got.Matches), got.Searched)
	}
}

func testSearchIsCapped(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	total := state.MaxReadMessages + 5
	for id := 1; id <= total; id++ {
		mustStore(t, store, scope, userMsg(id, fmt.Sprintf("friday m%d", id)))
	}

	// A limit below 1 or above the cap asks for the cap.
	for _, limit := range []int{0, -1, 1000} {
		got := searchResult(t, store, scope, state.HistorySearchQuery{Keywords: []string{"friday"}, Limit: limit})
		if len(got.Matches) != state.MaxReadMessages || got.Searched != total {
			t.Fatalf("Search(limit %d) = %d matches over %d searched, want %d over %d", limit, len(got.Matches), got.Searched, state.MaxReadMessages, total)
		}
	}
	if got := searchResult(t, store, scope, state.HistorySearchQuery{Keywords: []string{"friday"}, Limit: 3}); len(got.Matches) != 3 {
		t.Fatalf("Search(limit 3) = %d matches, want 3", len(got.Matches))
	}
}
