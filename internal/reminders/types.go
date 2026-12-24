package reminders

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

type ScheduleType string

const (
	ScheduleTypeOneShot       ScheduleType = "one_shot"
	ScheduleTypeIntervalDays  ScheduleType = "interval_days"
	ScheduleTypeIntervalWeeks ScheduleType = "interval_weeks"
	ScheduleTypeWeekdays      ScheduleType = "weekdays"
	ScheduleTypeMonthly       ScheduleType = "monthly"
)

// Kind tells the two kinds of scheduled item apart. Both live in one table and
// ID space and share the scheduler; a reminder sends static text when due, a
// task runs a stored prompt as a model turn (#175). The zero value reads as
// KindReminder, so an item built without a kind is a reminder.
type Kind string

const (
	KindReminder Kind = "reminder"
	KindTask     Kind = "task"
)

// OrDefault returns KindReminder for the zero value and k otherwise.
func (k Kind) OrDefault() Kind {
	if k == "" {
		return KindReminder
	}

	return k
}

// Valid reports whether k is a kind the store accepts; the zero value counts
// as a reminder.
func (k Kind) Valid() bool {
	k = k.OrDefault()

	return k == KindReminder || k == KindTask
}

// Outcome is what became of one handled occurrence of a scheduled item. The
// store counts each outcome per item and remembers the latest one.
type Outcome string

const (
	// OutcomeDelivered means the item's message was posted.
	OutcomeDelivered Outcome = "delivered"
	// OutcomeSilent means a task ran and the model chose to say nothing.
	OutcomeSilent Outcome = "silent"
	// OutcomeFailed means a task run failed (error or timeout).
	OutcomeFailed Outcome = "failed"
	// OutcomeSkippedAccess means the access policy denied the chat, so the
	// occurrence was skipped.
	OutcomeSkippedAccess Outcome = "skipped_access"
	// OutcomeSkippedDisabled means scheduled tasks were disabled for the chat,
	// so the occurrence was skipped and the task kept.
	OutcomeSkippedDisabled Outcome = "skipped_disabled"
)

// Valid reports whether o is an outcome the store records.
func (o Outcome) Valid() bool {
	switch o {
	case OutcomeDelivered, OutcomeSilent, OutcomeFailed, OutcomeSkippedAccess, OutcomeSkippedDisabled:
		return true
	default:
		return false
	}
}

// Ran reports whether the outcome means the item actually ran, as opposed to
// being skipped: such outcomes also set the item's last run time.
func (o Outcome) Ran() bool {
	return o == OutcomeDelivered || o == OutcomeSilent || o == OutcomeFailed
}

// Counters count the handled occurrences of one item by outcome.
type Counters struct {
	Delivered       int
	Silent          int
	Failed          int
	SkippedAccess   int
	SkippedDisabled int
}

// State is the lifecycle state of a scheduled item. The scheduler loads every
// live state, but only StateActive items are delivered (see schedulable).
type State string

const (
	// StateActive items are delivered when due.
	StateActive State = "active"
	// StatePaused items are kept, never delivered and never advanced, until an
	// admin resumes them.
	StatePaused State = "paused"
	// StateDone items were removed or completed and never come back.
	StateDone State = "done"
	// StateFailed items are one-shot tasks whose run failed: kept so they can
	// be retried, listed and removed, but never delivered by the scheduler.
	StateFailed State = "failed"
)

// Live reports whether the state keeps the item in the scheduler's working set
// (and in the default admin list): everything except StateDone.
func (s State) Live() bool {
	return s == StateActive || s == StatePaused || s == StateFailed
}

// Valid reports whether s is a state the store accepts.
func (s State) Valid() bool {
	return s.Live() || s == StateDone
}

// schedulable is the single predicate deciding whether the scheduler may wait
// for or deliver an item. nextWait, processDue and deliverDue all use it, so an
// overdue paused item can neither make nextWait return zero (a busy loop) nor
// be delivered.
func schedulable(r Reminder) bool {
	return r.State == StateActive
}

type WeekdayMask uint8

type Schedule struct {
	Type             ScheduleType
	Timezone         string
	IntervalValue    int
	WeekdayMask      WeekdayMask
	DayOfMonth       int
	TimeOfDayMinutes int
}

