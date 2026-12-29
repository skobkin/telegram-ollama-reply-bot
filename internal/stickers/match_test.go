package stickers

import "testing"

func matchCatalog(t *testing.T) *Index {
	t.Helper()

	e := func(unique, id, desc, emoji string, pos int, tags ...string) Entry {
		x := annotated(unique, id, desc, tags...)
		x.Emoji, x.Position = emoji, pos

		return x
	}

	return BuildIndex(stateFrom(t,
		e("u1", "kitsu_happy", "Happy fox waving hello", "🦊", 1, "happy", "thank you"),
		e("u2", "kitsu_sad", "Sad fox crying", "😢", 2, "sad"),
		e("u3", "kitsu_love", "Fox hugging a heart", "❤️", 3, "love", "well-done"),
		e("u4", "kitsu_sleep", "Sleepy fox", "😴", 4, "sleep"),
		e("u5", "kitsu_nap", "Fox taking a nap", "😴", 5, "nap"),
		e("u6", "kitsu_shock", "Shocked fox", "‼️", 6, "shock"),
		e("u7", "kitsu_one", "Fox showing a finger", "1️⃣", 7, "first"),
	))
}

func TestMatch(t *testing.T) {
	idx := matchCatalog(t)

	cases := []struct {
		query      string
		kind       MatchKind
		id         string
		candidates string
	}{
		{query: "kitsu_sad", kind: MatchExactID, id: "kitsu_sad"},
		{query: " KITSU_Sad ", kind: MatchExactID, id: "kitsu_sad"},
		{query: "crying", kind: MatchClear, id: "kitsu_sad"},
		{query: "happy fox", kind: MatchClear, id: "kitsu_happy"},
		{query: "thank you", kind: MatchClear, id: "kitsu_happy"},
		{query: "well done", kind: MatchClear, id: "kitsu_love"},
		{query: "happy!", kind: MatchClear, id: "kitsu_happy"},
		{query: "happy ...", kind: MatchClear, id: "kitsu_happy"},
		{query: "😢", kind: MatchClear, id: "kitsu_sad"},
		{query: "😢!", kind: MatchClear, id: "kitsu_sad"},
		{query: "❤", kind: MatchClear, id: "kitsu_love"},
		{query: "‼️", kind: MatchClear, id: "kitsu_shock"},
		{query: "1️⃣", kind: MatchClear, id: "kitsu_one"},
		{query: "sad 😢", kind: MatchClear, id: "kitsu_sad"},
		// Ties and partial matches only offer candidates.
		{query: "😴", kind: MatchChoice, candidates: "kitsu_sleep,kitsu_nap"},
		{query: "fox", kind: MatchChoice, candidates: "kitsu_happy,kitsu_sad,kitsu_love,kitsu_sleep,kitsu_nap"},
		{query: "a very sad fox please", kind: MatchChoice},
		{query: "crying dragon", kind: MatchChoice, candidates: "kitsu_sad"},
		{query: "sad 🦊", kind: MatchChoice},
		{query: "crying😴", kind: MatchChoice, candidates: "kitsu_sad"},
		{query: "crying 🔥", kind: MatchChoice, candidates: "kitsu_sad"},
		// An invented id never sends by ranking.
		{query: "kitsu_crying", kind: MatchChoice},
		{query: "dragon_crying", kind: MatchChoice, candidates: "kitsu_sad"},
		{query: "dragon", kind: MatchNone},
		{query: "", kind: MatchNone},
		{query: "  ", kind: MatchNone},
		{query: "...", kind: MatchNone},
		{query: "?!", kind: MatchNone},
		{query: "🔥", kind: MatchNone},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			got := idx.Match(tc.query, 5)
			if got.Kind != tc.kind || got.Entry.SemanticID != tc.id {
				t.Fatalf("got %s %q (candidates %s), want %s %q", got.Kind, got.Entry.SemanticID, ids(got.Candidates), tc.kind, tc.id)
			}
			if tc.candidates != "" && ids(got.Candidates) != tc.candidates {
				t.Fatalf("candidates %q, want %q", ids(got.Candidates), tc.candidates)
			}
			if (got.Kind == MatchChoice) != (len(got.Candidates) > 0) || len(got.Candidates) > 5 {
				t.Fatalf("candidates come with a choice only, at most 5: %s %s", got.Kind, ids(got.Candidates))
			}
		})
	}

	if got := (*Index)(nil).Match("happy", 5); got.Kind != MatchNone {
		t.Fatalf("a nil index matches nothing: %+v", got)
	}
}

func TestSearchFindsWordsOfMultiWordTags(t *testing.T) {
	idx := matchCatalog(t)

	if hits, _ := idx.Search("thank", nil, 10); ids(hits) != "kitsu_happy" {
		t.Fatalf("a word of a multi-word tag must be searchable, got %q", ids(hits))
	}
	// The hard filter keeps matching whole tags only.
	if hits, _ := idx.Search("", []string{"thank"}, 10); len(hits) != 0 {
		t.Fatalf("the tag filter must not match single words, got %q", ids(hits))
	}
	if hits, _ := idx.Search("", []string{"thank you"}, 10); ids(hits) != "kitsu_happy" {
		t.Fatalf("the tag filter matches the whole tag, got %q", ids(hits))
	}
}
