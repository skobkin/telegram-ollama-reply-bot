package historyd

import (
	"errors"
	"strings"
	"testing"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

const badUTF8 = "ok\xffSECRET-TEXT"

type validateCase struct {
	name   string
	err    error
	reject bool
}

func checkValidateCases(t *testing.T, cases []validateCase) {
	t.Helper()
	for _, tc := range cases {
		switch {
		case tc.reject && !errors.Is(tc.err, state.ErrInvalid):
			t.Errorf("%s: err = %v, want ErrInvalid", tc.name, tc.err)
		case !tc.reject && tc.err != nil:
			t.Errorf("%s: err = %v, want accepted", tc.name, tc.err)
		case tc.err != nil && strings.Contains(tc.err.Error(), "SECRET-TEXT"):
			t.Errorf("%s: error text carries request content: %q", tc.name, tc.err)
		}
	}
}

func scope(chatID int64) *historydv1.Scope { return &historydv1.Scope{ChatId: chatID, TopicId: 3} }

// replyChain returns a message with depth nested ReplyTo levels.
func replyChain(depth int) *historydv1.Message {
	m := &historydv1.Message{Text: "top"}
	cur := m
	for range depth {
		cur.ReplyTo = &historydv1.Message{Text: "quoted"}
		cur = cur.ReplyTo
	}

	return m
}

func TestValidateScope(t *testing.T) {
	checkValidateCases(t, []validateCase{
		{"private chat", validateScoped(&historydv1.OverviewRequest{Scope: scope(42)}), false},
		{"negative group chat", validateScoped(&historydv1.ReadTailRequest{Scope: scope(-1001234567890)}), false},
		{"missing scope", validateScoped(&historydv1.ReadRangeRequest{}), true},
		{"zero chat", validateScoped(&historydv1.ResetRequest{Scope: scope(0)}), true},
		{"nil request", validateScoped((*historydv1.SearchURLsRequest)(nil)), true},
		// Limits, IDs and cursors are the engine's job: they pass through.
		{"negative limit", validateScoped(&historydv1.ReadRangeRequest{Scope: scope(1), Limit: -1, AfterSeq: -5}), false},
		{"many and bogus ids", validateScoped(&historydv1.GetMessagesRequest{Scope: scope(1), Ids: make([]int64, 500)}), false},
		{"huge window", validateScoped(&historydv1.GetMessageWindowRequest{Scope: scope(1), Before: 1 << 40, After: -1}), false},
		{"list replies", validateScoped(&historydv1.ListRepliesRequest{Scope: scope(1), Limit: -1, ExcludeIds: []int64{0, -1}}), false},
		{"scan backward", validateScoped(&historydv1.ScanBackwardRequest{Scope: scope(1), BeforeSeq: -1, Limit: 1 << 40}), false},
		{"reset chat", validateResetChat(&historydv1.ResetChatRequest{ChatId: -100}), false},
		{"reset chat zero", validateResetChat(&historydv1.ResetChatRequest{}), true},
	})
}

func TestScopeFromProtoRejectsMissingChat(t *testing.T) {
	for _, s := range []*historydv1.Scope{nil, {}, {TopicId: 5}} {
		if _, err := scopeFromProto(s); !errors.Is(err, state.ErrInvalid) {
			t.Fatalf("scopeFromProto(%v) err = %v, want ErrInvalid", s, err)
		}
	}
}

func TestValidateAppendMessage(t *testing.T) {
	big := strings.Repeat("a", maxMessageTextBytes)
	withText := func(text string) *historydv1.AppendMessageRequest {
		return &historydv1.AppendMessageRequest{Scope: scope(-42), Message: &historydv1.Message{Text: text}}
	}
	nestedText := func(text string) *historydv1.AppendMessageRequest {
		m := replyChain(2)
		m.ReplyTo.ReplyTo.Text = text

		return &historydv1.AppendMessageRequest{Scope: scope(1), Message: m}
	}
	withImage := func(desc string) *historydv1.AppendMessageRequest {
		return &historydv1.AppendMessageRequest{Scope: scope(1), Message: &historydv1.Message{HasImage: true, Image: desc}}
	}
	checkValidateCases(t, []validateCase{
		{"plain", validateAppendMessage(withText("hi")), false},
		{"missing scope", validateAppendMessage(&historydv1.AppendMessageRequest{Message: &historydv1.Message{}}), true},
		{"zero chat", validateAppendMessage(&historydv1.AppendMessageRequest{Scope: scope(0), Message: &historydv1.Message{}}), true},
		{"missing message is the zero message", validateAppendMessage(&historydv1.AppendMessageRequest{Scope: scope(1)}), false},
		{"text at bound", validateAppendMessage(withText(big)), false},
		{"text over bound", validateAppendMessage(withText(big + "a")), true},
		{"nested text at bound", validateAppendMessage(nestedText(big)), false},
		{"nested text over bound", validateAppendMessage(nestedText(big + "a")), true},
		{"image description at bound", validateAppendMessage(withImage(big)), false},
		{"image description over bound", validateAppendMessage(withImage(big + "a")), true},
		{"reply depth at bound", validateAppendMessage(&historydv1.AppendMessageRequest{Scope: scope(1), Message: replyChain(maxReplyDepth)}), false},
		{"reply depth over bound", validateAppendMessage(&historydv1.AppendMessageRequest{Scope: scope(1), Message: replyChain(maxReplyDepth + 1)}), true},
	})
}

func TestValidateRejectsInvalidUTF8(t *testing.T) {
	msgWith := func(set func(*historydv1.Message)) *historydv1.AppendMessageRequest {
		m := replyChain(1)
		set(m)

		return &historydv1.AppendMessageRequest{Scope: scope(1), Message: m}
	}
	checkValidateCases(t, []validateCase{
		{"text", validateAppendMessage(msgWith(func(m *historydv1.Message) { m.Text = badUTF8 })), true},
		{"name", validateAppendMessage(msgWith(func(m *historydv1.Message) { m.Name = badUTF8 })), true},
		{"username", validateAppendMessage(msgWith(func(m *historydv1.Message) { m.Username = badUTF8 })), true},
		{"image", validateAppendMessage(msgWith(func(m *historydv1.Message) { m.Image = badUTF8 })), true},
		{"nested text", validateAppendMessage(msgWith(func(m *historydv1.Message) { m.ReplyTo.Text = badUTF8 })), true},
		{"image meta", validateAppendMessage(msgWith(func(m *historydv1.Message) {
			m.ImageMeta = &historydv1.ImageMeta{FileUniqueId: badUTF8}
		})), true},
		{"attachment", validateAppendMessage(msgWith(func(m *historydv1.Message) {
			m.Attachment = &historydv1.Attachment{Kind: "sticker", Label: badUTF8}
		})), true},
		{"reaction emoji", validateAppendMessage(msgWith(func(m *historydv1.Message) {
			m.Reactions = []*historydv1.Reaction{{Emoji: badUTF8}}
		})), true},
		{"valid multibyte", validateAppendMessage(msgWith(func(m *historydv1.Message) { m.Text = "привет 😀" })), false},
		{"search keyword", validateSearch(&historydv1.SearchRequest{Scope: scope(1), Query: &historydv1.SearchQuery{Keywords: []string{badUTF8}}}), true},
		{"search match mode", validateSearch(&historydv1.SearchRequest{Scope: scope(1), Query: &historydv1.SearchQuery{MatchMode: badUTF8}}), true},
		{"summary", validateSetEarlierSummary(&historydv1.SetEarlierSummaryRequest{Scope: scope(1), Commit: &historydv1.SummaryCommit{Text: badUTF8}}), true},
		{"user reaction", validateSetMessageReactions(&historydv1.SetMessageReactionsRequest{ChatId: 1, Reactions: []*historydv1.Reaction{{Name: badUTF8}}}), true},
		{"bot reaction", validateSetBotReaction(&historydv1.SetBotReactionRequest{Scope: scope(1), Reaction: &historydv1.Reaction{Emoji: badUTF8}}), true},
		{"url", validateRememberSearchURLs(&historydv1.RememberSearchURLsRequest{Scope: scope(1), Urls: []string{badUTF8}}), true},
		{"image get", validateImageGet(&historydv1.ImageGetRequest{Meta: &historydv1.ImageMeta{FileId: badUTF8}}), true},
		{"image get many", validateImageGetMany(&historydv1.ImageGetManyRequest{Metas: []*historydv1.ImageMeta{{FileUniqueId: badUTF8}}}), true},
		{"image set meta", validateImageSet(&historydv1.ImageSetRequest{Meta: &historydv1.ImageMeta{FileId: badUTF8}}), true},
		{"image set description", validateImageSet(&historydv1.ImageSetRequest{Meta: &historydv1.ImageMeta{FileId: "f"}, Description: badUTF8}), true},
	})
}

func TestValidateSearch(t *testing.T) {
	kw := strings.Repeat("k", maxKeywordBytes)
	search := func(q *historydv1.SearchQuery) *historydv1.SearchRequest {
		return &historydv1.SearchRequest{Scope: scope(-7), Query: q}
	}
	checkValidateCases(t, []validateCase{
		{"keyword at bound", validateSearch(search(&historydv1.SearchQuery{Keywords: []string{kw}})), false},
		{"keyword over bound", validateSearch(search(&historydv1.SearchQuery{Keywords: []string{"a", kw + "k"}})), true},
		// Empty keywords, unknown modes and odd limits are the engine's job.
		{"empty keywords", validateSearch(search(&historydv1.SearchQuery{Keywords: []string{"", ""}, Limit: -1})), false},
		{"no query", validateSearch(search(nil)), false},
		{"many keywords", validateSearch(search(&historydv1.SearchQuery{Keywords: make([]string, 500), MatchMode: "bogus", Limit: 1 << 40})), false},
		{"missing scope", validateSearch(&historydv1.SearchRequest{}), true},
	})
}

func TestValidateSetEarlierSummary(t *testing.T) {
	big := strings.Repeat("s", maxSummaryBytes)
	commit := func(text string) *historydv1.SetEarlierSummaryRequest {
		return &historydv1.SetEarlierSummaryRequest{Scope: scope(-1), Commit: &historydv1.SummaryCommit{Text: text, FromSeq: 1, ThroughSeq: 2}}
	}
	checkValidateCases(t, []validateCase{
		{"summary at bound", validateSetEarlierSummary(commit(big)), false},
		{"summary over bound", validateSetEarlierSummary(commit(big + "s")), true},
		// An empty text or bad sequence range is ErrInvalid from the engine.
		{"empty summary passes to the engine", validateSetEarlierSummary(commit("")), false},
		{"no commit", validateSetEarlierSummary(&historydv1.SetEarlierSummaryRequest{Scope: scope(1)}), false},
		{"missing scope", validateSetEarlierSummary(&historydv1.SetEarlierSummaryRequest{Commit: &historydv1.SummaryCommit{Text: "x"}}), true},
	})
}

func TestValidateReactions(t *testing.T) {
	checkValidateCases(t, []validateCase{
		{"group chat", validateSetMessageReactions(&historydv1.SetMessageReactionsRequest{ChatId: -100, MessageId: -1, UpdateSeq: -1}), false},
		{"zero chat", validateSetMessageReactions(&historydv1.SetMessageReactionsRequest{MessageId: 1}), true},
		{"bot reaction", validateSetBotReaction(&historydv1.SetBotReactionRequest{Scope: scope(-100), Reaction: &historydv1.Reaction{Emoji: "👍"}}), false},
		{"bot reaction without reaction", validateSetBotReaction(&historydv1.SetBotReactionRequest{Scope: scope(1)}), false},
		{"bot reaction missing scope", validateSetBotReaction(&historydv1.SetBotReactionRequest{}), true},
	})
}

func TestValidateRememberSearchURLs(t *testing.T) {
	longURL := "https://example.com/" + strings.Repeat("p", maxURLBytes-len("https://example.com/"))
	urls := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "https://example.com/"
		}

		return out
	}
	req := func(u []string) *historydv1.RememberSearchURLsRequest {
		return &historydv1.RememberSearchURLsRequest{Scope: scope(-5), Urls: u}
	}
	checkValidateCases(t, []validateCase{
		{"url at bound", validateRememberSearchURLs(req([]string{longURL})), false},
		{"url over bound", validateRememberSearchURLs(req([]string{longURL + "p"})), true},
		{"count at bound", validateRememberSearchURLs(req(urls(maxURLs))), false},
		{"count over bound", validateRememberSearchURLs(req(urls(maxURLs + 1))), true},
		{"empty list", validateRememberSearchURLs(req(nil)), false},
		{"missing scope", validateRememberSearchURLs(&historydv1.RememberSearchURLsRequest{}), true},
	})
}

func TestValidateImages(t *testing.T) {
	big := strings.Repeat("d", maxImageDescriptionBytes)
	meta := &historydv1.ImageMeta{FileId: "f", FileUniqueId: "u"}
	checkValidateCases(t, []validateCase{
		{"get", validateImageGet(&historydv1.ImageGetRequest{Meta: meta}), false},
		{"get without meta is a miss", validateImageGet(&historydv1.ImageGetRequest{}), false},
		{"get many", validateImageGetMany(&historydv1.ImageGetManyRequest{Metas: []*historydv1.ImageMeta{meta, {}}}), false},
		{"set at bound", validateImageSet(&historydv1.ImageSetRequest{Meta: meta, Description: big}), false},
		{"set over bound", validateImageSet(&historydv1.ImageSetRequest{Meta: meta, Description: big + "d"}), true},
	})
}