// Reminder is one scheduled item, of either Kind. The name is historic: tasks
// share the type, the table and the scheduler.
type Reminder struct {
	ID    string
	Scope state.ConversationScope
	// Kind is KindReminder or KindTask; the zero value reads as a reminder.
	Kind          Kind
	CreatorUserID int64
	// Text is the message of a reminder. For a task it holds only the title,
	// so an older binary that loads the row never sees the prompt (D20c).
	Text string
	// Title and Prompt are set for tasks only; the prompt is model-written
	// instructions and is never logged or recorded in history.
	Title           string
	Prompt          string
	Schedule        Schedule
	NextDueAt       time.Time
	LastDeliveredAt time.Time
	State           State
	CreatedAt       time.Time
	UpdatedAt       time.Time

	// LastRunAt is when the item last ran (delivered, stayed silent or
	// failed); zero when it never did. Skipped occurrences do not count.
	LastRunAt time.Time
	// ConsecutiveFailures counts failed runs since the last successful one; it
	// drives the automatic pause.
	ConsecutiveFailures int
	// Counters count the handled occurrences by outcome.
	Counters Counters
	// LastOutcome and LastOutcomeAt describe the latest handled occurrence;
	// empty and zero when none was handled yet.
	LastOutcome   Outcome
	LastOutcomeAt time.Time
	// PausedByFailures marks a paused task that the scheduler paused after
	// repeated failures, as opposed to one an admin paused. Only such a task is
	// resumed by a successful manual run. Any other change of state clears it.
	PausedByFailures bool
}

// FailureStamp identifies the failed run a notice was posted for:
// "<unix seconds>.<failed count>", the second its outcome was recorded in and
// the number of failures the task has had by then. The store keeps seconds, so
// a stamp built from a fraction would never match what is read back; the
// counter keeps two failures of the same second apart. "0.0" when no outcome is
// recorded.
func (r Reminder) FailureStamp() string {
	var seconds int64
	if !r.LastOutcomeAt.IsZero() {
		seconds = r.LastOutcomeAt.Unix()
	}

	return strconv.FormatInt(seconds, 10) + "." + strconv.Itoa(r.Counters.Failed)
}

type CreateRequest struct {
	Text          string   `json:"text"`
	ScheduleType  string   `json:"schedule_type"`
	RunAt         string   `json:"run_at"`
	Timezone      string   `json:"timezone"`
	IntervalValue int      `json:"interval_value"`
	Weekdays      []string `json:"weekdays"`
	DayOfMonth    int      `json:"day_of_month"`
	TimeOfDay     string   `json:"time_of_day"`
}

// UpdateRequest changes an existing reminder. Text is optional. The schedule
// fields form one optional group: ScheduleType selects the new schedule and
// the other fields describe it exactly as in CreateRequest, so any of them
// without ScheduleType is rejected.
type UpdateRequest struct {
	Text          *string  `json:"text"`
	ScheduleType  string   `json:"schedule_type"`
	RunAt         string   `json:"run_at"`
	Timezone      string   `json:"timezone"`
	IntervalValue int      `json:"interval_value"`
	Weekdays      []string `json:"weekdays"`
	DayOfMonth    int      `json:"day_of_month"`
	TimeOfDay     string   `json:"time_of_day"`
}

// ListFilter selects reminders for ListReminders. A zero ChatID matches every
// chat. Empty States selects the live states (active, paused and failed), so
// removed and completed items are listed only when StateDone is asked for.
type ListFilter struct {
	ChatID int64
	States []State
}

// StatesOrLive returns the filter's states, or the live states when none are
// set.
func (f ListFilter) StatesOrLive() []State {
	if len(f.States) == 0 {
		return []State{StateActive, StatePaused, StateFailed}
	}

	return f.States
}

