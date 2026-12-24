package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

const taskPrompt = "SECRET-PROMPT summarise the chat and name the winner"

// taskRunnerSpy stands for the bot: it answers every run with its outcome and
// error, optionally after a gate opens.
type taskRunnerSpy struct {
	mu      sync.Mutex
	calls   []reminders.Reminder
	trigger []reminders.RunTrigger
	outcome reminders.Outcome
	err     error
	gate    chan struct{}
}

func (r *taskRunnerSpy) RunScheduledTask(_ context.Context, task reminders.Reminder, _ time.Time, trigger reminders.RunTrigger) (reminders.Outcome, error) {
	r.mu.Lock()
	r.calls = append(r.calls, task)
	r.trigger = append(r.trigger, trigger)
	gate, outcome, err := r.gate, r.outcome, r.err
	r.mu.Unlock()

	if gate != nil {
		<-gate
	}

	return outcome, err
}

func (r *taskRunnerSpy) runs() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.calls)
}

// tasksSwitch is the scheduled-tasks setting of every chat.
type tasksSwitch struct{ enabled bool }

func (s tasksSwitch) ScheduledTasksEnabled(context.Context, int64) (bool, error) {
	return s.enabled, nil
}

func (s tasksSwitch) ScheduledTasksPauseAfterFailures(context.Context, int64) (int, error) {
	return 3, nil
}

// taskEnv is a schedule env with a task runner attached.
func newTaskEnv(t *testing.T) (*scheduleEnv, *taskRunnerSpy) {
	t.Helper()

	env := newScheduleEnv(t)
	runner := &taskRunnerSpy{outcome: reminders.OutcomeDelivered}
	env.service.AttachTaskRunner(runner)
	env.service.AttachTaskGates(nil, tasksSwitch{enabled: true})

	// A run that was left waiting must end before the store closes.
	t.Cleanup(func() {
		runner.mu.Lock()
		gate := runner.gate
		runner.gate = nil
		runner.mu.Unlock()

		if gate != nil {
			close(gate)
		}

		for range 200 {
			if env.service.RunningTasks() == 0 {
				return
			}

			time.Sleep(10 * time.Millisecond)
		}
	})

	return env, runner
}

func taskItem(id, title string) reminders.Reminder {
	return reminders.Reminder{
		ID: id, Kind: reminders.KindTask, Scope: state.ConversationScope{ChatID: groupChatID}, CreatorUserID: schedStrangeID,
		Text: title, Title: title, Prompt: taskPrompt,
		Schedule: reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 1, Timezone: "UTC", TimeOfDayMinutes: 9 * 60},
	}
}

// record gives the stored task "rem_task" one handled occurrence.
func (e *scheduleEnv) record(outcome reminders.Outcome, at time.Time) {
	e.t.Helper()

	if _, err := e.store.RecordReminderOutcome(context.Background(), "rem_task", outcome, at); err != nil {
		e.t.Fatalf("record outcome: %v", err)
	}
}

func TestScheduleKindFilter(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_reminder", "water the plants"))
	env.add(taskItem("rem_task", "Morning digest"))

	for _, tc := range []struct {
		query     string
		want, not string
	}{
		{"", "rem_task", ""},
		{"?kind=reminder", "rem_reminder", "rem_task"},
		{"?kind=task", "rem_task", "rem_reminder"},
		{"?kind=bogus", "rem_reminder", ""},
	} {
		body := env.page("/schedule" + tc.query)

		if !listsItem(body, tc.want) {
			t.Errorf("%q: list lacks %s", tc.query, tc.want)
		}

		if tc.not != "" && listsItem(body, tc.not) {
			t.Errorf("%q: list shows %s", tc.query, tc.not)
		}
	}

	body := env.page("/schedule?kind=task")
	mustContain(t, body, `<option value="task" selected>Tasks</option>`, `<option value="reminder">Reminders</option>`, `<option value="all">All kinds</option>`)
	mustContain(t, env.page("/schedule?kind=task&status=failed"), "No scheduled item matches")
}

