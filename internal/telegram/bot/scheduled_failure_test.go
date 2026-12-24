package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

const (
	failedTaskID = "rem_0123456789abcdef"
	// retryAdminID is a bot admin (the harness's BotConfig.AdminIDs holds it)
	// who did not create the task.
	retryAdminID = int64(7)
	// retryStrangerID is neither the creator nor an admin.
	retryStrangerID = int64(5151)
	noticeMessageID = 321
)

var failureTime = time.Date(2026, 12, 14, 8, 0, 5, 123_000_000, time.UTC)

// failedTask is a daily task in the forum topic whose latest run failed.
func failedTask() reminders.Reminder {
	task := scheduledTask()
	task.ID = failedTaskID
	task.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 1, Timezone: "Europe/Berlin", TimeOfDayMinutes: 9 * 60}
	task.NextDueAt = time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	task.LastOutcome = reminders.OutcomeFailed
	task.LastOutcomeAt = failureTime
	task.ConsecutiveFailures = 1
	task.Counters.Failed = 4

	return task
}

func retryData(task reminders.Reminder) string { return scheduledRetryData(task) }

// fakeScheduledTasks stands for the scheduler: it holds the tasks, decides who
// may manage them like the real service, and runs RetryFailed as scripted. A failed
// result is reported to the bot's notifier, as the real scheduler does for
// every failed run.
type fakeScheduledTasks struct {
	mu     sync.Mutex
	tasks  map[string]reminders.Reminder
	auth   *reminders.Service
	notify *Bot

	result reminders.RunResult
	err    error
	// hold blocks RetryFailed until it is closed.
	hold chan struct{}
	// onRun runs when RetryFailed is entered, before it blocks.
	onRun func()

	runs      []string
	actors    []int64
	sources   []audit.Source
	stamps    []string
	running   int
	completed chan struct{}
}

func newFakeScheduledTasks(tasks ...reminders.Reminder) *fakeScheduledTasks {
	f := &fakeScheduledTasks{
		tasks:     map[string]reminders.Reminder{},
		auth:      reminders.NewService(&overdueReminderStore{}, nil, []int64{retryAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil))),
		completed: make(chan struct{}, 8),
	}
	for _, task := range tasks {
		f.tasks[task.ID] = task
	}

	return f
}

func (f *fakeScheduledTasks) AdminGet(_ context.Context, id string) (reminders.Reminder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	task, ok := f.tasks[id]
	if !ok {
		return reminders.Reminder{}, reminders.ErrReminderNotFound
	}

	return task, nil
}

func (f *fakeScheduledTasks) CanManage(item reminders.Reminder, userID int64) bool {
	return f.auth.CanManage(item, userID)
}

func (f *fakeScheduledTasks) RetryFailed(ctx context.Context, id string, actorID int64, stamp string) (reminders.RunResult, error) {
	f.mu.Lock()
	f.stamps = append(f.stamps, stamp)
	f.runs = append(f.runs, id)
	f.actors = append(f.actors, actorID)
	source, _ := audit.SourceFrom(ctx)
	f.sources = append(f.sources, source)
	busy := f.running > 0
	if !busy {
		f.running++
	}
	onRun, hold, result, err := f.onRun, f.hold, f.result, f.err
	f.mu.Unlock()

	if busy {
		return reminders.RunResult{}, reminders.ErrTaskBusy
	}
	defer func() {
		f.mu.Lock()
		f.running--
		f.mu.Unlock()
		f.completed <- struct{}{}
	}()

	if onRun != nil {
		onRun()
	}
	if hold != nil {
		<-hold
	}
	if err != nil {
		return reminders.RunResult{}, err
	}
	if result.Failed() && f.notify != nil {
		f.notify.NotifyTaskFailure(ctx, result)
	}

	return result, nil
}

func (f *fakeScheduledTasks) runCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.runs)
}

func newRetryBot(t *testing.T, tasks ...reminders.Reminder) (*scheduledTestBot, *fakeScheduledTasks) {
	t.Helper()

	s := newScheduledTestBot(t, nil)
	fake := newFakeScheduledTasks(tasks...)
	fake.notify = s.bot
	s.bot.SetScheduledTasks(fake)

	return s, fake
}

