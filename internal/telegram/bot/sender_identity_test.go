package bot

import (
	"context"
	"io"
	"log/slog"
	"testing"

	tg "github.com/mymmrac/telego"
)

func TestMentionOfMeIgnoresUsernameCase(t *testing.T) {
	t.Parallel()

	b := &Bot{me: botInfo{ID: 999, Username: "TestBot"}}
	message := tg.Message{
		Text:     "@testbot hi",
		Entities: []tg.MessageEntity{{Type: tg.EntityTypeMention, Offset: 0, Length: 8}},
	}

	if !b.isMentionOfMe(message) {
		t.Fatal("a mention in another letter case must count")
	}
}

// Anonymous group admins and channel senders arrive under shared placeholder
// users, so their messages must not carry a personal identity.
func TestMessageDataMarksSharedSenders(t *testing.T) {
	t.Parallel()

	b := &Bot{ctx: context.Background(), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	tests := []struct {
		name    string
		message tg.Message
		want    bool
	}{
		{name: "ordinary user", message: tg.Message{From: &tg.User{ID: 7}}},
		{name: "anonymous group admin", message: tg.Message{From: &tg.User{ID: 1087968824, IsBot: true}}, want: true},
		{name: "channel placeholder", message: tg.Message{From: &tg.User{ID: 136817688, IsBot: true}}, want: true},
		{name: "sent on behalf of a chat", message: tg.Message{From: &tg.User{ID: 777000}, SenderChat: &tg.Chat{ID: -100}}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := b.tgUserMessageToMessageData(t.Context(), tc.message, true).SharedSender; got != tc.want {
				t.Fatalf("SharedSender = %v, want %v", got, tc.want)
			}
		})
	}
}