func TestScheduleListShowsTasksWithTitleCountersAndOutcome(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(taskItem("rem_task", "Morning digest"))
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	env.record(reminders.OutcomeDelivered, at)
	env.record(reminders.OutcomeDelivered, at.Add(24*time.Hour))
	env.record(reminders.OutcomeSilent, at.Add(48*time.Hour))
	env.record(reminders.OutcomeFailed, at.Add(72*time.Hour))
	env.add(groupItem("rem_plain", "water the plants"))

	body := env.page("/schedule")

	mustContain(t, body,
		"Task", "Morning digest", "2 delivered, 1 silent, 1 failed", "Failed, 2026-01-04 09:00 UTC",
		"water the plants", ">—<",
		`aria-label="Details of the task in Gophers Club, every 1 day(s), next due `,
		`aria-label="Details of the reminder in Gophers Club, once, next due `,
	)
	// The list never carries the prompt.
	mustNotContain(t, body, "SECRET-PROMPT")
}

func TestScheduleListMasksPrivateTasks(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	task := taskItem("rem_ptask", "Private dentist digest")
	task.Scope = state.ConversationScope{ChatID: schedPrivateID}
	task.CreatorUserID = schedPrivateID
	env.add(task)

	body := env.page("/schedule")

	mustContain(t, body, "Private chat", "Task", `aria-label="Details of the task in Private chat,`)
	mustNotContain(t, body, "Private dentist digest", "SECRET-PROMPT", "Bob Builder", "7300456")

	detail := env.page("/schedule/rem_ptask")
	mustContain(t, detail, "Private dentist digest", "SECRET-PROMPT summarise the chat and name the winner", "Private chat with Bob Builder")
	mustNotContain(t, detail, "7300456")
}

func TestScheduleFailedStatusPillFilterAndAutoPause(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	failed := taskItem("rem_failed", "Failed one-shot")
	failed.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	failed.State = reminders.StateFailed
	env.add(failed)
	env.add(taskItem("rem_ok", "Healthy digest"))
	auto := taskItem("rem_auto", "Auto paused digest")
	auto.State = reminders.StatePaused
	env.add(auto)
	if err := env.store.PauseTaskForFailures(context.Background(), "rem_auto", env.stored("rem_auto").NextDueAt); err != nil {
		t.Fatalf("pause for failures: %v", err)
	}
	manual := taskItem("rem_manual", "Admin paused digest")
	manual.State = reminders.StatePaused
	env.add(manual)

	all := env.page("/schedule")
	mustContain(t, all, ">Failed</span>", "pill--error", "Paused after failures", ">Paused</span>")
	mustNotContain(t, all, ">Removed<")

	onlyFailed := env.page("/schedule?status=failed")
	if !listsItem(onlyFailed, "rem_failed") || listsItem(onlyFailed, "rem_ok") || listsItem(onlyFailed, "rem_auto") {
		t.Errorf("status=failed lists the wrong items:\n%s", onlyFailed)
	}
	mustContain(t, onlyFailed, `<option value="failed" selected>Failed</option>`)

	// The paused filter has both kinds of pause.
	paused := env.page("/schedule?status=paused")
	if !listsItem(paused, "rem_auto") || !listsItem(paused, "rem_manual") || listsItem(paused, "rem_failed") {
		t.Errorf("status=paused lists the wrong items:\n%s", paused)
	}
}

func TestScheduleTaskDetailShowsPromptCountersAndRunNow(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	task := taskItem("rem_task", "Morning digest")
	task.Scope.TopicID = 5
	env.add(task)
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	env.record(reminders.OutcomeFailed, at)
	env.record(reminders.OutcomeSkippedAccess, at.Add(time.Hour))

	body := env.page("/schedule/rem_task")

	mustContain(t, body,
		"Task", "Morning digest", "SECRET-PROMPT summarise the chat and name the winner", "topic 5",
		"1 failed, 1 skipped (access)", "Skipped (access), 2026-01-01 10:00 UTC",
		"Last run", "2026-01-01 09:00 UTC", "Failures in a row",
		`href="/schedule/rem_task/run"`, `href="/schedule/rem_task/pause"`, `href="/schedule/rem_task/remove"`,
	)
	mustNotContain(t, body, "Last delivered", "/schedule/rem_task/resume")

	env.add(groupItem("rem_reminder", "water"))
	plain := env.page("/schedule/rem_reminder")
	mustContain(t, plain, "Last delivered", "Reminder")
	mustNotContain(t, plain, "/schedule/rem_reminder/run", "Prompt")
}

