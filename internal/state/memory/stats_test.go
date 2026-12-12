package memory

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

func conversationStats(t testing.TB, store state.ConversationStore) state.ConversationStats {
	t.Helper()

	stats, err := store.Stats(t.Context())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}

	return stats
}

func TestStatsCountEvictionsTrimsAndRejections(t *testing.T) {
	t.Parallel()

	t.Run("StreamEvictionsAndRetained", func(t *testing.T) {
		t.Parallel()

		store := New(Config{HistoryStreamsMax: 2}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Conversations()
		if got := conversationStats(t, store); got != (state.ConversationStats{}) {
			t.Fatalf("Stats of a new store = %+v, want zero", got)
		}

		for chat := int64(1); chat <= 3; chat++ {
			mustAppend(t, store, state.ConversationScope{ChatID: chat}, state.Message{Text: "hello", FromID: 1, MessageID: int(chat)})
		}
		mustAppend(t, store, state.ConversationScope{ChatID: 3}, state.Message{Text: "again", FromID: 1, MessageID: 4})

		stats := conversationStats(t, store)
		if stats.StreamEvictions != 1 {
			t.Fatalf("StreamEvictions = %d, want 1", stats.StreamEvictions)
		}
		if stats.Streams != 2 || stats.Messages != 3 || stats.ApproxBytes <= 0 {
			t.Fatalf("Streams = %d, Messages = %d, ApproxBytes = %d; want 2 streams, 3 messages and a size",
				stats.Streams, stats.Messages, stats.ApproxBytes)
		}

		// A reset is not an eviction, and retained numbers follow it.
		if err := store.ResetChat(t.Context(), 3); err != nil {
			t.Fatalf("ResetChat: %v", err)
		}
		after := conversationStats(t, store)
		if after.StreamEvictions != 1 || after.Streams != 1 || after.Messages != 1 {
			t.Fatalf("after ResetChat: %+v; want the eviction count kept and one stream with one message", after)
		}
	})

	t.Run("TrimmedMessages", func(t *testing.T) {
		t.Parallel()

		store := New(Config{HistoryMaxBytes: 4000}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Conversations()
		scope := state.ConversationScope{ChatID: 1}
		bulk := strings.Repeat("filler ", 210)
		const appended = 6
		for i := 1; i <= appended; i++ {
			mustAppend(t, store, scope, state.Message{Text: bulk, FromID: 1, MessageID: i})
		}

		stats := conversationStats(t, store)
		if stats.TrimmedMessages == 0 {
			t.Fatal("TrimmedMessages = 0, want the head trims counted")
		}
		if stats.Streams != 1 || int64(stats.Messages)+stats.TrimmedMessages != appended {
			t.Fatalf("Messages = %d, TrimmedMessages = %d; want them to add up to %d", stats.Messages, stats.TrimmedMessages, appended)
		}
		if stats.StreamEvictions != 0 {
			t.Fatalf("StreamEvictions = %d, want 0: the only stream is trimmed, not dropped", stats.StreamEvictions)
		}
	})

	t.Run("SummaryCommitsAndRejections", func(t *testing.T) {
		t.Parallel()

		store := New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Conversations()
		scope := state.ConversationScope{ChatID: 1}
		mustAppend(t, store, scope, state.Message{Text: "one", FromID: 1, MessageID: 1})
		mustAppend(t, store, scope, state.Message{Text: "two", FromID: 1, MessageID: 2})
		revision := mustSnapshot(t, store, scope).Revision

		if !commitSummary(t, store, scope, "summary", 1, revision) {
			t.Fatal("commit against the current revision must be accepted")
		}
		// The same revision again: the first commit moved it.
		if commitSummary(t, store, scope, "late", 2, revision) {
			t.Fatal("commit against a spent revision must be rejected")
		}
		// An invalid commit is a caller error, not a stale rejection.
		err := store.SetEarlierSummary(t.Context(), scope, state.SummaryCommit{Text: "", FromSeq: 1, ThroughSeq: 2})
		if err == nil {
			t.Fatal("an empty summary must be refused")
		}

		stats := conversationStats(t, store)
		if stats.SummaryCommits != 1 || stats.SummaryRejections != 1 {
			t.Fatalf("SummaryCommits = %d, SummaryRejections = %d; want 1 and 1", stats.SummaryCommits, stats.SummaryRejections)
		}
	})
}

func TestImageStatsCountEvictions(t *testing.T) {
	t.Parallel()

	store := New(Config{ImageCacheMaxBytes: 100}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Images()
	for i, key := range []string{"a", "b", "c"} {
		if err := store.Set(t.Context(), &state.ImageMeta{FileID: key}, strings.Repeat("d", 40)); err != nil {
			t.Fatalf("Set %d: %v", i, err)
		}
	}

	stats, err := store.Stats(t.Context())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Evictions != 1 || stats.Entries != 2 {
		t.Fatalf("Evictions = %d, Entries = %d; want 1 and 2", stats.Evictions, stats.Entries)
	}
	if stats.ApproxBytes > 100 {
		t.Fatalf("ApproxBytes = %d, want at most the 100-byte limit", stats.ApproxBytes)
	}
}

func TestImageStatsDoNotCountExpiryAsEviction(t *testing.T) {
	t.Parallel()

	store := New(Config{ImageCacheTTL: 10 * time.Millisecond}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Images()
	meta := &state.ImageMeta{FileID: "a"}
	if err := store.Set(t.Context(), meta, "described"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	time.Sleep(20 * time.Millisecond)

	if _, ok, err := store.Get(t.Context(), meta); err != nil || ok {
		t.Fatalf("Get after the TTL = %v, %v; want an expired miss", ok, err)
	}
	stats, err := store.Stats(t.Context())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Evictions != 0 || stats.Entries != 0 || stats.Misses != 1 {
		t.Fatalf("Stats = %+v; want an expired entry gone, counted as a miss and not as an eviction", stats)
	}
}

// The engine logs only scope IDs, counts and outcomes: an evicted image's
// cache key and a reacting user's ID stay out of the log.
func TestEngineLogsCarryNoKeysOrUserIDs(t *testing.T) {
	t.Parallel()

	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	engine := New(Config{ImageCacheMaxBytes: 100}, logger)
	for i, key := range []string{"secret-key-a", "secret-key-b", "secret-key-c"} {
		if err := engine.Images().Set(t.Context(), &state.ImageMeta{FileUniqueID: key}, strings.Repeat("d", 40)); err != nil {
			t.Fatalf("Set %d: %v", i, err)
		}
	}

	store := engine.Conversations()
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "hi", IsMe: true, MessageID: 5})
	const userID = 987654321
	reactions := []state.Reaction{{UserID: userID, Emoji: "👍"}}
	for _, seq := range []int64{2, 1} {
		if _, err := store.SetMessageReactions(t.Context(), 1, 5, userID, seq, reactions); err != nil {
			t.Fatalf("SetMessageReactions(seq %d): %v", seq, err)
		}
	}

	out := logs.String()
	if !strings.Contains(out, "evicting image cache entry") || !strings.Contains(out, "rejecting stale reaction update") {
		t.Fatalf("expected eviction and stale-reaction logs, got:\n%s", out)
	}
	if strings.Contains(out, "secret-key") || strings.Contains(out, "987654321") {
		t.Fatalf("engine log carries a cache key or a user ID:\n%s", out)
	}
}
