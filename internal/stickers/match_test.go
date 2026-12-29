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
		{query: "sad crying", kind: MatchClear, id: "kitsu_sad"},
		{query: "fox crying", kind: MatchClear, id: "kitsu_sad"},
		// One word found only in a description is not enough.
		{query: "crying", kind: MatchChoice, candidates: "kitsu_sad"},
		{query: "crying crying", kind: MatchChoice, candidates: "kitsu_sad"},
		{query: "sad😢", kind: MatchClear, id: "kitsu_sad"},
		// A part of a multi-word tag is no evidence.
		{query: "thank", kind: MatchChoice, candidates: "kitsu_happy"},
		// Ids with the punctuation models wrap them in, or an emoji after.
		{query: "`kitsu_sad`", kind: MatchExactID, id: "kitsu_sad"},
		{query: `"Kitsu_sad".`, kind: MatchExactID, id: "kitsu_sad"},
		{query: "«kitsu_sad»", kind: MatchExactID, id: "kitsu_sad"},
		{query: "kitsu_sad 😢", kind: MatchExactID, id: "kitsu_sad"},
		{query: "`kitsu_sad` 🔥", kind: MatchExactID, id: "kitsu_sad"},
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
		{query: "crying😴", kind: MatchChoice, candidates: "kitsu_sleep,kitsu_nap,kitsu_sad"},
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

func TestMatchNeedsTheWholeTagOrMoreThanOneDescriptionWord(t *testing.T) {
	e := func(unique, id, desc string, pos int, tags ...string) Entry {
		x := annotated(unique, id, desc, tags...)
		x.Position = pos

		return x
	}
	idx := BuildIndex(stateFrom(t,
		e("u1", "tag_love", "Кот отворачивается", 1, "не люблю"),
		e("u2", "tag_work", "Кот лежит на диване", 2, "не хочу работать"),
		e("u3", "cake", "A cake with candles", 3, "happy birthday"),
		e("u4", "jump", "Happy fox jumping", 4),
		e("u5", "dislike", "Пёс говорит, что не одобряет это", 5),
	))

	cases := []struct {
		query string
		kind  MatchKind
		id    string
	}{
		// Only Search finds these: offered, never sent.
		{query: "люблю", kind: MatchChoice},
		{query: "работать", kind: MatchChoice},
		{query: "хочу работать", kind: MatchChoice},
		{query: "не люблю", kind: MatchClear, id: "tag_love"},
		{query: "Я не люблю", kind: MatchChoice},
		{query: "не хочу работать", kind: MatchClear, id: "tag_work"},
		{query: "работать не хочу", kind: MatchClear, id: "tag_work"},
		{query: "birthday", kind: MatchChoice},
		{query: "nothing", kind: MatchNone},
		{query: "happy birthday", kind: MatchClear, id: "cake"},
		{query: "happy", kind: MatchChoice},
		{query: "happy fox", kind: MatchClear, id: "jump"},
		{query: "одобряет", kind: MatchChoice},
		{query: "не одобряет", kind: MatchClear, id: "dislike"},
	}
	for _, tc := range cases {
		got := idx.Match(tc.query, 5)
		if got.Kind != tc.kind || got.Entry.SemanticID != tc.id {
			t.Errorf("%q: got %s %q (candidates %s), want %s %q", tc.query, got.Kind, got.Entry.SemanticID, ids(got.Candidates), tc.kind, tc.id)
		}
	}
	// Browsing still finds the fragment.
	if hits, _ := idx.Search("люблю", nil, 10); ids(hits) != "tag_love" {
		t.Errorf("Search keeps the fragment score, got %q", ids(hits))
	}
}

func TestMatchEmojiForms(t *testing.T) {
	entries := []struct{ id, emoji string }{
		{"shrug", "🤷\u200d♀️"},
		{"thumb", "👍"},
		{"laugh", "😂"},
		{"family", "👨\u200d👩\u200d👧"},
		{"flag_ru", "🇷🇺"},
		{"flag_ss", "🇸🇸"},
		{"info", "ℹ️"},
		{"metro", "Ⓜ️"},
	}
	all := make([]Entry, len(entries))
	for i, entry := range entries {
		all[i] = annotated(entry.id, entry.id, "Picture "+entry.id, entry.id)
		all[i].Emoji, all[i].Position = entry.emoji, i+1
	}
	idx := BuildIndex(stateFrom(t, all...))

	for query, id := range map[string]string{
		"🤷":               "shrug",
		"🤷\u200d♂️":       "shrug",
		"🤷🏽\u200d♀️":      "shrug",
		"👍🏿":              "thumb",
		"😂😂😂":             "laugh",
		"laugh😂":          "laugh",
		"😂 laugh":         "laugh",
		"ℹ️":              "info",
		"ℹ":               "info",
		"Ⓜ️":              "metro",
		"👨\u200d👩\u200d👧": "family",
		"🇷🇺":              "flag_ru",
		"🇸🇸🇸🇸":            "flag_ss",
	} {
		if got := idx.Match(query, 5); got.Kind != MatchClear || got.Entry.SemanticID != id {
			t.Errorf("%q: got %s %q (candidates %s), want %q", query, got.Kind, got.Entry.SemanticID, ids(got.Candidates), id)
		}
	}
	// Other sequences and flags stay distinct.
	// Different emoji glued together count like separated ones.
	for _, query := range []string{"😂👍", "😂 👍"} {
		if got := idx.Match(query, 5); got.Kind != MatchChoice || ids(got.Candidates) != "thumb,laugh" {
			t.Errorf("%q: got %s %q", query, got.Kind, ids(got.Candidates))
		}
	}
	for _, query := range []string{"👨👩👧", "👨\u200d👩\u200d👦", "🇺🇷", "🇸", "😂👍", "cry😂"} {
		if got := idx.Match(query, 5); got.Kind == MatchClear || got.Kind == MatchExactID {
			t.Errorf("%q must not send, got %q", query, got.Entry.SemanticID)
		}
	}
}