func TestScheduleFailedTaskOffersRunNowAndRemoveOnly(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	failed := taskItem("rem_failed", "Failed one-shot")
	failed.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	failed.State = reminders.StateFailed
	env.add(failed)

	body := env.page("/schedule/rem_failed")
	mustContain(t, body, "Failed", `href="/schedule/rem_failed/run"`, `href="/schedule/rem_failed/remove"`)
	mustNotContain(t, body, "/schedule/rem_failed/pause", "/schedule/rem_failed/resume")

	for _, action := range []string{"pause", "resume"} {
		rec := env.getPage("/schedule/rem_failed/" + action)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
			t.Fatalf("GET %s on a failed task = %d -> %q", action, rec.Code, rec.Header().Get("Location"))
		}

		list := env.page("/schedule")
		mustContain(t, list, "That task failed", "run it again or remove it")
		mustNotContain(t, list, "already removed")
	}
}

func TestScheduleAutoPausedTaskCanBePausedByTheAdmin(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	task := taskItem("rem_auto", "Auto paused digest")
	task.State = reminders.StatePaused
	env.add(task)
	if err := env.store.PauseTaskForFailures(context.Background(), "rem_auto", env.stored("rem_auto").NextDueAt); err != nil {
		t.Fatalf("pause for failures: %v", err)
	}
	env.add(func() reminders.Reminder {
		manual := taskItem("rem_manual", "Admin paused digest")
		manual.State = reminders.StatePaused

		return manual
	}())

	detail := env.page("/schedule/rem_auto")
	mustContain(t, detail, "Paused after failures", `href="/schedule/rem_auto/pause"`, `href="/schedule/rem_auto/resume"`)
	mustNotContain(t, env.page("/schedule/rem_manual"), `/schedule/rem_manual/pause"`)

	confirm := env.page("/schedule/rem_auto/pause")
	mustContain(t, confirm, "Pause this scheduled item?", "paused this task after repeated failures", "a later successful run will not resume it")

	rec := env.postForm("/schedule/rem_auto/pause", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("pause = %d", rec.Code)
	}

	got := env.stored("rem_auto")
	if got.State != reminders.StatePaused || got.PausedByFailures {
		t.Fatalf("after the admin's pause: %+v, want paused without the failure mark", got)
	}
	mustContain(t, env.page("/schedule"), "Scheduled item paused.")
	mustNotContain(t, env.page("/schedule/rem_auto"), "Paused after failures", `/schedule/rem_auto/pause"`)

	// A second pause is a no-op now.
	if rec := env.getPage("/schedule/rem_auto/pause"); rec.Code != http.StatusSeeOther {
		t.Fatalf("second pause = %d, want the no-op redirect", rec.Code)
	}
}

