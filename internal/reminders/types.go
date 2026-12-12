package reminders

import (
	"context"
	"fmt"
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
)

// Live reports whether the state keeps the item in the scheduler's working set
// (and in the default admin list): everything except StateDone.
func (s State) Live() bool {
	return s == StateActive || s == StatePaused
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

type Reminder struct {
	ID              string
	Scope           state.ConversationScope
	CreatorUserID   int64
	Text            string
	Schedule        Schedule
	NextDueAt       time.Time
	LastDeliveredAt time.Time
	State           State
	CreatedAt       time.Time
	UpdatedAt       time.Time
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
// chat. Empty States selects the live states (active and paused), so removed
// and completed items are listed only when StateDone is asked for.
type ListFilter struct {
	ChatID int64
	States []State
}

// StatesOrLive returns the filter's states, or the live states when none are
// set.
func (f ListFilter) StatesOrLive() []State {
	if len(f.States) == 0 {
		return []State{StateActive, StatePaused}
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
	// SetReminderState moves a live reminder to state (active or paused) and
	// sets its next due time, keeping the is_active downgrade mirror in step
	// (1 only for StateActive). It reports ErrReminderNotFound when the
	// reminder is missing or already done, and never revives a done one.
	SetReminderState(ctx context.Context, reminderID string, state State, nextDueAt time.Time) error
	// UpdateReminder replaces the text, schedule, next due time and update time
	// of a live (active or paused) reminder, keeping its state, and reports
	// ErrReminderNotFound when no live reminder has the ID. Creator, chat,
	// topic and delivery history are kept.
	UpdateReminder(ctx context.Context, reminder Reminder) error
	// UpdateReminderLastDelivered records a delivery without touching the
	// schedule or the active state, for a reminder changed during its delivery.
	UpdateReminderLastDelivered(ctx context.Context, reminderID string, deliveredAt time.Time) error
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
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }
