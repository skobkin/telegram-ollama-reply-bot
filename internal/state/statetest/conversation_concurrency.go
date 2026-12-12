package statetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// testConcurrentAppendsAndReactions drives one store from many goroutines at
// once and checks the totals afterwards: no lost or duplicated appends, one
// winner per summary revision, one reaction per user, unique revisions. It is
// meant to run under -race. Goroutines report with t.Errorf only; every read
// and every assertion on the final state happens on the test goroutine.
func testConcurrentAppendsAndReactions(t *testing.T, newStore Factory) {
	const (
		writers      = 8
		perWriter    = 40
		topics       = 3
		plainEvery   = 5 // every fifth message of a writer has no message ID
		plainPerUser = (perWriter + plainEvery - 1) / plainEvery
		reactors     = 8
		reactUpdates = 40 // an even count, so the final update ID maps to "👍"
		casContender = 16
	)

	store := newStore(t, Limits{})
	chatID := int64(7)
	topicScope := func(i int) state.ConversationScope {
		return state.ConversationScope{ChatID: chatID, TopicID: i % topics}
	}

	reactScope := state.ConversationScope{ChatID: 8}
	mustStore(t, store, reactScope, botMsg(1, "bot target"))
	mustStore(t, store, reactScope, userMsg(2, "user target"))
	reactBefore := readAll(t, store, reactScope).Revision

	casScope := state.ConversationScope{ChatID: 9}
	mustStore(t, store, casScope, userMsg(1, "one"))
	mustStore(t, store, casScope, userMsg(2, "two"))
	casRevision := readAll(t, store, casScope).Revision

	var (
		stored, already, wrong atomic.Int64
		winners                atomic.Int64
		winner                 atomic.Int64
		wg                     sync.WaitGroup
		start                  = make(chan struct{})
	)

	ctx := t.Context()
	for w := range writers {
		wg.Go(func() {
			<-start
			for i := range perWriter {
				// IDs are unique per writer, so the first append of each is new.
				id := w*1000 + i + 1
				text := fmt.Sprintf("writer %d item %d", w, i)
				if i%plainEvery == 0 {
					id = 0
				}

				result, err := store.AppendMessage(ctx, topicScope(i), state.Message{MessageID: id, Text: text, FromID: int64(w + 1)})
				if err != nil || result.Status != state.AppendStored {
					t.Errorf("append writer %d item %d = %+v, %v; want AppendStored", w, i, result, err)

					continue
				}
				stored.Add(1)
				if id == 0 {
					continue
				}

				// Repeating the append, into another topic, must be a no-op.
				result, err = store.AppendMessage(ctx, topicScope(i+1), state.Message{MessageID: id, Text: "duplicate"})
				switch {
				case err != nil:
					t.Errorf("duplicate append writer %d item %d: %v", w, i, err)
				case result.Status == state.AppendAlreadyPresent:
					already.Add(1)
				default:
					wrong.Add(1)
				}
			}
		})
	}

	// Several goroutines per user race with the same update IDs on one message,
	// and the bot reacts to the user message at the same time.
	for user := int64(1); user <= reactors; user++ {
		for range 2 {
			wg.Go(func() {
				<-start
				for seq := int64(1); seq <= reactUpdates; seq++ {
					emoji := "👎"
					if seq%2 == 0 {
						emoji = "👍"
					}
					result, err := store.SetMessageReactions(ctx, reactScope.ChatID, 1, user, seq, []state.Reaction{{UserID: user, Emoji: emoji}})
					if err != nil || (result.Status != state.ReactionApplied && result.Status != state.ReactionStale) {
						t.Errorf("user %d update %d = %+v, %v; want applied or stale", user, seq, result, err)
					}
				}
			})
		}
	}
	for _, emoji := range []string{"👍", "🔥"} {
		wg.Go(func() {
			<-start
			for range reactUpdates {
				result, err := store.SetBotReaction(ctx, reactScope, 2, botWith(emoji))
				if err != nil || (result.Status != state.ReactionApplied && result.Status != state.ReactionUnchanged) {
					t.Errorf("bot reaction %q = %+v, %v; want applied or unchanged", emoji, result, err)
				}
			}
		})
	}

	// Readers run against the writers.
	for range 2 {
		wg.Go(func() {
			<-start
			for range 30 {
				if _, err := store.Search(ctx, topicScope(0), state.HistorySearchQuery{Keywords: []string{"writer"}, MatchMode: state.HistorySearchMatchModeAny, Limit: 5}); err != nil {
					t.Errorf("Search under load: %v", err)
				}
				if _, err := store.SearchURLs(ctx, reactScope); err != nil {
					t.Errorf("SearchURLs under load: %v", err)
				}
				if _, err := store.ScanBackward(ctx, reactScope, state.ScanFilter{ExcludeOwn: true}, 0, 5); err != nil {
					t.Errorf("ScanBackward under load: %v", err)
				}
				if _, err := store.GetMessageWindow(ctx, reactScope, 2, 2, 2); err != nil {
					t.Errorf("GetMessageWindow under load: %v", err)
				}
			}
		})
	}

	// Concurrent summary commits rendered from one snapshot: one winner.
	for c := range casContender {
		wg.Go(func() {
			<-start
			err := store.SetEarlierSummary(ctx, casScope, state.SummaryCommit{Text: fmt.Sprintf("summary %d", c), FromSeq: 1, ThroughSeq: 1, Revision: casRevision})
			switch {
			case err == nil:
				winners.Add(1)
				winner.Store(int64(c))
			case !errors.Is(err, state.ErrStale):
				t.Errorf("summary commit %d: %v", c, err)
			}
		})
	}

	close(start)
	wg.Wait()

	// Appends: nothing lost, nothing duplicated, per-writer order kept.
	const wantAppends = writers * perWriter
	if got := stored.Load(); got != wantAppends {
		t.Fatalf("stored %d appends, want %d", got, wantAppends)
	}
	if got, want := already.Load(), int64(writers*(perWriter-plainPerUser)); got != want || wrong.Load() != 0 {
		t.Fatalf("%d duplicates reported AlreadyPresent (want %d), %d were stored again", got, want, wrong.Load())
	}

	seenID := map[int]bool{}
	lastItem := map[string]int{} // stream+writer -> last item seen
	total := 0
	revisions := map[int64]string{}
	for topic := range topics {
		scope := state.ConversationScope{ChatID: chatID, TopicID: topic}
		snapshot := readAll(t, store, scope)
		total += len(snapshot.Messages)
		for _, msg := range snapshot.Messages {
			if msg.MessageID > 0 {
				if seenID[msg.MessageID] {
					t.Fatalf("message ID %d is stored twice", msg.MessageID)
				}
				seenID[msg.MessageID] = true
			}

			var writer, item int
			if _, err := fmt.Sscanf(msg.Text, "writer %d item %d", &writer, &item); err != nil {
				t.Fatalf("unexpected message in topic %d: %v", topic, err)
			}
			key := fmt.Sprintf("%d/%d", topic, writer)
			if last, ok := lastItem[key]; ok && item <= last {
				t.Fatalf("topic %d: writer %d item %d arrived after item %d", topic, writer, item, last)
			}
			lastItem[key] = item
		}
		recordRevision(t, revisions, snapshot.Revision, fmt.Sprintf("topic %d", topic))
	}
	if total != wantAppends {
		t.Fatalf("topics hold %d messages, want %d", total, wantAppends)
	}

	// Reactions: one entry per user with the outcome of the highest update ID,
	// and exactly one bot entry.
	snapshot := readAll(t, store, reactScope)
	botTarget, userTarget := snapshot.Messages[0], snapshot.Messages[1]
	if len(botTarget.Reactions) != reactors {
		t.Fatalf("want one reaction per user (%d), got %d", reactors, len(botTarget.Reactions))
	}
	for _, reaction := range botTarget.Reactions {
		if reaction.Emoji != "👍" {
			t.Fatalf("user %d must end with the reaction of the newest update, got %q", reaction.UserID, reaction.Emoji)
		}
	}
	if len(userTarget.Reactions) != 1 || userTarget.Reactions[0].UserID != botActor.UserID {
		t.Fatalf("want exactly one bot reaction, got %+v", userTarget.Reactions)
	}
	if snapshot.Revision <= reactBefore {
		t.Fatalf("applied reactions must advance the revision: %d -> %d", reactBefore, snapshot.Revision)
	}
	recordRevision(t, revisions, snapshot.Revision, "reaction chat")

	// Summary commits: exactly one winner, and it is the stored one.
	if got := winners.Load(); got != 1 {
		t.Fatalf("%d summary commits won the same revision, want 1", got)
	}
	cas := readAll(t, store, casScope)
	if want := fmt.Sprintf("summary %d", winner.Load()); cas.EarlierSummary != want {
		t.Fatalf("stored summary %q is not the winner's %q", cas.EarlierSummary, want)
	}
	if cas.Revision <= casRevision {
		t.Fatalf("a commit must advance the revision: %d -> %d", casRevision, cas.Revision)
	}
	recordRevision(t, revisions, cas.Revision, "summary chat")
}