func pressRetry(t *testing.T, s *scheduledTestBot, data string, fromID, chatID int64) string {
	t.Helper()

	s.deliver(t, tg.Update{UpdateID: 900, CallbackQuery: &tg.CallbackQuery{
		ID:   "cb-1",
		From: tg.User{ID: fromID},
		Data: data,
		Message: &tg.Message{
			MessageID: noticeMessageID,
			Chat:      tg.Chat{ID: chatID, Type: tg.ChatTypeSupergroup},
		},
	}})

	answers := s.requestBodies(t, "answerCallbackQuery")
	if len(answers) == 0 {
		t.Fatal("the press was not answered")
	}
	text, _ := answers[len(answers)-1]["text"].(string)

	return text
}

func (s *scheduledTestBot) answerCount() int { return s.api.callCount("answerCallbackQuery") }

func (s *scheduledTestBot) noticeEdits(t *testing.T) []map[string]any {
	t.Helper()

	return s.requestBodies(t, "editMessageReplyMarkup")
}

// keyboardRemoved reports whether an edit request sends no buttons.
func keyboardRemoved(edit map[string]any) bool {
	markup, ok := edit["reply_markup"].(map[string]any)
	if !ok {
		return true
	}
	rows, _ := markup["inline_keyboard"].([]any)

	return len(rows) == 0
}

// buttonData returns the callback data of the single button of a sent keyboard.
func buttonData(t *testing.T, body map[string]any) (label, data string) {
	t.Helper()

	markup, _ := body["reply_markup"].(map[string]any)
	rows, _ := markup["inline_keyboard"].([]any)
	if len(rows) != 1 {
		t.Fatalf("want one keyboard row, got %+v", body["reply_markup"])
	}
	row, _ := rows[0].([]any)
	if len(row) != 1 {
		t.Fatalf("want one button, got %+v", row)
	}
	button, _ := row[0].(map[string]any)
	label, _ = button["text"].(string)
	data, _ = button["callback_data"].(string)

	return label, data
}

