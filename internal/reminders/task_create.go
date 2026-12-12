package reminders

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/state"
)

const (
	// MaxTaskTitleRunes bounds the title of a scheduled task. The title is the
	// legacy text column an older binary reads and the name shown in notices
	// and lists, so it stays short.
	MaxTaskTitleRunes = 80
	// MaxTaskPromptRunes bounds the prompt of a scheduled task: the
	// instruction the model runs on every occurrence.
	MaxTaskPromptRunes = 4000
)

// TaskCreateRequest describes a new scheduled task: a title, the prompt to run
// and a schedule given by the same fields as a reminder's. CreateRequest.Text
// is ignored; the title takes its place.
type TaskCreateRequest struct {
	Title    string
	Prompt   string
	Schedule CreateRequest
}

// AddTask stores a scheduled task owned by creatorUserID; zero means the
// requester has no personal identity and cannot own one. maxActive caps the
// tasks of the chat that count toward the limit (see CountActiveTasks); a new
// task over it is rejected with a ValidationError whose message is safe to show
// the model.
//
// A task keeps its title in the legacy text column (D20c) and its prompt in its
// own column; the store keeps its is_active mirror at 0, so an older binary
// never posts the prompt.
func (s *Service) AddTask(ctx context.Context, scope state.ConversationScope, creatorUserID int64, req TaskCreateRequest, maxActive int) (Reminder, error) {
	if creatorUserID == 0 {
		return Reminder{}, ErrReminderNoIdentity
	}

	title := cleanTaskTitle(req.Title)
	prompt := strings.TrimSpace(req.Prompt)
	switch {
	case title == "":
		return Reminder{}, &ValidationError{Message: "title is required", Hint: "Provide a short non-empty title."}
	case utf8.RuneCountInString(title) > MaxTaskTitleRunes:
		return Reminder{}, &ValidationError{
			Message: fmt.Sprintf("title is too long: use at most %d characters.", MaxTaskTitleRunes),
			Hint:    "Shorten the title and try again.",
		}
	case prompt == "":
		return Reminder{}, &ValidationError{Message: "prompt is required", Hint: "Provide a self-contained, non-empty prompt."}
	case utf8.RuneCountInString(prompt) > MaxTaskPromptRunes:
		return Reminder{}, &ValidationError{
			Message: fmt.Sprintf("prompt is too long: use at most %d characters.", MaxTaskPromptRunes),
			Hint:    "Shorten the prompt and try again.",
		}
	}

	schedule := req.Schedule
	schedule.Text = title
	task, err := s.buildReminder(scope, creatorUserID, schedule)
	if err != nil {
		return Reminder{}, err
	}
	task.Kind = KindTask
	task.Title = title
	task.Prompt = prompt

	// The count and the insert share the write lock, so two concurrent calls
	// cannot both take the last slot.
	if err := s.lockWrite(ctx); err != nil {
		return Reminder{}, err
	}
	defer s.unlockWrite()

	active, err := s.CountActiveTasks(ctx, scope.ChatID)
	if err != nil {
		return Reminder{}, err
	}
	if active >= maxActive {
		return Reminder{}, &ValidationError{
			Message: fmt.Sprintf("this chat already has %d scheduled task(s), the most it may have.", active),
			Hint:    "Do not retry: tell the user the chat's task limit is reached. Add another only after a task is removed (remove_schedule_item; list_chat_schedule shows them).",
			Final:   true,
		}
	}

	if err := s.store.CreateReminder(ctx, task); err != nil {
		return Reminder{}, err
	}

	s.mu.Lock()
	s.reminders[task.ID] = task
	s.mu.Unlock()
	s.signalWake()

	return task, nil
}

// cleanTaskTitle makes a title safe for one line of a chat notice: every run of
// whitespace (newlines and tabs included) becomes one space, other control
// characters and Unicode format characters (category Cf: bidi overrides and
// isolates, zero-width characters) are dropped, and the ends are trimmed. A
// title made only of such characters comes out empty.
func cleanTaskTitle(title string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		default:
			return r
		}
	}, title)

	return strings.Join(strings.Fields(cleaned), " ")
}
