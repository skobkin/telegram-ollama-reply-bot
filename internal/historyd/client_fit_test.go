package historyd

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// invalidByte is not valid UTF-8 and grows when repaired.
const invalidByte = "\xff"

// quoteChain returns a message quoting depth nested messages; the texts name
// their level.
func quoteChain(depth int) state.Message {
	m := state.Message{Text: fmt.Sprintf("level %d", depth), MessageID: depth + 1}
	for level := depth - 1; level >= 0; level-- {
		quoted := m
		m = state.Message{Text: fmt.Sprintf("level %d", level), MessageID: level + 1, ReplyTo: &quoted}
	}

	return m
}

// oversizedAtDeepestKept returns a chain of depth quoted messages whose
// deepest kept one has a text and an image description over the bounds.
func oversizedAtDeepestKept(depth int) state.Message {
	m := quoteChain(depth)
	cur := &m
	for range maxReplyDepth {
		cur = cur.ReplyTo
	}
	cur.Text = strings.Repeat("a", maxMessageTextBytes+1)
	cur.Image = strings.Repeat("b", maxImageDescriptionBytes+1)

	return m
}

// deepCopy copies a message through its wire form.
func deepCopy(m state.Message) state.Message { return toStateMessage(toProtoMessage(m)) }

// sendable fits and repairs m the way the client does and validates the result
// the way the daemon does.
func sendable(t *testing.T, m state.Message) (state.Message, bool) {
	t.Helper()
	fitted, cut := fitMessage(m)
	req := &historydv1.AppendMessageRequest{
		Scope:   &historydv1.Scope{ChatId: -100},
		Message: toProtoMessage(fitted),
	}
	repaired, ok := repairUTF8(req).(*historydv1.AppendMessageRequest)
	if !ok {
		t.Fatalf("repairUTF8 changed the message type")
	}
	if err := validateAppendMessage(repaired); err != nil {
		t.Fatalf("the daemon rejects the fitted message: %v", err)
	}
	// The wire encoding must succeed too.
	if _, err := proto.Marshal(repaired); err != nil {
		t.Fatalf("marshal: %v", err)
	}

	return toStateMessage(repaired.GetMessage()), cut
}

func TestFitMessageMakesMessagesSendable(t *testing.T) {
	longText := strings.Repeat("я€😀", 8<<10) // 72 KiB
	longImage := withQuote(state.Message{HasImage: true, Image: longText})
	invalidEverywhere := state.Message{
		Name:       "na" + invalidByte + "me",
		Text:       "te" + invalidByte + "xt",
		Attachment: &state.Attachment{Kind: state.AttachmentSticker, Label: "la" + invalidByte + "bel"},
		Reactions:  []state.Reaction{{UserID: 7, Emoji: "e" + invalidByte}},
	}
	// At the bound before repair, over it once U+FFFD takes three bytes.
	invalidAtBound := state.Message{
		Text:  strings.Repeat("a", maxMessageTextBytes-1) + invalidByte,
		Image: invalidByte + strings.Repeat("b", maxImageDescriptionBytes-1),
	}

	cases := []struct {
		name string
		msg  state.Message
		cut  bool
	}{
		{"long text", state.Message{Text: longText}, true},
		{"long quoted image description", longImage, true},
		{"deep reply chain", quoteChain(6), true},
		{"long deepest quote", oversizedAtDeepestKept(maxReplyDepth), true},
		{"long deepest kept quote of a deep chain", oversizedAtDeepestKept(6), true},
		{"invalid UTF-8", invalidEverywhere, false},
		{"invalid UTF-8 at the bound", invalidAtBound, true},
		{"invalid UTF-8 quoted at depth", withQuote(withQuote(invalidEverywhere)), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := deepCopy(tc.msg)
			if _, cut := sendable(t, tc.msg); cut != tc.cut {
				t.Errorf("cut = %t, want %t", cut, tc.cut)
			}
			// Invalid strings survive deepCopy, so this compares every field.
			if !reflect.DeepEqual(deepCopy(tc.msg), before) {
				t.Error("the input was changed")
			}
		})
	}
}