func TestScheduleRunNowConfirmationPage(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	env.add(taskItem("rem_task", "Morning digest"))
	env.add(groupItem("rem_reminder", "water"))
	paused := taskItem("rem_paused", "Paused digest")
	paused.State = reminders.StatePaused
	env.add(paused)
	failed := taskItem("rem_failed", "Failed one-shot")
	failed.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	failed.State = reminders.StateFailed
	env.add(failed)
	private := taskItem("rem_private", "Dentist digest")
	private.Scope = state.ConversationScope{ChatID: schedPrivateID}
	env.add(private)

	body := env.page("/schedule/rem_task/run")
	mustContain(t, body, "Run this task now?", "Morning digest", "Gophers Club", `action="/schedule/rem_task/run"`, `name="confirm" value="1"`, `name="csrf"`, "Run now",
		"outside its schedule", "failure notice with a Retry button")
	mustNotContain(t, body, "SECRET-PROMPT", "button-danger")

	mustContain(t, env.page("/schedule/rem_paused/run"), "The task stays paused.")
	mustContain(t, env.page("/schedule/rem_failed/run"), "completes this failed one-time task")

	privateBody := env.page("/schedule/rem_private/run")
	mustContain(t, privateBody, "Private chat")
	mustNotContain(t, privateBody, "Dentist digest", "SECRET-PROMPT")

	// A reminder cannot be run.
	rec := env.getPage("/schedule/rem_reminder/run")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
		t.Fatalf("run on a reminder = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, env.page("/schedule"), "Only scheduled tasks can be run now.")

	if runner.runs() != 0 {
		t.Fatalf("a confirmation page ran the task %d times", runner.runs())
	}
}

func TestScheduleRunNowWithoutConfirmRunsNothing(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	env.add(taskItem("rem_task", "Morning digest"))

	for _, form := range []url.Values{{}, {"confirm": {"0"}}, {"confirm": {"yes"}}} {
		rec := env.postForm("/schedule/rem_task/run", form)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule/rem_task/run" {
			t.Errorf("run %v = %d -> %q, want a redirect to the confirmation", form, rec.Code, rec.Header().Get("Location"))
		}
	}

	if runner.runs() != 0 {
		t.Fatalf("an unconfirmed POST ran the task %d times", runner.runs())
	}
}

func TestScheduleRunNowRunsTheTaskAndIsAudited(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	spy := &auditSpy{}
	env.service.SetAuditRecorder(spy)
	task := taskItem("rem_task", "Morning digest")
	task.NextDueAt = env.webNow().Add(6 * time.Hour)
	env.add(task)
	due := env.stored("rem_task").NextDueAt

	rec := env.postForm("/schedule/rem_task/run", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
		t.Fatalf("run = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	if runner.runs() != 1 || runner.trigger[0] != reminders.RunTriggerManual || runner.calls[0].Prompt != taskPrompt {
		t.Fatalf("runner calls = %+v, triggers %v", runner.calls, runner.trigger)
	}

	got := env.stored("rem_task")
	if !got.NextDueAt.Equal(due) || got.Counters.Delivered != 1 {
		t.Fatalf("stored after the run = %+v, want the due time kept and the run counted", got)
	}

	events, sources := spy.recorded()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1: %+v", len(events), events)
	}

	if e := events[0]; e.Action != audit.ActionScheduleRun || e.Target != "rem_task" || e.ActorID != testAdminID ||
		e.Scope != audit.ScopeChat || e.ChatID != groupChatID || sources[0] != audit.SourceWeb {
		t.Fatalf("event = %+v, source %q", events[0], sources[0])
	}

	list := env.page("/schedule")
	mustContain(t, list, "The task run was started", "failure notice with a Retry button")
	mustNotContain(t, list, "SECRET-PROMPT")
}

// The page never says how the run went: a failed run is reported by the chat's
// failure notice, and the error text stays out of the page and the log.
func TestScheduleRunNowOfAFailingTaskShowsNoFailureText(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	runner.outcome, runner.err = "", errors.New("model exploded: SECRET-ERROR-DETAIL")
	env.add(taskItem("rem_task", "Morning digest"))

	rec := env.postForm("/schedule/rem_task/run", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
		t.Fatalf("run = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	list := env.page("/schedule")
	mustContain(t, list, "The task run was started")
	mustNotContain(t, list, "SECRET-ERROR-DETAIL", "exploded")

	if got := env.stored("rem_task"); got.Counters.Failed != 1 {
		t.Fatalf("the failed run was not counted: %+v", got)
	}
}

func TestScheduleRunNowRefusalsAreMessages(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		setup func(env *scheduleEnv)
		id    string
		want  string
	}{
		{"tasks disabled", func(env *scheduleEnv) { env.service.AttachTaskGates(nil, tasksSwitch{enabled: false}) }, "rem_task", "turned off for that chat"},
		{"no runner", func(env *scheduleEnv) { env.service.AttachTaskRunner(nil) }, "rem_task", "not ready to run tasks"},
		{"a reminder", func(*scheduleEnv) {}, "rem_reminder", "Only scheduled tasks can be run now."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env, runner := newTaskEnv(t)
			env.add(taskItem("rem_task", "Morning digest"))
			env.add(groupItem("rem_reminder", "water"))
			tc.setup(env)

			rec := env.postForm("/schedule/"+tc.id+"/run", url.Values{"confirm": {"1"}})
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
				t.Fatalf("run = %d -> %q", rec.Code, rec.Header().Get("Location"))
			}

			list := env.page("/schedule")
			mustContain(t, list, tc.want, "flash-warn")
			mustNotContain(t, list, "The task run was started")

			if runner.runs() != 0 {
				t.Fatalf("a refused run called the runner %d times", runner.runs())
			}
		})
	}
}

