package memory

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/state"
)

// dropHeadMessageSets covers what shapes an index: tokens shared and not,
// tokens first seen in the head and met again later in another order, messages
// without tokens, quoted text and what does not enter the index.
func dropHeadMessageSets() map[string][]state.Message {
	texts := func(values ...string) []state.Message {
		messages := make([]state.Message, 0, len(values))
		for _, value := range values {
			messages = append(messages, state.Message{Text: value})
		}

		return messages
	}

	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // reproducible test data
	random := make([]state.Message, 40)
	for i := range random {
		var text strings.Builder
		for range rng.IntN(8) {
			fmt.Fprintf(&text, "w%d ", rng.IntN(30))
		}
		random[i] = state.Message{Text: text.String()}
	}

	return map[string][]state.Message{
		"no messages":   {},
		"shared tokens": texts("one two", "two one", "one", "two two one"),
		"unique tokens": texts("alpha beta", "gamma delta", "epsilon", "zeta eta theta"),
		"reordered reuse": texts("alpha beta gamma", "delta gamma", "gamma epsilon beta beta",
			"alpha zeta delta", "beta"),
		"without tokens":      texts("", "...", "word", "", "?!", "word other"),
		"only without tokens": texts("", "...", ""),
		"quoted text": {
			{Name: "Ann", Username: "ann", Text: "first words"},
			{Name: "Bob", Text: "answer", ReplyTo: &state.Message{Name: "Ann", Text: "first words"}},
			{ReplyTo: &state.Message{Text: "only quoted", ReplyTo: &state.Message{Text: "deeper"}}},
			{Name: "Ann", Text: "again"},
		},
		"reactions and media": {
			{Name: "Ann", Text: "look", HasImage: true, Image: "a red cat"},
			{Name: "Bot", Text: "nice", IsMe: true, Reactions: []state.Reaction{{UserID: 1, Name: "Eve", Emoji: "👍"}}},
			{HasImage: true},
			{Name: "Bob", Attachment: &state.Attachment{Kind: "poll", Label: "lunch"}},
		},
		"random": random,
	}
}

// indexAsStored builds the index one append at a time, as the store does.
func indexAsStored(messages []state.Message) *conversationSearchIndex {
	index := buildSearchIndex(nil)
	for position, msg := range messages {
		index.appendMessage(position, msg)
	}

	return index
}

func assertSameIndex(t *testing.T, got, want *conversationSearchIndex, what string) {
	t.Helper()

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s differs from a fresh build:\n got %#v\nwant %#v", what, got, want)
	}
}

func TestSearchIndexDropHeadMatchesFreshBuild(t *testing.T) {
	t.Parallel()

	later := []state.Message{{Text: "gamma w1 brand new"}, {Text: "word one"}}
	for name, messages := range dropHeadMessageSets() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for n := 0; n <= len(messages); n++ {
				index := indexAsStored(messages)
				index.dropHead(n)
				assertSameIndex(t, index, buildSearchIndex(messages[n:]), fmt.Sprintf("dropHead(%d)", n))

				// The store keeps appending to the index, and trimming it again.
				rest := slices.Concat(messages[n:], later)
				for i, msg := range later {
					index.appendMessage(len(messages)-n+i, msg)
				}
				assertSameIndex(t, index, buildSearchIndex(rest), fmt.Sprintf("appending after dropHead(%d)", n))
				index.dropHead(1)
				assertSameIndex(t, index, buildSearchIndex(rest[1:]), fmt.Sprintf("a second drop after dropHead(%d)", n))
			}
		})
	}
}

// What the trim counts on: the bytes of the head, message by message, are
// exactly what dropping it frees.
func TestSearchIndexReclaimedBytesAreExact(t *testing.T) {
	t.Parallel()

	for name, messages := range dropHeadMessageSets() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			index := indexAsStored(messages)
			var reclaimed int64
			for n, msg := range messages {
				reclaimed += index.reclaimedBytes(n)
				want := index.bytes - buildSearchIndex(messages[n+1:]).bytes
				if reclaimed != want {
					t.Fatalf("dropping %d messages (last %q): counted %d bytes, frees %d", n+1, msg.Text, reclaimed, want)
				}
			}
		})
	}
}