func TestScheduledFailureNoticeText(t *testing.T) {
	recurring := failedTask()
	oneShot := failedTask()
	oneShot.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	oneShot.State = reminders.StateFailed
	noTitle := failedTask()
	noTitle.Title = ""
	noTitle.Text = "Legacy text"
	utc := failedTask()
	utc.Schedule.Timezone = ""
	paused := failedTask()
	paused.ConsecutiveFailures = 3

	for _, tc := range []struct {
		name   string
		result reminders.RunResult
		want   string
	}{
		{"recurring with a next run in the task's zone", reminders.RunResult{Task: recurring, Outcome: reminders.OutcomeFailed, NextRun: recurring.NextDueAt},
			`🕛 Scheduled task "Joke of the day" failed. Next run: 2026-12-15 09:00 CET.`},
		{"unknown zone falls back to UTC", reminders.RunResult{Task: utc, Outcome: reminders.OutcomeFailed, NextRun: utc.NextDueAt},
			`🕛 Scheduled task "Joke of the day" failed. Next run: 2026-12-15 08:00 UTC.`},
		{"one-shot has no next run", reminders.RunResult{Task: oneShot, Outcome: reminders.OutcomeFailed},
			`🕛 Scheduled task "Joke of the day" failed.`},
		{"auto-paused says so", reminders.RunResult{Task: paused, Outcome: reminders.OutcomeFailed, AutoPaused: true},
			`🕛 Scheduled task "Joke of the day" failed. The task is paused after 3 failures.`},
		{"legacy text stands in for a missing title", reminders.RunResult{Task: noTitle, Outcome: reminders.OutcomeFailed},
			`🕛 Scheduled task "Legacy text" failed.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := scheduledFailureText(tc.result); got != tc.want {
				t.Fatalf("notice = %q, want %q", got, tc.want)
			}
		})
	}
}

// The notice goes to the task's chat and topic, replies to nothing, carries
// one Retry button whose data fits Telegram's limit, and never says what went
// wrong.
func TestScheduledFailureNoticeGoesToTheTopicWithARetryButton(t *testing.T) {
	s, _ := newRetryBot(t)
	task := failedTask()

	s.bot.NotifyTaskFailure(context.Background(), reminders.RunResult{Task: task, Outcome: reminders.OutcomeFailed, NextRun: task.NextDueAt})

	sent := s.requestBodies(t, "sendMessage")
	if len(sent) != 1 {
		t.Fatalf("want one notice, got %d", len(sent))
	}
	body := sent[0]
	if body["chat_id"] != float64(scheduledChatID) || body["message_thread_id"] != float64(scheduledTopicID) {
		t.Fatalf("the notice must go to the task's chat and topic: %+v", body)
	}
	if _, replied := body["reply_parameters"]; replied {
		t.Fatalf("the notice replies to nothing: %+v", body)
	}
	if text, _ := body["text"].(string); !strings.HasPrefix(text, `🕛 Scheduled task "Joke of the day" failed.`) {
		t.Fatalf("text = %q", text)
	}
	label, data := buttonData(t, body)
	if label != "Retry" || data != "sched:retry:"+failedTaskID+":"+"1797235205.4" {
		t.Fatalf("button = %q %q", label, data)
	}
	if len(data) > 64 {
		t.Fatalf("callback data is %d bytes, over Telegram's limit", len(data))
	}
}

func TestScheduledFailureNoticeWithoutATopicSetsNoThread(t *testing.T) {
	s, _ := newRetryBot(t)
	task := failedTask()
	task.Scope = state.ConversationScope{ChatID: -1002}

	s.bot.NotifyTaskFailure(context.Background(), reminders.RunResult{Task: task, Outcome: reminders.OutcomeFailed})

	sent := s.requestBodies(t, "sendMessage")
	if len(sent) != 1 || sent[0]["chat_id"] != float64(-1002) {
		t.Fatalf("sent = %+v", sent)
	}
	if _, threaded := sent[0]["message_thread_id"]; threaded {
		t.Fatalf("a chat without topics gets no thread id: %+v", sent[0])
	}
}

func TestScheduledRetryDataRoundTrips(t *testing.T) {
	task := failedTask()
	id, stamp, ok := parseScheduledRetry(retryData(task))
	if !ok || id != failedTaskID || stamp != "1797235205.4" {
		t.Fatalf("parsed %q %q %v", id, stamp, ok)
	}
	for _, bad := range []string{"", "sched:retry:", "sched:retry:rem_x", "sched:retry::5.1", "sched:retry:rem_x:abc", "sched:retry:rem_x:5", "sched:retry:rem_x:5.", "sched:retry:rem_x:.5", "sched:retry:rem_x:5.x", "other:rem_x:5.1"} {
		if _, _, ok := parseScheduledRetry(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

// A successful retry by the creator: the button is removed before the run
// starts, the run is the task's, the user is told it ran, and the handler
// posts nothing itself.
func TestRetryRemovesTheButtonThenRunsTheTask(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	fake.result = reminders.RunResult{Task: task, Outcome: reminders.OutcomeDelivered}
	fake.onRun = func() {
		if edits := s.api.callCount("editMessageReplyMarkup"); edits != 1 {
			t.Errorf("the button must be removed before the run starts, edits = %d", edits)
		}
	}

	toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID)

	if toast != "The task ran again." {
		t.Fatalf("toast = %q", toast)
	}
	if fake.runCount() != 1 || fake.runs[0] != failedTaskID || fake.actors[0] != scheduledAdminID {
		t.Fatalf("runs = %v actors = %v", fake.runs, fake.actors)
	}
	edits := s.noticeEdits(t)
	if len(edits) != 1 || !keyboardRemoved(edits[0]) || edits[0]["message_id"] != float64(noticeMessageID) || edits[0]["chat_id"] != float64(scheduledChatID) {
		t.Fatalf("edits = %+v", edits)
	}
	if got := s.api.callCount("sendMessage"); got != 0 {
		t.Fatalf("a retry that worked posts no notice, sent %d", got)
	}
	if s.answerCount() != 1 {
		t.Fatalf("a press is answered once, answers = %d", s.answerCount())
	}
}

// An admin who did not create the task may retry it.
func TestRetryByABotAdminIsAllowed(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	fake.result = reminders.RunResult{Task: task, Outcome: reminders.OutcomeSilent}

	if toast := pressRetry(t, s, retryData(task), retryAdminID, scheduledChatID); toast != "The task ran again." {
		t.Fatalf("toast = %q", toast)
	}
}

// A failed retry of a recurring task and of a one-shot: the user is told, the
// scheduler's notifier posts the one new notice (with a fresh button), and the
// handler posts none of its own.
func TestFailedRetryPostsOneNewNoticeThroughTheNotifier(t *testing.T) {
	recurring := failedTask()
	oneShot := failedTask()
	oneShot.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	oneShot.State = reminders.StateFailed

	for _, tc := range []struct {
		name string
		task reminders.Reminder
		next time.Time
		want string
	}{
		{"recurring", recurring, recurring.NextDueAt, "Next run: 2026-12-15 09:00 CET."},
		{"one-shot", oneShot, time.Time{}, `failed.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake := newRetryBot(t, tc.task)
			failedAgain := tc.task
			failedAgain.LastOutcomeAt = failureTime.Add(time.Minute)
			failedAgain.Counters.Failed++
			fake.result = reminders.RunResult{Task: failedAgain, Outcome: reminders.OutcomeFailed, NextRun: tc.next}

			toast := pressRetry(t, s, retryData(tc.task), scheduledAdminID, scheduledChatID)

			if toast != "The retry failed." {
				t.Fatalf("toast = %q", toast)
			}
			sent := s.requestBodies(t, "sendMessage")
			if len(sent) != 1 {
				t.Fatalf("want exactly one new notice, got %d", len(sent))
			}
			if text, _ := sent[0]["text"].(string); !strings.HasSuffix(text, tc.want) || strings.Contains(text, "Next run") != !tc.next.IsZero() {
				t.Fatalf("notice = %q", text)
			}
			if _, data := buttonData(t, sent[0]); data == retryData(tc.task) {
				t.Fatalf("the new notice's button must carry the new failure, got the old data %q", data)
			}
			edits := s.noticeEdits(t)
			if len(edits) != 1 || !keyboardRemoved(edits[0]) {
				t.Fatalf("the old notice loses its button once: %+v", edits)
			}
		})
	}
}