func withQuote(quoted state.Message) state.Message {
	return state.Message{Text: "reply", ReplyTo: &quoted}
}

func TestFitMessageRepairsEveryString(t *testing.T) {
	got, _ := sendable(t, state.Message{
		Name:       "na" + invalidByte + "me",
		Text:       "te" + invalidByte + "xt",
		Attachment: &state.Attachment{Kind: state.AttachmentSticker, Label: "la" + invalidByte + "bel"},
		Reactions:  []state.Reaction{{Emoji: "e" + invalidByte}},
	})
	want := []string{"na�me", "te�xt", "la�bel", "e�"}
	have := []string{got.Name, got.Text, got.Attachment.Label, got.Reactions[0].Emoji}
	if !slices.Equal(have, want) {
		t.Errorf("repaired strings = %q, want %q", have, want)
	}
}

func TestFitMessageKeepsNormalMessages(t *testing.T) {
	msg := quoteChain(maxReplyDepth)
	msg.Text = strings.Repeat("a", maxMessageTextBytes)
	msg.ReplyTo.Image = strings.Repeat("b", maxImageDescriptionBytes)
	msg.Reactions = []state.Reaction{{UserID: 1, Emoji: "👍"}}

	got, cut := fitMessage(msg)
	if cut {
		t.Error("cut = true for a message within the bounds")
	}
	if !reflect.DeepEqual(got, msg) {
		t.Error("the message changed")
	}
}

func TestFitMessageKeepsNearestQuotes(t *testing.T) {
	msg := quoteChain(6)
	got, cut := fitMessage(msg)
	if !cut {
		t.Error("cut = false")
	}
	var texts []string
	for m := &got; m != nil; m = m.ReplyTo {
		texts = append(texts, m.Text)
	}
	want := []string{"level 0", "level 1", "level 2", "level 3"}
	if !slices.Equal(texts, want) {
		t.Errorf("chain = %q, want %q", texts, want)
	}
	if !reflect.DeepEqual(msg, quoteChain(6)) {
		t.Error("the input chain was changed")
	}
}

func TestFitMessageCutsAtRuneBoundaries(t *testing.T) {
	// The offsets move the bound to every position inside a four-byte rune.
	for offset := range utf8.UTFMax {
		long := strings.Repeat("a", offset) + strings.Repeat("😀", 18<<10)
		msg := withQuote(state.Message{Text: long, Image: long})
		msg.Text, msg.Image = long, long

		got, cut := fitMessage(msg)
		if !cut {
			t.Fatalf("offset %d: cut = false", offset)
		}
		for name, text := range map[string]string{
			"text": got.Text, "image": got.Image,
			"quoted text": got.ReplyTo.Text, "quoted image": got.ReplyTo.Image,
		} {
			if !strings.HasPrefix(long, text) || !utf8.ValidString(text) {
				t.Errorf("offset %d: %s is not a valid prefix", offset, name)
			}
			if len(text) > 64<<10 || len(text) < 64<<10-3 {
				t.Errorf("offset %d: %s has %d bytes", offset, name, len(text))
			}
		}
		if msg.ReplyTo.Text != long {
			t.Fatalf("offset %d: the quoted message was changed", offset)
		}
	}
}

func TestFitText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
		cut  bool
	}{
		{"empty", "", 4, "", false},
		{"at the bound", "abcd", 4, "abcd", false},
		{"over the bound", "abcde", 4, "abcd", true},
		{"inside a rune", "ab€", 4, "ab", true},
		{"nothing fits", "😀", 3, "", true},
		// Invalid bytes are kept (repairUTF8 replaces them) but counted at
		// their repaired size: one U+FFFD per run.
		{"invalid within the bound", "a" + invalidByte, 4, "a" + invalidByte, false},
		{"invalid run counts once", "a" + invalidByte + invalidByte, 4, "a" + invalidByte + invalidByte, false},
		{"repair would overflow", "ab" + invalidByte, 4, "ab", true},
		{"continuation bytes only", "\x80\x80\x80\x80\x80\x80", 4, "\x80\x80\x80\x80\x80\x80", false},
	}
	for _, tc := range cases {
		got, cut := fitText(tc.in, tc.max)
		if got != tc.want || cut != tc.cut {
			t.Errorf("%s: fitText(%q, %d) = %q, %t; want %q, %t", tc.name, tc.in, tc.max, got, cut, tc.want, tc.cut)
		}
	}
}

