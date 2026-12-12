package adminui

import (
	"testing"

	tg "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"

	core "telegram-ollama-reply-bot/internal/adminui"
)

// armStringInput opens the menu and arms the language prompt, returning the
// prompt's message ID.
func armStringInput(t *testing.T, h *harness) int {
	t.Helper()

	h.open(t)
	h.tap(t, core.VerbGlobalSet)
	h.tap(t, core.VerbField, "lg")
	h.tap(t, core.VerbString, "lg")

	pending := h.manager.Session(testAdmin).Pending
	if pending == nil || pending.PromptMsgID == 0 {
		t.Fatalf("pending input must be armed and correlated")
	}

	return pending.PromptMsgID
}

// IsAdminInput answers exactly what the input route does with the message:
// true when the route consumes it (pending prompt matched, marker, or fail
// closed), false when it resumes the chain or the route does not match at all.
// Each case is classified first and then delivered, so the two answers are
// compared on the same state.
func TestIsAdminInputMatchesInputRoute(t *testing.T) {
	t.Parallel()

	withReply := func(update tg.Update, mutate func(*tg.Message)) tg.Update {
		mutate(update.Message)

		return update
	}

	cases := []struct {
		name   string
		armed  bool
		update func(promptID int) tg.Update
		want   bool
	}{
		{
			name:  "reply matching the pending prompt",
			armed: true,
			update: func(promptID int) tg.Update {
				return replyToBotUpdate("Русский", botPromptMessage(promptID, "edited away"))
			},
			want: true,
		},
		{
			name: "marker reply without a session",
			update: func(int) tg.Update {
				return replyToBotUpdate("Русский", botPromptMessage(70, core.AdminInputMarker+" — Language"))
			},
			want: true,
		},
		{
			name: "unclassifiable reply fails closed",
			update: func(int) tg.Update {
				return replyToBotUpdate("a caption", botPromptMessage(71, ""))
			},
			want: true,
		},
		{
			name: "ordinary text reply",
			update: func(int) tg.Update {
				return replyToBotUpdate("thanks", botPromptMessage(72, "an ordinary answer"))
			},
			want: false,
		},
		{
			name: "reply to a rich answer",
			update: func(int) tg.Update {
				return replyToBotUpdate("thanks", botRichMessage(73))
			},
			want: false,
		},
		{
			name: "group chat",
			update: func(int) tg.Update {
				return withReply(replyToBotUpdate("x", botPromptMessage(74, "")), func(m *tg.Message) {
					m.Chat = tg.Chat{ID: -100, Type: tg.ChatTypeSupergroup}
				})
			},
			want: false,
		},
		{
			name: "not an admin",
			update: func(int) tg.Update {
				return withReply(replyToBotUpdate("x", botPromptMessage(75, "")), func(m *tg.Message) {
					m.From = &tg.User{ID: testAdmin + 1}
				})
			},
			want: false,
		},
		{
			name: "reply to someone else",
			update: func(int) tg.Update {
				return withReply(replyToBotUpdate("x", botPromptMessage(76, "")), func(m *tg.Message) {
					m.ReplyToMessage.From = &tg.User{ID: 12345}
				})
			},
			want: false,
		},
		{
			name: "not a reply",
			update: func(int) tg.Update {
				return privateUpdate(testAdmin, "hello")
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			resumed := false
			h.bh.Handle(func(*th.Context, tg.Update) error {
				resumed = true

				return nil
			})

			promptID := 0
			if tc.armed {
				promptID = armStringInput(t, h)
			}
			update := tc.update(promptID)

			if got := h.adapter.IsAdminInput(*update.Message); got != tc.want {
				t.Fatalf("IsAdminInput = %t, want %t", got, tc.want)
			}

			h.deliver(t, update)
			if consumed := !resumed; consumed != tc.want {
				t.Fatalf("the route consumed the message = %t, IsAdminInput said %t", consumed, tc.want)
			}
		})
	}
}