// Anyone but the creator or an admin gets the toast; nothing runs and the
// button stays.
func TestRetryByAnUnauthorisedUserIsRefused(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)

	toast := pressRetry(t, s, retryData(task), retryStrangerID, scheduledChatID)

	if toast != "Only the task's creator or an admin can retry it." {
		t.Fatalf("toast = %q", toast)
	}
	if fake.runCount() != 0 || len(s.noticeEdits(t)) != 0 {
		t.Fatalf("a refused press changes nothing: runs = %d, edits = %v", fake.runCount(), s.noticeEdits(t))
	}
}

// A press from a chat other than the task's is refused before anything else,
// whoever pressed.
func TestRetryFromAnotherChatIsRefused(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)

	toast := pressRetry(t, s, retryData(task), scheduledAdminID, -1004242)

	if toast != "This retry is no longer available." {
		t.Fatalf("toast = %q", toast)
	}
	if fake.runCount() != 0 || len(s.noticeEdits(t)) != 0 {
		t.Fatalf("runs = %d, edits = %v", fake.runCount(), s.noticeEdits(t))
	}
}

// A button that belongs to an earlier failure, or to a task that has moved on,
// is stale: nothing runs.
func TestRetryOfAStaleNoticeIsRefused(t *testing.T) {
	notice := failedTask()

	later := failedTask()
	later.LastOutcomeAt = failureTime.Add(time.Hour)
	// The next failure fell in the same second as the one the notice reports:
	// only the failed counter tells them apart.
	sameSecond := failedTask()
	sameSecond.LastOutcomeAt = failureTime.Add(400 * time.Millisecond)
	sameSecond.Counters.Failed++
	recovered := failedTask()
	recovered.LastOutcome = reminders.OutcomeDelivered
	skipped := failedTask()
	skipped.LastOutcome = reminders.OutcomeSkippedDisabled
	removed := failedTask()
	removed.State = reminders.StateDone
	reminder := failedTask()
	reminder.Kind = reminders.KindReminder

	for _, tc := range []struct {
		name string
		now  reminders.Reminder
		data string
	}{
		{"a newer failure replaced it", later, retryData(notice)},
		{"a second failure in the same second replaced it", sameSecond, retryData(notice)},
		{"a later run succeeded", recovered, retryData(notice)},
		{"a later occurrence was skipped", skipped, retryData(notice)},
		{"the task was removed", removed, retryData(notice)},
		{"not a task", reminder, retryData(notice)},
		{"unknown task", failedTask(), "sched:retry:rem_ffffffffffffffff:" + "1.1"},
		{"malformed data", failedTask(), "sched:retry:garbage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake := newRetryBot(t, tc.now)

			toast := pressRetry(t, s, tc.data, scheduledAdminID, scheduledChatID)

			if toast != "This retry is no longer available." {
				t.Fatalf("toast = %q", toast)
			}
			if fake.runCount() != 0 || len(s.noticeEdits(t)) != 0 {
				t.Fatalf("a stale press changes nothing: runs = %d, edits = %v", fake.runCount(), s.noticeEdits(t))
			}
		})
	}
}