// recordRevision requires a non-zero revision no other stream has.
func recordRevision(t *testing.T, seen map[int64]string, revision int64, name string) {
	t.Helper()

	if revision == 0 {
		t.Fatalf("%s: revision 0 is reserved for missing streams", name)
	}
	if other, dup := seen[revision]; dup {
		t.Fatalf("%s repeats the revision %d of %s", name, revision, other)
	}
	seen[revision] = name
}

func testCancelledContext(t *testing.T, newStore Factory) {
	store := newStore(t, Limits{})
	scope := state.ConversationScope{ChatID: 1}
	otherChat := state.ConversationScope{ChatID: 2}
	mustStore(t, store, scope, botMsg(5, "answer"))
	mustStore(t, store, otherChat, userMsg(6, "other chat"))
	rememberURLs(t, store, scope, "https://live.example/")
	before := readAll(t, store, scope)
	beforeView := overview(t, store, scope)

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	calls := []struct {
		name string
		call func() error
	}{
		{"AppendMessage", func() error {
			result, err := store.AppendMessage(cancelled, scope, userMsg(7, "new"))
			if result != (state.AppendResult{}) {
				t.Errorf("AppendMessage result = %+v on a canceled context", result)
			}

			return err
		}},
		{"Overview", func() error {
			got, err := store.Overview(cancelled, scope)
			if got != (state.Overview{}) {
				t.Errorf("Overview = %+v on a canceled context", got)
			}

			return err
		}},
		{"ReadTail", func() error {
			got, err := store.ReadTail(cancelled, scope, state.TailQuery{})
			if len(got.Messages) != 0 || got.Overview != (state.Overview{}) {
				t.Errorf("ReadTail returned %d messages on a canceled context", len(got.Messages))
			}

			return err
		}},
		{"ReadRange", func() error {
			got, err := store.ReadRange(cancelled, scope, 0, 10)
			if len(got.Messages) != 0 || got.Overview != (state.Overview{}) {
				t.Errorf("ReadRange returned %d messages on a canceled context", len(got.Messages))
			}

			return err
		}},
		{"Search", func() error {
			got, err := store.Search(cancelled, scope, state.HistorySearchQuery{Keywords: []string{"answer"}})
			if len(got.Matches) != 0 || got.Searched != 0 {
				t.Errorf("Search returned %d matches over %d on a canceled context", len(got.Matches), got.Searched)
			}

			return err
		}},
		{"GetMessages", func() error {
			got, err := store.GetMessages(cancelled, scope, []int{5})
			if len(got) != 0 {
				t.Errorf("GetMessages returned %d messages on a canceled context", len(got))
			}

			return err
		}},
		{"GetMessageWindow", func() error {
			got, err := store.GetMessageWindow(cancelled, scope, 5, 1, 1)
			if got.Found || got.Overview != (state.Overview{}) {
				t.Errorf("GetMessageWindow found the target on a canceled context")
			}

			return err
		}},
		{"ListReplies", func() error {
			got, more, err := store.ListReplies(cancelled, scope, 5, nil, 3)
			if len(got) != 0 || more {
				t.Errorf("ListReplies returned %d replies on a canceled context", len(got))
			}

			return err
		}},
		{"ScanBackward", func() error {
			got, err := store.ScanBackward(cancelled, scope, state.ScanFilter{}, 0, 10)
			if len(got.Messages) != 0 || got.NextBefore != 0 {
				t.Errorf("ScanBackward returned %d messages on a canceled context", len(got.Messages))
			}

			return err
		}},
		{"SetEarlierSummary", func() error {
			return store.SetEarlierSummary(cancelled, scope, state.SummaryCommit{Text: "summary", FromSeq: 1, ThroughSeq: 1, Revision: before.Revision})
		}},
		{"SetMessageReactions", func() error {
			result, err := store.SetMessageReactions(cancelled, scope.ChatID, 5, 9, 1, like(9))
			if result != (state.ReactionResult{}) {
				t.Errorf("SetMessageReactions result = %+v on a canceled context", result)
			}

			return err
		}},
		{"SetBotReaction", func() error {
			result, err := store.SetBotReaction(cancelled, otherChat, 6, botWith("👍"))
			if result != (state.ReactionResult{}) {
				t.Errorf("SetBotReaction result = %+v on a canceled context", result)
			}

			return err
		}},
		{"RememberSearchURLs", func() error {
			return store.RememberSearchURLs(cancelled, scope, []string{"https://canceled.example/"})
		}},
		{"SearchURLs", func() error {
			urls, err := store.SearchURLs(cancelled, scope)
			if len(urls) != 0 {
				t.Errorf("SearchURLs returned %d urls on a canceled context", len(urls))
			}

			return err
		}},
		{"Reset", func() error { return store.Reset(cancelled, scope) }},
		{"ResetChat", func() error { return store.ResetChat(cancelled, otherChat.ChatID) }},
	}
	for _, tc := range calls {
		if err := tc.call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s error = %v, want context.Canceled", tc.name, err)

			continue
		}
	}

	// Nothing changed: not the stream, not the other chat, not the indexes.
	after := readAll(t, store, scope)
	if after.Revision != before.Revision || len(after.Messages) != 1 || len(after.Messages[0].Reactions) != 0 ||
		after.EarlierSummary != "" || overview(t, store, scope) != beforeView {
		t.Fatalf("canceled calls changed the stream: revision %d -> %d, %d messages", before.Revision, after.Revision, len(after.Messages))
	}
	if got := readAll(t, store, otherChat).Messages; len(got) != 1 || len(got[0].Reactions) != 0 {
		t.Fatalf("canceled calls changed the other chat: %d messages", len(got))
	}
	if urls := searchURLs(t, store, scope); len(urls) != 1 || urls[0] != "https://live.example/" {
		t.Fatalf("canceled RememberSearchURLs changed the set: %q", urls)
	}
	// The canceled append must not have reserved its message ID either.
	mustStore(t, store, scope, userMsg(7, "new"))

	t.Run("expired deadline", func(t *testing.T) {
		t.Parallel()

		store := newStore(t, Limits{})
		ctx, cancel := context.WithTimeout(t.Context(), 0)
		defer cancel()

		deadline := state.ConversationScope{ChatID: 1}
		_, err := store.AppendMessage(ctx, deadline, userMsg(1, "late"))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("AppendMessage error = %v, want context.DeadlineExceeded", err)
		}
		if got := len(readAll(t, store, deadline).Messages); got != 0 {
			t.Fatalf("an expired append stored %d messages", got)
		}
		// The deadline must not have burnt the message ID.
		mustStore(t, store, deadline, userMsg(1, "on time"))
	})
}
