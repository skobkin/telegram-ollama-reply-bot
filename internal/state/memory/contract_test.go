package memory

import (
	"io"
	"log/slog"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/statetest"
)

// TestConversationStoreContract runs the shared contract suite against the
// memory store. The factory maps the suite's limits to the memory config; a
// zero limit keeps the memory defaults.
func TestConversationStoreContract(t *testing.T) {
	t.Parallel()

	statetest.RunConversationStoreTests(t, func(t *testing.T, limits statetest.Limits) state.ConversationStore {
		t.Helper()

		return New(Config{
			HistoryMaxBytes:   limits.HistoryMaxBytes,
			HistoryStreamsMax: limits.HistoryStreamsMax,
		}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Conversations()
	})
}

// TestImageStoreContract runs the shared image cache suite against the memory
// store with its default limits.
func TestImageStoreContract(t *testing.T) {
	t.Parallel()

	statetest.RunImageStoreTests(t, func(*testing.T) state.ImageStore {
		return New(Config{}, slog.New(slog.NewJSONHandler(io.Discard, nil))).Images()
	})
}