func TestMatchSendsByEmojiDespiteANegatedDescription(t *testing.T) {
	entry := annotated("u1", "fox_dunno", "Fox shrugging, doesn't know")
	entry.Emoji = "🤷"
	idx := BuildIndex(stateFrom(t, entry))
	if got := idx.Match("🤷", 5); got.Kind != MatchClear {
		t.Errorf("got %s, want %s", got.Kind, MatchClear)
	}
}

func TestMatchNeverSendsAnUnaskedNegation(t *testing.T) {
	cases := []struct {
		id, desc string
		tags     []string
		query    string
		kind     MatchKind
	}{
		{id: "fox_not_happy", desc: "Fox", query: "happy", kind: MatchChoice},
		{id: "fox_not_happy", desc: "Fox", query: "not happy", kind: MatchClear},
		{id: "fox_not_happy", desc: "Fox", query: "fox_not_happy", kind: MatchExactID},
		{id: "fox_not_ok", desc: "Fox", query: "ok", kind: MatchChoice},
		{id: "fox_work", desc: "Кот: не хочу работать", query: "хочу работать", kind: MatchChoice},
		{id: "fox_work", desc: "Кот: не хочу работать", query: "не хочу работать", kind: MatchClear},
		{id: "fox_work", desc: "Кот", tags: []string{"не хочу работать"}, query: "хочу работать", kind: MatchChoice},
		{id: "cat_work", desc: "Кот хочу работать", tags: []string{"не хочу работать"}, query: "хочу работать", kind: MatchChoice},
		{id: "fox_work", desc: "Кот", tags: []string{"не хочу работать"}, query: "не хочу работать", kind: MatchClear},
		{id: "fox_care", desc: "Fox doesn't care", query: "fox care", kind: MatchChoice},
		{id: "fox_care", desc: "Fox doesn’t care", query: "doesn't care", kind: MatchClear},
		{id: "fox_care", desc: "Fox doesn't care", query: "doesn't", kind: MatchChoice},
		{id: "fox_care", desc: "Fox never cares", query: "not cares", kind: MatchChoice},
		// A negation of something else does not answer the one in the query.
		{id: "fox_cheer", desc: "Do not worry", tags: []string{"happy"}, query: "not happy", kind: MatchChoice},
		{id: "fox_cheer", desc: "Don't worry, be happy", query: "don't be happy", kind: MatchChoice},
		{id: "fox_cheer", desc: "Do not worry", tags: []string{"happy"}, query: "not worry", kind: MatchClear},
		{id: "fox_no", desc: "Fox shaking its head", query: "no no no", kind: MatchClear},
		// A whole tag is a label: the description does not overrule it.
		{id: "fox_dunno", desc: "Fox shrugging, doesn't know", tags: []string{"shrug", "не знаю"}, query: "shrug", kind: MatchClear},
		{id: "fox_dunno", desc: "Fox shrugging, doesn't know", tags: []string{"shrug", "не знаю"}, query: "не знаю", kind: MatchClear},
		{id: "fox_dunno", desc: "Fox shrugging, doesn't know", tags: []string{"shrug"}, query: "shrug know", kind: MatchChoice},
		// One-letter words are no evidence.
		{id: "fox_letter", desc: "A plan b", query: "a b", kind: MatchChoice},
	}
	for _, tc := range cases {
		idx := BuildIndex(stateFrom(t, annotated("u1", tc.id, tc.desc, tc.tags...)))
		if got := idx.Match(tc.query, 5); got.Kind != tc.kind {
			t.Errorf("%s %q %v, %q: got %s, want %s", tc.id, tc.desc, tc.tags, tc.query, got.Kind, tc.kind)
		}
	}
}
