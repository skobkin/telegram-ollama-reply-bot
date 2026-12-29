package reminders

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
)

type failingSender struct{ err error }

func (s *failingSender) SendMessage(context.Context, *t.SendMessageParams) (*t.Message, error) {
	if s.err != nil {
		return nil, s.err
	}

	return &t.Message{}, nil
}

func refused(code int) error {
	return fmt.Errorf("telego: sendMessage: %w", &telegoapi.Error{ErrorCode: code, Description: "refused"})
}

func TestDeliveryRejectionNotifiesOncePerReminder(test *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"bad request", refused(400), 1},
		{"forbidden", refused(403), 1},
		{"rate limited", refused(429), 0},
		{"server error", refused(502), 0},
		{"transport", errors.New("connection reset"), 0},
	} {
		test.Run(tc.name, func(test *testing.T) {
			svc, _, _, reminder, notified := rejectionFixture(test, &failingSender{err: tc.err})

			for range 3 {
				_ = svc.deliverReminder(context.Background(), reminder)
			}
			if *notified != tc.want {
				test.Fatalf("notified %d times, want %d", *notified, tc.want)
			}
		})
	}
}

// A delivery, an edit or a removal makes the next rejection news again.
func TestDeliveryRejectionNotifiesAgainAfterTheReminderChanged(test *testing.T) {
	ctx := context.Background()
	scope := state.ConversationScope{ChatID: -100}
	text := "new text"

	for name, change := range map[string]func(*Service, *failingSender, Reminder) error{
		"delivered": func(svc *Service, sender *failingSender, reminder Reminder) error {
			sender.err = nil

			return svc.deliverReminder(ctx, reminder)
		},
		"edited": func(svc *Service, _ *failingSender, reminder Reminder) error {
			_, err := svc.UpdateReminder(ctx, scope, 7, reminder.ID, UpdateRequest{Text: &text})

			return err
		},
		"removed": func(svc *Service, _ *failingSender, reminder Reminder) error {
			_, err := svc.RemoveReminder(ctx, scope, 7, reminder.ID)

			return err
		},
		"removed by an admin": func(svc *Service, _ *failingSender, reminder Reminder) error {
			_, err := svc.AdminRemove(ctx, reminder.ID, 7)

			return err
		},
	} {
		test.Run(name, func(test *testing.T) {
			sender := &failingSender{err: refused(403)}
			svc, store, rejected, reminder, notified := rejectionFixture(test, sender)

			_ = svc.deliverReminder(ctx, reminder)
			if err := change(svc, sender, reminder); err != nil {
				test.Fatalf("change: %v", err)
			}
			if _, ok := (*rejected)[reminder.ID]; ok {
				test.Fatal("the rejection was not forgotten")
			}
			sender.err = refused(403)
			store.items[reminder.ID] = reminder
			_ = svc.deliverReminder(ctx, reminder)
			if *notified != 2 {
				test.Fatalf("notified %d times, want 2", *notified)
			}
		})
	}
}

func rejectionFixture(test *testing.T, sender Sender) (*Service, *storeStub, *map[string]struct{}, Reminder, *int) {
	test.Helper()

	store := newStoreStub()
	svc := NewService(store, sender, []int64{7}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC) }
	notified := 0
	svc.AttachDeliveryRejectedNotifier(func() { notified++ })

	reminder := accessTestReminder("rem_gone", -100, Schedule{Type: ScheduleTypeIntervalDays, IntervalValue: 1},
		time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC))
	reminder.CreatorUserID = 7
	store.items[reminder.ID] = reminder

	return svc, store, &svc.rejected, reminder, &notified
}
