package memory

import (
	"context"
	"errors"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func TestMemoryStoreHonoursCancelledContext(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 5, Text: "answer"})
	mustAppend(t, store, state.ConversationScope{ChatID: 2}, state.Message{MessageID: 6, Text: "other chat"})
	before := mustSnapshot(t, store, scope)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	calls := map[string]func() error{
		"AppendMessage": func() error {
			result, err := store.AppendMessage(ctx, scope, state.Message{MessageID: 7, Text: "new"})
			if result != (state.AppendResult{}) {
				t.Errorf("AppendMessage result = %+v on a canceled context", result)
			}

			return err
		},
		"Snapshot": func() error {
			snapshot, err := store.Snapshot(ctx, scope)
			if snapshot.MessageCount != 0 || len(snapshot.Messages) != 0 {
				t.Errorf("Snapshot returned data on a canceled context: %+v", snapshot)
			}

			return err
		},
		"Search": func() error {
			result, err := store.Search(ctx, scope, state.HistorySearchQuery{Keywords: []string{"answer"}})
			if len(result.Matches) != 0 {
				t.Errorf("Search returned %d matches on a canceled context", len(result.Matches))
			}

			return err
		},
		"SetEarlierSummary": func() error {
			return store.SetEarlierSummary(ctx, scope, state.SummaryCommit{Text: "summary", FromSeq: 1, ThroughSeq: 1, Revision: before.Revision})
		},
		"SetMessageReactions": func() error {
			result, err := store.SetMessageReactions(ctx, scope.ChatID, 5, 9, 1, []state.Reaction{{UserID: 9, Emoji: "👍"}})
			if result != (state.ReactionResult{}) {
				t.Errorf("SetMessageReactions result = %+v on a canceled context", result)
			}

			return err
		},
		"SetBotReaction": func() error {
			result, err := store.SetBotReaction(ctx, scope, 5, state.Reaction{UserID: 1, Emoji: "👍"})
			if result != (state.ReactionResult{}) {
				t.Errorf("SetBotReaction result = %+v on a canceled context", result)
			}

			return err
		},
		"RememberSearchURLs": func() error {
			return store.RememberSearchURLs(ctx, scope, []string{"https://a.example/"})
		},
		"SearchURLs": func() error {
			urls, err := store.SearchURLs(ctx, scope)
			if len(urls) != 0 {
				t.Errorf("SearchURLs returned %q on a canceled context", urls)
			}

			return err
		},
		"Reset":     func() error { return store.Reset(ctx, scope) },
		"ResetChat": func() error { return store.ResetChat(ctx, 2) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s error = %v, want context.Canceled", name, err)
		}
	}

	after := mustSnapshot(t, store, scope)
	if after.Revision != before.Revision || after.MessageCount != 1 || len(after.Messages[0].Reactions) != 0 ||
		after.EarlierSummary != "" || after.LastUpdatedAtUTC != before.LastUpdatedAtUTC {
		t.Fatalf("canceled calls changed the stream: before %+v, after %+v", before, after)
	}
	if got := mustSnapshot(t, store, state.ConversationScope{ChatID: 2}).MessageCount; got != 1 {
		t.Fatalf("canceled ResetChat dropped the other chat: %d messages left", got)
	}
	if urls := mustSearchURLs(t, store, scope); len(urls) != 0 {
		t.Fatalf("canceled RememberSearchURLs stored %q", urls)
	}
}

func TestMemoryStoreHonoursExpiredDeadline(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()

	_, err := store.AppendMessage(ctx, state.ConversationScope{ChatID: 1}, state.Message{Text: "late"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AppendMessage error = %v, want context.DeadlineExceeded", err)
	}
	if got := mustSnapshot(t, store, state.ConversationScope{ChatID: 1}).MessageCount; got != 0 {
		t.Fatalf("expired append stored %d messages", got)
	}
}

func TestAppendMessageReportsStored(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	result, err := store.AppendMessage(t.Context(), state.ConversationScope{ChatID: 1}, state.Message{MessageID: 1, Text: "hi"})
	if err != nil || result.Status != state.AppendStored {
		t.Fatalf("AppendMessage = %+v, %v; want AppendStored", result, err)
	}
}

func TestSetEarlierSummaryReportsErrStale(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 1}

	if err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "gone", FromSeq: 1, ThroughSeq: 1, Revision: 1}); !errors.Is(err, state.ErrStale) {
		t.Fatalf("commit on a missing stream = %v, want ErrStale", err)
	}

	mustAppend(t, store, scope, state.Message{Text: "hi"})
	revision := mustSnapshot(t, store, scope).Revision
	if err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "old", FromSeq: 1, ThroughSeq: 1, Revision: revision + 1}); !errors.Is(err, state.ErrStale) {
		t.Fatalf("commit against a wrong revision = %v, want ErrStale", err)
	}
	if err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "ok", FromSeq: 1, ThroughSeq: 1, Revision: revision}); err != nil {
		t.Fatalf("commit against the current revision = %v", err)
	}
}

func TestReactionResultStatuses(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 100}
	mustAppend(t, store, scope, state.Message{IsMe: true, MessageID: 11, Text: "bot answer"})
	mustAppend(t, store, scope, state.Message{MessageID: 10, Text: "user question"})
	like := []state.Reaction{{UserID: 42, Emoji: "👍"}}

	incoming := func(chatID int64, messageID int, seq int64) state.ReactionStatus {
		t.Helper()

		result, err := store.SetMessageReactions(t.Context(), chatID, messageID, 42, seq, like)
		if err != nil {
			t.Fatalf("SetMessageReactions: %v", err)
		}

		return result.Status
	}
	if got := incoming(100, 11, 10); got != state.ReactionApplied {
		t.Fatalf("first update = %v, want ReactionApplied", got)
	}
	if got := incoming(100, 11, 10); got != state.ReactionStale {
		t.Fatalf("repeated update ID = %v, want ReactionStale", got)
	}
	if got := incoming(100, 999, 11); got != state.ReactionTargetMissing {
		t.Fatalf("unknown message = %v, want ReactionTargetMissing", got)
	}
	if got := incoming(100, 10, 12); got != state.ReactionTargetMissing {
		t.Fatalf("user message = %v, want ReactionTargetMissing", got)
	}
	if got := incoming(100, 0, 13); got != state.ReactionTargetMissing {
		t.Fatalf("zero message ID = %v, want ReactionTargetMissing", got)
	}

	bot := state.Reaction{UserID: 1, Emoji: "😂"}
	botStatus := func(messageID int) state.ReactionStatus {
		t.Helper()

		result, err := store.SetBotReaction(t.Context(), scope, messageID, bot)
		if err != nil {
			t.Fatalf("SetBotReaction: %v", err)
		}

		return result.Status
	}
	if got := botStatus(10); got != state.ReactionApplied {
		t.Fatalf("bot reaction = %v, want ReactionApplied", got)
	}
	if got := botStatus(10); got != state.ReactionUnchanged {
		t.Fatalf("identical bot reaction = %v, want ReactionUnchanged", got)
	}
	if got := botStatus(11); got != state.ReactionTargetMissing {
		t.Fatalf("bot reaction on a bot message = %v, want ReactionTargetMissing", got)
	}
	if got := botStatus(0); got != state.ReactionTargetMissing {
		t.Fatalf("bot reaction on message 0 = %v, want ReactionTargetMissing", got)
	}
}