// Replaying the button of a retry that already ran is stale once the run has
// recorded its outcome.
func TestReplayAfterTheRetryRanIsStale(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	fake.result = reminders.RunResult{Task: task, Outcome: reminders.OutcomeDelivered}

	if toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID); toast != "The task ran again." {
		t.Fatalf("first press: %q", toast)
	}
	// The run recorded its outcome.
	fake.mu.Lock()
	ran := task
	ran.LastOutcome = reminders.OutcomeDelivered
	ran.LastOutcomeAt = failureTime.Add(time.Minute)
	fake.tasks[failedTaskID] = ran
	fake.mu.Unlock()

	if toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID); toast != "This retry is no longer available." {
		t.Fatalf("replay: %q", toast)
	}
	if fake.runCount() != 1 {
		t.Fatalf("the task ran %d times, want 1", fake.runCount())
	}
}

// A second press while the first retry still runs: the first is answered once
// the ack window has passed, and the second is told the task is busy. The task
// runs once.
func TestDoublePressRunsTheTaskOnce(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	s.bot.scheduledRetryWindow = 50 * time.Millisecond
	fake.hold = make(chan struct{})
	started := make(chan struct{})
	fake.onRun = func() { close(started) }
	fake.result = reminders.RunResult{Task: task, Outcome: reminders.OutcomeDelivered}

	if toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID); toast != "Retrying the task…" {
		close(fake.hold)
		t.Fatalf("first press: %q", toast)
	}
	<-started

	if toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID); toast != "This task is already running." {
		close(fake.hold)
		t.Fatalf("second press: %q", toast)
	}

	close(fake.hold)
	<-fake.completed
	if fake.runCount() != 2 {
		t.Fatalf("RetryFailed calls = %d", fake.runCount())
	}
	// The busy refusal gives no button back: another run is under way.
	for _, edit := range s.noticeEdits(t) {
		if !keyboardRemoved(edit) {
			t.Fatalf("a busy task must not get its button back: %+v", edit)
		}
	}
	if got := s.api.callCount("sendMessage"); got != 0 {
		t.Fatalf("no notice for a retry that worked, sent %d", got)
	}
}

// The refusals RetryFailed can give each get a toast without error text; a refusal
// that may pass gives the button back.
func TestRetryRefusalsAnswerWithAToast(t *testing.T) {
	task := failedTask()

	for _, tc := range []struct {
		name         string
		err          error
		want         string
		buttonBack   bool
		buttonGoneOK bool
	}{
		{"busy", reminders.ErrTaskBusy, "This task is already running.", false, true},
		{"access denied", reminders.ErrTaskNotAllowed, "The bot is not allowed to work in this chat.", true, false},
		{"tasks disabled", reminders.ErrTasksDisabled, "Scheduled tasks are turned off in this chat.", true, false},
		{"history paused", reminders.ErrHistoryPaused, "The conversation history is unavailable right now. Try again later.", true, false},
		{"stopping", reminders.ErrServiceStopping, "The bot is shutting down. Try again later.", true, false},
		{"not a task", reminders.ErrNotATask, "This retry is no longer available.", false, true},
		{"not found", reminders.ErrReminderNotFound, "This retry is no longer available.", false, true},
		{"anything else", errors.New("database exploded: secret detail"), "The retry could not be started.", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake := newRetryBot(t, task)
			fake.err = tc.err

			toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID)

			if toast != tc.want {
				t.Fatalf("toast = %q, want %q", toast, tc.want)
			}
			if strings.Contains(toast, "secret") {
				t.Fatalf("the toast carries error text: %q", toast)
			}
			edits := s.noticeEdits(t)
			restored := len(edits) == 2 && !keyboardRemoved(edits[1])
			if restored != tc.buttonBack {
				t.Fatalf("button restored = %v, want %v (edits %+v)", restored, tc.buttonBack, edits)
			}
			if tc.buttonBack {
				if _, data := buttonData(t, edits[1]); data != retryData(task) {
					t.Fatalf("the restored button must be the same one, got %q", data)
				}
			}
			if got := s.api.callCount("sendMessage"); got != 0 {
				t.Fatalf("the handler never posts a notice, sent %d", got)
			}
		})
	}
}