func TestFitURLs(t *testing.T) {
	var urls []string
	for i := range 70 {
		urls = append(urls, fmt.Sprintf("https://example.com/%d", i))
	}
	long := "https://example.com/" + strings.Repeat("a", 5000-20)
	// Among the newest: it is dropped before the count is applied.
	urls[60] = long
	original := slices.Clone(urls)

	got := fitURLs(urls)
	want := slices.Concat(original[5:60], original[61:])
	if !slices.Equal(got, want) {
		t.Errorf("got %d URLs, want the %d newest short ones", len(got), len(want))
	}
	if !slices.Equal(urls, original) {
		t.Error("the input was changed")
	}

	atBound := strings.Repeat("a", maxURLBytes)
	grows := strings.Repeat("a", maxURLBytes-1) + invalidByte
	if got := fitURLs([]string{atBound, grows}); !slices.Equal(got, []string{atBound}) {
		t.Errorf("got %d URLs, want only the one at the bound", len(got))
	}
	if got := fitURLs(nil); len(got) != 0 {
		t.Errorf("fitURLs(nil) = %q", got)
	}

	// As the engine does: empty URLs go, a repeated one counts once, at its
	// last occurrence.
	if got := fitURLs([]string{"a", "", "b", "a", ""}); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("fitURLs = %q, want [b a]", got)
	}
	// So neither takes the place of an older URL among the newest.
	distinct := want[:maxURLs]
	repeated := slices.Clone(distinct)
	for range 10 {
		repeated = append(repeated, distinct[maxURLs-1], "")
	}
	if got := fitURLs(repeated); !slices.Equal(got, distinct) {
		t.Errorf("got %d URLs, want all %d distinct ones", len(got), maxURLs)
	}
}

func TestRepairUTF8ReturnsValidMessagesAsIs(t *testing.T) {
	req := &historydv1.SearchRequest{Query: &historydv1.SearchQuery{Keywords: []string{"fine"}}}
	if got := repairUTF8(req); got != proto.Message(req) {
		t.Error("a valid message was copied")
	}
}

func TestRepairUTF8DoesNotTouchTheCaller(t *testing.T) {
	bad := "key" + invalidByte
	keywords := []string{"fine", bad}
	req := &historydv1.SearchRequest{
		Scope: &historydv1.Scope{ChatId: 1},
		Query: toProtoSearchQuery(state.HistorySearchQuery{Keywords: keywords}),
	}

	got, ok := repairUTF8(req).(*historydv1.SearchRequest)
	if !ok || got == req {
		t.Fatalf("want a repaired copy, got %v", got)
	}
	if err := validateSearch(got); err != nil {
		t.Fatalf("validateSearch: %v", err)
	}
	if want := []string{"fine", "key�"}; !slices.Equal(got.GetQuery().GetKeywords(), want) {
		t.Errorf("keywords = %q, want %q", got.GetQuery().GetKeywords(), want)
	}
	if keywords[1] != bad || req.GetQuery().GetKeywords()[1] != bad {
		t.Error("the caller's slice was changed")
	}
}

func TestRepairUTF8RepairsMapKeysAndValues(t *testing.T) {
	res := &historydv1.ImageGetManyResponse{Descriptions: map[string]string{
		"k" + invalidByte: "v" + invalidByte,
		"plain":           "kept",
	}}

	got, ok := repairUTF8(res).(*historydv1.ImageGetManyResponse)
	if !ok {
		t.Fatal("repairUTF8 changed the message type")
	}
	want := map[string]string{"k�": "v�", "plain": "kept"}
	if !reflect.DeepEqual(got.GetDescriptions(), want) {
		t.Errorf("descriptions = %q, want %q", got.GetDescriptions(), want)
	}
}
