package memory

import (
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

func newSearchURLStore(cfg Config) *ConversationStore {
	return New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))).Conversations().(*ConversationStore)
}

func TestSearchURLsStayInTheirScope(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 1, TopicID: 2}
	others := []state.ConversationScope{{ChatID: 1, TopicID: 3}, {ChatID: 4, TopicID: 2}}
	for _, each := range append([]state.ConversationScope{scope}, others...) {
		mustAppend(t, store, each, state.Message{Text: "hi"})
	}

	mustRememberSearchURLs(t, store, scope, []string{"https://a.example/", "https://b.example/"})

	if got := mustSearchURLs(t, store, scope); !slices.Equal(got, []string{"https://a.example/", "https://b.example/"}) {
		t.Fatalf("search urls = %q", got)
	}
	for _, other := range others {
		if got := mustSearchURLs(t, store, other); len(got) != 0 {
			t.Fatalf("scope %+v sees foreign urls: %q", other, got)
		}
	}
}

// The set keeps the newest unique URLs, so a chat that searches a lot cannot
// grow it without bound.
func TestSearchURLsAreBoundedAndDeduplicated(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "hi"})

	url := func(i int) string { return fmt.Sprintf("https://example.com/%d", i) }
	for i := range maxSearchURLsPerStream {
		mustRememberSearchURLs(t, store, scope, []string{url(i)})
	}
	// Seeing the oldest again makes it the newest.
	mustRememberSearchURLs(t, store, scope, []string{url(0), url(0), ""})
	mustRememberSearchURLs(t, store, scope, []string{url(maxSearchURLsPerStream)})

	got := mustSearchURLs(t, store, scope)
	if len(got) != maxSearchURLsPerStream {
		t.Fatalf("kept %d urls, want %d", len(got), maxSearchURLsPerStream)
	}
	if !slices.Contains(got, url(0)) || slices.Contains(got, url(1)) || slices.Contains(got, "") {
		t.Fatalf("unexpected survivors: %q", got)
	}
}

func TestSearchURLsAreDroppedWithTheConversation(t *testing.T) {
	t.Parallel()

	scope := state.ConversationScope{ChatID: 1}
	for name, reset := range map[string]func(state.ConversationStore){
		"reset":      func(store state.ConversationStore) { mustReset(t, store, scope) },
		"reset chat": func(store state.ConversationStore) { mustResetChat(t, store, scope.ChatID) },
	} {
		store := newSearchURLStore(Config{})
		mustAppend(t, store, scope, state.Message{Text: "hi"})
		mustRememberSearchURLs(t, store, scope, []string{"https://a.example/"})

		reset(store)
		mustAppend(t, store, scope, state.Message{Text: "again"})

		if got := mustSearchURLs(t, store, scope); len(got) != 0 {
			t.Fatalf("%s kept urls: %q", name, got)
		}
	}
}

func TestSearchURLsAreDroppedWithAnEvictedConversation(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{HistoryStreamsMax: 1})
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "hi"})
	mustRememberSearchURLs(t, store, scope, []string{"https://a.example/"})

	mustAppend(t, store, state.ConversationScope{ChatID: 2}, state.Message{Text: "hi"})
	mustAppend(t, store, scope, state.Message{Text: "back"})

	if got := mustSearchURLs(t, store, scope); len(got) != 0 {
		t.Fatalf("eviction kept urls: %q", got)
	}
}

// Without a conversation there is nothing to tie the URLs to, so they are not
// stored and no stream appears.
func TestSearchURLsNeedAConversation(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 1}

	mustRememberSearchURLs(t, store, scope, []string{"https://a.example/"})

	if got := mustSearchURLs(t, store, scope); len(got) != 0 {
		t.Fatalf("urls without a conversation: %q", got)
	}
	if snapshot := mustSnapshot(t, store, scope); snapshot.MessageCount != 0 || snapshot.ApproxBytes != 0 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestSearchURLsCountTowardTheByteBudget(t *testing.T) {
	t.Parallel()

	store := newSearchURLStore(Config{})
	scope := state.ConversationScope{ChatID: 1}
	mustAppend(t, store, scope, state.Message{Text: "hi"})
	before := mustSnapshot(t, store, scope).ApproxBytes

	const url = "https://example.com/page"
	mustRememberSearchURLs(t, store, scope, []string{url})
	mustRememberSearchURLs(t, store, scope, []string{url})

	if got := mustSnapshot(t, store, scope).ApproxBytes - before; got != int64(len(url)) {
		t.Fatalf("accounted %d bytes, want %d", got, len(url))
	}
}