// The scheduler may find the notice stale only when it claims the run (an
// earlier press's run failed in between): the press is answered as stale and
// the button stays removed.
func TestRetryFoundStaleByTheSchedulerKeepsTheButtonRemoved(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	fake.err = reminders.ErrRetryStale

	toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID)

	if toast != "This retry is no longer available." {
		t.Fatalf("toast = %q", toast)
	}
	if len(fake.stamps) != 1 || fake.stamps[0] != "1797235205.4" {
		t.Fatalf("stamps = %v, want the notice's", fake.stamps)
	}
	if edits := s.noticeEdits(t); len(edits) != 1 || !keyboardRemoved(edits[0]) {
		t.Fatalf("the button must stay removed: %+v", edits)
	}
}

// Without a scheduler wired the button is simply unavailable.
func TestRetryWithoutAScheduledTasksServiceIsUnavailable(t *testing.T) {
	s := newScheduledTestBot(t, nil)

	if toast := pressRetry(t, s, retryData(failedTask()), scheduledAdminID, scheduledChatID); toast != "This retry is no longer available." {
		t.Fatalf("toast = %q", toast)
	}
}

// A run that outlasts the ack window does not hold the press: the user is told
// the retry started, and the run goes on.
func TestRetryOfALongRunAnswersWhileItRuns(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	s.bot.scheduledRetryWindow = 20 * time.Millisecond
	fake.hold = make(chan struct{})
	fake.result = reminders.RunResult{Task: task, Outcome: reminders.OutcomeDelivered}

	if toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID); toast != "Retrying the task…" {
		close(fake.hold)
		t.Fatalf("toast = %q", toast)
	}
	close(fake.hold)
	<-fake.completed
}

// A notice that cannot be posted is logged and does not panic or retry: the
// failure itself is already counted by the scheduler.
func TestScheduledFailureNoticeSendFailureIsContained(t *testing.T) {
	s, _ := newRetryBot(t)
	s.api.failNext("sendMessage", 1)
	task := failedTask()

	s.bot.NotifyTaskFailure(context.Background(), reminders.RunResult{Task: task, Outcome: reminders.OutcomeFailed})

	if got := s.api.callCount("sendMessage"); got != 1 {
		t.Fatalf("the notice is tried once, sent %d", got)
	}
	if strings.Contains(s.logs.String(), "SECRET-PROMPT") {
		t.Fatalf("the prompt was logged:\n%s", s.logs.String())
	}
}

// Two failures in the same second carry different stamps, and the store's
// second precision does not change a stamp: a stamp built from the recorded
// time equals one built from the time read back.
func TestFailureStampTellsSameSecondFailuresApart(t *testing.T) {
	first := failedTask()
	second := failedTask()
	second.LastOutcomeAt = first.LastOutcomeAt.Add(300 * time.Millisecond)
	second.Counters.Failed++

	if first.FailureStamp() == second.FailureStamp() {
		t.Fatalf("two failures of one second share the stamp %q", first.FailureStamp())
	}

	readBack := first
	readBack.LastOutcomeAt = first.LastOutcomeAt.Truncate(time.Second)
	if first.FailureStamp() != readBack.FailureStamp() {
		t.Fatalf("a stored time loses its fraction: %q != %q", first.FailureStamp(), readBack.FailureStamp())
	}

	if data := retryData(first); len(data) > 64 {
		t.Fatalf("callback data is %d bytes, over Telegram's limit", len(data))
	}
}