type Store interface {
	CreateReminder(ctx context.Context, reminder Reminder) error
	// ListReminders returns the matching reminders ordered by next due time and
	// ID. The scheduler loads its working set with an empty filter.
	ListReminders(ctx context.Context, filter ListFilter) ([]Reminder, error)
	GetReminder(ctx context.Context, reminderID string) (Reminder, bool, error)
	// UpdateReminderDelivery records a handled occurrence: the delivery time,
	// the next due time and the state after it (StateActive for a recurring
	// reminder, StateDone for a completed one-shot).
	UpdateReminderDelivery(ctx context.Context, reminderID string, deliveredAt time.Time, nextDueAt time.Time, state State) error
	// CancelReminder marks a reminder done, whatever its state.
	CancelReminder(ctx context.Context, reminderID string) error
	// SetReminderState moves a live reminder to a live state and sets its next
	// due time, keeping the is_active downgrade mirror in step (1 only for an
	// active reminder, never for a task). It reports ErrReminderNotFound when
	// the reminder is missing or already done, and never revives a done one.
	SetReminderState(ctx context.Context, reminderID string, state State, nextDueAt time.Time) error
	// PauseTaskForFailures pauses an item, keeping its due time, and marks it
	// as paused by failures (Reminder.PausedByFailures) in the same write. It
	// reports ErrReminderNotFound like SetReminderState. SetReminderState, the
	// way every other state change goes, clears the mark.
	PauseTaskForFailures(ctx context.Context, reminderID string, nextDueAt time.Time) error
	// UpdateReminder replaces the text, title, prompt, schedule, next due time
	// and update time of a live (active, paused or failed) item, keeping its state, and reports
	// ErrReminderNotFound when no live reminder has the ID. Creator, chat,
	// topic and delivery history are kept.
	UpdateReminder(ctx context.Context, reminder Reminder) error
	// UpdateReminderLastDelivered records a delivery without touching the
	// schedule or the active state, for a reminder changed during its delivery.
	UpdateReminderLastDelivered(ctx context.Context, reminderID string, deliveredAt time.Time) error
	// RecordReminderOutcome records one handled occurrence atomically: it
	// increments the counter of outcome, sets the last outcome and its time,
	// sets the last run time for outcomes that ran (see Outcome.Ran), and
	// updates the consecutive failure count (+1 for a failure, reset to 0 for
	// a delivery or a silent run, unchanged for a skip). It returns the row as
	// it is afterwards, so callers keep their copy in step; at must not be
	// zero. It reports ErrReminderNotFound for an unknown ID. State and
	// schedule are left alone.
	RecordReminderOutcome(ctx context.Context, reminderID string, outcome Outcome, at time.Time) (Reminder, error)
	// ReopenOneShotTask moves a finished (done) one-shot scheduled task back to
	// StateFailed or StateActive and returns the row. A one-shot task is
	// completed when it is dispatched; this is how a failed or interrupted run
	// gets it back (SetReminderState never revives a done item). It keeps the
	// due time and the task's is_active mirror at 0. It reports
	// ErrReminderNotFound for an unknown ID and ErrNotReopenable for anything
	// that is not a done one-shot task, and refuses any other target state.
	ReopenOneShotTask(ctx context.Context, taskID string, state State) (Reminder, error)
}

func (m WeekdayMask) Has(day time.Weekday) bool {
	if day < time.Sunday || day > time.Saturday {
		return false
	}

	return m&(1<<day) != 0
}

func (m *WeekdayMask) Add(day time.Weekday) {
	if day < time.Sunday || day > time.Saturday {
		return
	}

	*m |= 1 << day
}

func ParseWeekdays(values []string) (WeekdayMask, error) {
	var mask WeekdayMask
	for _, value := range values {
		day, err := parseWeekday(value)
		if err != nil {
			return 0, err
		}
		mask.Add(day)
	}
	if mask == 0 {
		return 0, fmt.Errorf("weekdays must not be empty")
	}

	return mask, nil
}

func parseWeekday(value string) (time.Weekday, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "sunday":
		return time.Sunday, nil
	case "monday":
		return time.Monday, nil
	case "tuesday":
		return time.Tuesday, nil
	case "wednesday":
		return time.Wednesday, nil
	case "thursday":
		return time.Thursday, nil
	case "friday":
		return time.Friday, nil
	case "saturday":
		return time.Saturday, nil
	default:
		return 0, fmt.Errorf("unsupported weekday %q", value)
	}
}

// ValidationError identifies a pre-storage rejection with a safe recovery explanation.
type ValidationError struct {
	Message string
	// Hint replaces the generic schedule hint of the model-facing error when
	// set, and Final marks a rejection that repeating the call cannot fix.
	Hint  string
	Final bool
}

func (e *ValidationError) Error() string { return e.Message }