// A run that outlasts the page's wait goes on by itself: the page says it was
// started, and a second press is refused as busy.
func TestScheduleRunNowThatOutlastsTheWaitCarriesOn(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	env.srv.runWait = 50 * time.Millisecond
	runner.gate = make(chan struct{})
	gate := runner.gate
	spy := &auditSpy{}
	env.service.SetAuditRecorder(spy)
	env.add(taskItem("rem_task", "Morning digest"))

	rec := env.postForm("/schedule/rem_task/run", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("run = %d", rec.Code)
	}

	mustContain(t, env.page("/schedule"), "The task run was started")

	rec = env.postForm("/schedule/rem_task/run", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("second run = %d", rec.Code)
	}

	mustContain(t, env.page("/schedule"), "already running")

	if events, _ := spy.recorded(); len(events) != 1 {
		t.Fatalf("a refused second run must not be recorded: %+v", events)
	}

	close(gate)
	runner.mu.Lock()
	runner.gate = nil
	runner.mu.Unlock()

	for range 500 {
		if env.stored("rem_task").Counters.Delivered == 1 {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("the run that outlasted the wait never recorded itself")
}

// A one-shot task is stored as done while its run is in flight. The page still
// lets an admin remove it, so that a failed run does not bring it back.
func TestScheduleRemovesAOneShotWhoseRunIsInFlight(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	gate := make(chan struct{})
	runner.gate = gate
	runner.outcome, runner.err = "", errors.New("model failed")
	task := taskItem("rem_once", "One-time digest")
	task.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	task.NextDueAt = time.Now().Add(-time.Hour)
	env.add(task)

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = env.service.Run(ctx)
	}()

	waitFor := func(what string, ok func() bool) {
		t.Helper()

		for range 500 {
			if ok() {
				return
			}

			time.Sleep(10 * time.Millisecond)
		}

		t.Fatalf("timed out waiting for %s", what)
	}
	waitFor("the run", func() bool { return runner.runs() == 1 })

	body := env.page("/schedule/rem_once/remove")
	mustContain(t, body, "Remove this scheduled item?", `<a href="/schedule">Cancel</a>`,
		"The task is running now, and this run finishes. Removing it stops the task from being reopened if the run fails.")
	mustNotContain(t, body, "It will never be delivered again", "next due", "A run that is under way")

	// Only the removal is possible; the other actions stay no-ops.
	if rec := env.getPage("/schedule/rem_once/pause"); rec.Code != http.StatusSeeOther {
		t.Errorf("GET pause of a running one-shot = %d, want the no-op redirect", rec.Code)
	}

	env.postForm("/schedule/rem_once/remove", url.Values{"confirm": {"1"}})
	mustContain(t, env.page("/schedule"), "Scheduled item removed.")

	if rec := env.getPage("/schedule/rem_once/remove"); rec.Code != http.StatusSeeOther {
		t.Errorf("GET remove after the removal = %d, want the no-op redirect", rec.Code)
	}

	runner.mu.Lock()
	runner.gate = nil
	runner.mu.Unlock()
	close(gate)
	waitFor("the run to settle", func() bool { return env.service.RunningTasks() == 0 })
	cancel()
	<-stopped

	if got := env.stored("rem_once"); got.State != reminders.StateDone || got.Counters.Failed != 1 {
		t.Fatalf("stored after the failed run = %+v, want it still removed", got)
	}
}

func TestScheduleRunNowOfAnUnknownTaskIs404(t *testing.T) {
	t.Parallel()

	env, _ := newTaskEnv(t)

	if rec := env.postForm("/schedule/rem_nope/run", url.Values{"confirm": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("POST run of an unknown task = %d, want 404", rec.Code)
	}

	if rec := env.getPage("/schedule/rem_nope/run"); rec.Code != http.StatusNotFound {
		t.Errorf("GET run of an unknown task = %d, want 404", rec.Code)
	}
}

func TestScheduleRunNeedsTheCSRFTokenAndTheSameOrigin(t *testing.T) {
	t.Parallel()

	env, runner := newTaskEnv(t)
	env.add(taskItem("rem_task", "Morning digest"))
	form := url.Values{"confirm": {"1"}}

	if rec := env.post("/schedule/rem_task/run", form, withCookies(env.session)); rec.Code != http.StatusForbidden {
		t.Errorf("POST without a CSRF token = %d, want 403", rec.Code)
	}

	form.Set("csrf", env.csrf)
	if rec := env.post("/schedule/rem_task/run", form, withCookies(env.session), withHeader("Origin", "https://evil.example.test")); rec.Code != http.StatusForbidden {
		t.Errorf("POST from another origin = %d, want 403", rec.Code)
	}

	if runner.runs() != 0 {
		t.Fatalf("a refused request ran the task %d times", runner.runs())
	}
}

func TestScheduleBackLinksCarryTheFilterAndPage(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)

	for i := range 30 {
		item := groupItem("rem_"+string(rune('a'+i%26))+string(rune('a'+i/26)), "item")
		item.NextDueAt = env.webNow().Add(time.Duration(i+1) * time.Minute)
		env.add(item)
	}

	list := env.page("/schedule?status=active&page=2")
	mustContain(t, list, `href="/schedule/rem_ab?back=page%3D2%26status%3Dactive"`)

	detail := env.page("/schedule/rem_ab?back=page%3D2%26status%3Dactive")
	mustContain(t, detail,
		`href="/schedule?page=2&amp;status=active"`,
		`href="/schedule/rem_ab/pause?back=page%3D2%26status%3Dactive"`,
		`href="/schedule/rem_ab/remove?back=page%3D2%26status%3Dactive"`,
	)

	confirm := env.page("/schedule/rem_ab/remove?back=page%3D2%26status%3Dactive")
	mustContain(t, confirm, `name="back" value="page=2&amp;status=active"`, `href="/schedule/rem_ab?back=page%3D2%26status%3Dactive"`)

	rec := env.postForm("/schedule/rem_ab/remove", url.Values{"confirm": {"1"}, "back": {"page=2&status=active"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule?page=2&status=active" {
		t.Fatalf("remove = %d -> %q, want a redirect back to the filtered page", rec.Code, rec.Header().Get("Location"))
	}

	// An unconfirmed post goes back to the confirmation, still carrying it.
	rec = env.postForm("/schedule/rem_ac/remove", url.Values{"back": {"page=2&status=active"}})
	if loc := rec.Header().Get("Location"); loc != "/schedule/rem_ac/remove?back=page%3D2%26status%3Dactive" {
		t.Fatalf("unconfirmed post -> %q", loc)
	}

	// A no-op goes back to the list it came from too.
	rec = env.getPage("/schedule/rem_ab/remove?back=kind%3Dreminder")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule?kind=reminder" {
		t.Fatalf("no-op = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestScheduleBackParameterCannotLeaveTheList(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_a", "a"))

	for _, back := range []string{"https://evil.example.test/", "//evil.example.test", "next=https://evil.example.test", "chat=7300456", "status=<script>", "%zz"} {
		rec := env.postForm("/schedule/rem_a/pause", url.Values{"confirm": {"1"}, "back": {back}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("pause with back %q = %d", back, rec.Code)
		}

		if loc := rec.Header().Get("Location"); loc != "/schedule" {
			t.Errorf("back %q redirected to %q, want /schedule", back, loc)
		}

		// Put the item back for the next round.
		if rec := env.postForm("/schedule/rem_a/resume", url.Values{"confirm": {"1"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("resume = %d", rec.Code)
		}
	}
}

func TestScheduleIDShapeIsCheckedBeforeTheStore(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_a", "a"))

	long := "rem_" + strings.Repeat("a", 80)

	for _, id := range []string{"abc", "rem_", "task_a", "REM_a", "rem_a%20b", long, "rem_a;b"} {
		for _, suffix := range []string{"", "/remove", "/run"} {
			if rec := env.getPage("/schedule/" + id + suffix); rec.Code != http.StatusNotFound {
				t.Errorf("GET /schedule/%s%s = %d, want 404", id, suffix, rec.Code)
			}
		}

		if rec := env.postForm("/schedule/"+id+"/remove", url.Values{"confirm": {"1"}}); rec.Code != http.StatusNotFound {
			t.Errorf("POST /schedule/%s/remove = %d, want 404", id, rec.Code)
		}
	}

	if got := env.stored("rem_a"); got.State != reminders.StateActive {
		t.Fatalf("a request with a bad ID changed an item: %+v", got)
	}

	if body := env.getPage("/schedule/" + long).Body.String(); strings.Contains(body, long) {
		t.Error("the 404 echoes the ID it was asked for")
	}
}

func TestScheduleMarkupInItemsIsEscaped(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	markup := `<script>alert("x")</script><b onmouseover=1>`
	env.add(groupItem("rem_reminder", markup))
	task := taskItem("rem_task", markup)
	task.Prompt = markup + " prompt"
	env.add(task)

	for _, path := range []string{"/schedule", "/schedule/rem_reminder", "/schedule/rem_task", "/schedule/rem_task/run", "/schedule/rem_reminder/remove"} {
		body := env.page(path)

		if strings.Contains(body, "<script>alert") || strings.Contains(body, "<b onmouseover") {
			t.Errorf("GET %s lets markup through:\n%s", path, body)
		}

		if !strings.Contains(body, "&lt;") {
			t.Errorf("GET %s shows no escaped text", path)
		}
	}

	mustContain(t, env.page("/schedule/rem_task"), "alert(", "prompt")
}

func TestAuditViewerKnowsTheRunAction(t *testing.T) {
	t.Parallel()

	if got := auditActionLabel(audit.ActionScheduleRun); got != "Scheduled task run" {
		t.Fatalf("label = %q", got)
	}
}

// scheduleAdminStub answers RunNow with a fixed error, over the real service.
type scheduleAdminStub struct {
	ScheduleAdmin
	err error
}

func (s scheduleAdminStub) RunNow(context.Context, string, int64) (reminders.RunResult, error) {
	return reminders.RunResult{}, s.err
}

// Only a run the scheduler accepted reads as started: a wait that ended while
// the run goes on does, a context error from before the claim does not.
func TestScheduleRunNowStartedOnlyWhenTheRunWasAccepted(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		err       error
		want, not string
	}{
		{"accepted and still running", fmt.Errorf("waiting: %w: %w", reminders.ErrRunInProgress, context.DeadlineExceeded), "The task run was started", "could not be started"},
		{"deadline before the claim", context.DeadlineExceeded, "The run could not be started", "The task run was started"},
		{"cancelled before the claim", fmt.Errorf("get: %w", context.Canceled), "The run could not be started", "The task run was started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env, runner := newTaskEnv(t)
			env.add(taskItem("rem_task", "Morning digest"))
			env.srv.deps.Schedule = scheduleAdminStub{ScheduleAdmin: env.service, err: tc.err}

			rec := env.postForm("/schedule/rem_task/run", url.Values{"confirm": {"1"}})
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
				t.Fatalf("run = %d -> %q", rec.Code, rec.Header().Get("Location"))
			}

			list := env.page("/schedule")
			mustContain(t, list, tc.want)
			mustNotContain(t, list, tc.not)

			if runner.runs() != 0 {
				t.Fatalf("the stub must not run the task, ran %d", runner.runs())
			}
		})
	}
}