// A press from a chat the access policy denies gets an empty toast and
// changes nothing: no run, no keyboard edit.
func TestRetryInADeniedChatIsSilent(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	s.store.policy = adminconfig.AccessPolicyAllowlist

	toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID)

	if toast != "" {
		t.Fatalf("toast = %q, want the empty toast", toast)
	}
	if fake.runCount() != 0 || len(s.noticeEdits(t)) != 0 || s.api.callCount("sendMessage") != 0 {
		t.Fatalf("a denied chat changes nothing: runs = %d, edits = %v", fake.runCount(), s.noticeEdits(t))
	}
	if s.answerCount() != 1 {
		t.Fatalf("a press is answered once, answers = %d", s.answerCount())
	}
}

// A refusal that arrives after the answer window puts the button back.
func TestRetryRefusedAfterTheAckWindowRestoresTheButton(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	s.bot.scheduledRetryWindow = 20 * time.Millisecond
	fake.hold = make(chan struct{})
	fake.err = reminders.ErrTasksDisabled

	if toast := pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID); toast != "Retrying the task…" {
		close(fake.hold)
		t.Fatalf("toast = %q", toast)
	}
	close(fake.hold)
	<-fake.completed

	deadline := time.Now().Add(5 * time.Second)
	for len(s.noticeEdits(t)) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	edits := s.noticeEdits(t)
	if len(edits) != 2 || !keyboardRemoved(edits[0]) || keyboardRemoved(edits[1]) {
		t.Fatalf("the late refusal must restore the button: %+v", edits)
	}
	if _, data := buttonData(t, edits[1]); data != retryData(task) {
		t.Fatalf("restored button data = %q", data)
	}
}

// The press starts the run on a context that says it came from Telegram, for
// the audit record.
func TestRetryRunCarriesTheTelegramAuditSource(t *testing.T) {
	task := failedTask()
	s, fake := newRetryBot(t, task)
	fake.result = reminders.RunResult{Task: task, Outcome: reminders.OutcomeDelivered}

	pressRetry(t, s, retryData(task), scheduledAdminID, scheduledChatID)

	if source, ok := fake.sources[0], len(fake.sources) == 1; !ok || source != audit.SourceTelegram {
		t.Fatalf("run sources = %v, want [telegram]", fake.sources)
	}
}

// The title is quoted plainly: a quote or backslash in it is not escaped.
func TestScheduledFailureNoticeQuotesTheTitlePlainly(t *testing.T) {
	task := failedTask()
	task.Title = `Say "hi" to C:\dir`

	got := scheduledFailureText(reminders.RunResult{Task: task, Outcome: reminders.OutcomeFailed})

	if want := `🕛 Scheduled task "Say "hi" to C:\dir" failed.`; got != want {
		t.Fatalf("notice = %q, want %q", got, want)
	}
}

// Telegram refusing the notice because the bot was removed or the chat is gone
// logs a warning and is not an error (no Sentry issue); another failure still
// is.
func TestScheduledFailureNoticeRefusedByTelegramLogsAWarning(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failure   fakeAPIFailure
		wantLevel string
	}{
		{"bot removed", fakeAPIFailure{Code: 403, Description: "Forbidden: bot was kicked from the supergroup chat"}, "WARN"},
		{"chat gone", fakeAPIFailure{Code: 400, Description: "Bad Request: chat not found"}, "WARN"},
		{"anything else", fakeAPIFailure{Code: 500, Description: "Internal Server Error"}, "ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newRetryBot(t)
			s.api.failNextWith("sendMessage", 1, tc.failure)
			task := failedTask()

			s.bot.NotifyTaskFailure(context.Background(), reminders.RunResult{Task: task, Outcome: reminders.OutcomeFailed})

			var level string
			for line := range strings.SplitSeq(s.logs.String(), "\n") {
				if strings.Contains(line, "failure notice") {
					var record map[string]any
					if err := json.Unmarshal([]byte(line), &record); err != nil {
						t.Fatalf("log line %q: %v", line, err)
					}
					level, _ = record["level"].(string)
				}
			}
			if level != tc.wantLevel {
				t.Fatalf("logged at %q, want %q:\n%s", level, tc.wantLevel, s.logs.String())
			}
		})
	}
}
