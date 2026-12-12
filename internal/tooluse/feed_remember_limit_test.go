package tooluse

import (
	"context"
	"testing"

	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/state"
)

// One remember call of a feed tool must fit the history daemon's per-call
// limit: the remote client keeps only the newest URLs of a larger call, so
// the oldest links the model was just shown would not be trusted later.
func TestFeedToolsRememberWithinTheDaemonLimit(t *testing.T) {
	for name, limit := range map[string]int{"read_feed items": maxFeedItemLimit, "find_feeds feeds": maxFeedsFound} {
		if limit > historyd.MaxURLsPerRemember {
			t.Errorf("%s: up to %d URLs per call, above the daemon's %d", name, limit, historyd.MaxURLsPerRemember)
		}
	}
}

// countingRemembers counts RememberSearchURLs calls.
type countingRemembers struct {
	state.ConversationStore
	calls int
}

func (s *countingRemembers) RememberSearchURLs(ctx context.Context, scope state.ConversationScope, urls []string) error {
	s.calls++

	return s.ConversationStore.RememberSearchURLs(ctx, scope, urls)
}

// A tool call that returned no usable URL (an empty feed, no search results)
// sends nothing to the store: with the remote backend that would be an RPC,
// and a WARN with a zero count during an outage.
func TestRememberToolURLsSkipsAnEmptyBatch(t *testing.T) {
	t.Parallel()

	f := newFetchFixture(nil)
	store := &countingRemembers{ConversationStore: f.history}
	f.runtime.history = store
	call := CallContext{Scope: state.ConversationScope{ChatID: 1}}

	f.runtime.rememberToolURLs(t.Context(), call, nil)
	f.runtime.rememberToolURLs(t.Context(), call, []string{"not a url", "ftp://example.com/x"})
	if store.calls != 0 {
		t.Fatalf("empty batches reached the store %d times", store.calls)
	}

	f.runtime.rememberToolURLs(t.Context(), call, []string{"https://example.com/a"})
	if store.calls != 1 {
		t.Fatalf("a batch with a URL reached the store %d times, want 1", store.calls)
	}
}
