package reminders

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

var (
	ErrReminderNotFound  = errors.New("reminder not found")
	ErrReminderForbidden = errors.New("reminder access forbidden")
	// ErrReminderNoIdentity rejects a requester who is not one particular user.
	ErrReminderNoIdentity = errors.New("reminder requester has no personal identity")
)

type Sender interface {
	SendMessage(ctx context.Context, params *t.SendMessageParams) (*t.Message, error)
}

// DeliveryRecorder appends a reminder message that Telegram confirmed to the
// retained conversation history of its chat, so the model can see what the bot
// said unprompted. The bot implements it (the same method serves tool sends);
// history stays in memory only.
type DeliveryRecorder interface {
	RecordBotMessage(ctx context.Context, scope state.ConversationScope, msg state.Message)
}

// CanDeliverFunc decides whether a reminder may be delivered to a chat right
// now. A nil function allows delivery unconditionally. An error is a
// transient lookup failure: delivery fails closed for now and the occurrence
// is retried later without being marked delivered. An explicit false is a
// policy denial: nothing is sent, the occurrence is skipped, and the schedule
// advances exactly like a delivered one.
type CanDeliverFunc func(ctx context.Context, chatID int64) (bool, error)

// accessRetryBackoff spaces retries of reminders whose access check failed
// transiently, so a flaky lookup cannot busy-loop the scheduler.
const accessRetryBackoff = 5 * time.Minute

type Service struct {
	store      Store
	sender     Sender
	logger     *slog.Logger
	adminIDs   []int64
	canDeliver CanDeliverFunc
	now        func() time.Time

	mu          sync.Mutex
	reminders   map[string]Reminder
	nextAttempt map[string]time.Time
	wake        chan struct{}
	// recorder is attached after the scheduler is already running (the bot is
	// built later), so it is read and written under mu.
	recorder DeliveryRecorder
}

// AttachDeliveryRecorder wires the history recorder for delivered reminders.
// It is safe to call while the scheduler is running; nil detaches it.
func (s *Service) AttachDeliveryRecorder(recorder DeliveryRecorder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recorder = recorder
}

// recordDelivered adds a confirmed reminder message to history. Unconfirmed
// sends (no message or a non-positive message ID) record nothing.
func (s *Service) recordDelivered(ctx context.Context, reminder Reminder, sent *t.Message, text string) {
	if sent == nil || sent.MessageID <= 0 {
		return
	}

	s.mu.Lock()
	recorder := s.recorder
	s.mu.Unlock()
	if recorder == nil {
		return
	}

	createdAt := s.now()
	if sent.Date > 0 {
		createdAt = time.Unix(sent.Date, 0).UTC()
	}
	recorder.RecordBotMessage(ctx, reminder.Scope, state.Message{
		Text:      text,
		MessageID: sent.MessageID,
		CreatedAt: createdAt,
	})
}

func NewService(store Store, sender Sender, adminIDs []int64, canDeliver CanDeliverFunc, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}

	return &Service{
		store:       store,
		sender:      sender,
		logger:      logger,
		adminIDs:    append([]int64(nil), adminIDs...),
		canDeliver:  canDeliver,
		now:         func() time.Time { return time.Now().UTC() },
		reminders:   make(map[string]Reminder),
		nextAttempt: make(map[string]time.Time),
		wake:        make(chan struct{}, 1),
	}
}

func (s *Service) Run(ctx context.Context) error {
	loaded, err := s.store.LoadActiveReminders(ctx)
	if err != nil {
		return fmt.Errorf("load active reminders: %w", err)
	}

	s.mu.Lock()
	for _, reminder := range loaded {
		s.reminders[reminder.ID] = reminder
	}
	s.mu.Unlock()
	s.signalWake()

	for {
		wait := s.nextWait()
		if wait < 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-s.wake:
			}

			continue
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}

			return nil
		case <-s.wake:
			if !timer.Stop() {
				<-timer.C
			}
		case <-timer.C:
		}

		s.processDue(ctx)
	}
}

func (s *Service) ListChatReminders(ctx context.Context, chatID int64) ([]Reminder, error) {
	result, err := s.store.ListActiveReminders(ctx, chatID)
	if err != nil {
		return nil, err
	}

	slices.SortFunc(result, func(a, b Reminder) int {
		if cmp := a.NextDueAt.Compare(b.NextDueAt); cmp != 0 {
			return cmp
		}

		return strings.Compare(a.ID, b.ID)
	})

	return result, nil
}

// AddReminder stores a reminder owned by creatorUserID; zero means the
// requester has no personal identity and cannot own one.
func (s *Service) AddReminder(ctx context.Context, scope state.ConversationScope, creatorUserID int64, req CreateRequest) (Reminder, error) {
	if creatorUserID == 0 {
		return Reminder{}, ErrReminderNoIdentity
	}

	reminder, err := s.buildReminder(scope, creatorUserID, req)
	if err != nil {
		return Reminder{}, err
	}

	if err := s.store.CreateReminder(ctx, reminder); err != nil {
		return Reminder{}, err
	}

	s.mu.Lock()
	s.reminders[reminder.ID] = reminder
	s.mu.Unlock()
	s.signalWake()

	return reminder, nil
}

// RemoveReminder cancels a reminder of the request's chat for its creator or a
// bot admin. A reminder of another chat is reported as not found, so the
// answer does not reveal that it exists. Topics of one chat share reminders.
func (s *Service) RemoveReminder(ctx context.Context, scope state.ConversationScope, requesterUserID int64, reminderID string) (Reminder, error) {
	reminder, ok, err := s.store.GetReminder(ctx, reminderID)
	if err != nil {
		return Reminder{}, err
	}
	if !ok || !reminder.Active || reminder.Scope.ChatID != scope.ChatID {
		return Reminder{}, ErrReminderNotFound
	}
	if !s.CanManage(reminder, requesterUserID) {
		return Reminder{}, ErrReminderForbidden
	}
	if err := s.store.CancelReminder(ctx, reminderID); err != nil {
		return Reminder{}, err
	}

	s.mu.Lock()
	delete(s.reminders, reminderID)
	delete(s.nextAttempt, reminderID)
	s.mu.Unlock()
	s.signalWake()

	reminder.Active = false

	return reminder, nil
}

func (s *Service) nextWait() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	wait := time.Duration(-1)
	for _, reminder := range s.reminders {
		if !reminder.Active {
			continue
		}
		delta := reminder.NextDueAt.Sub(now)
		if delta < 0 {
			delta = 0
		}
		if attempt := s.nextAttempt[reminder.ID]; attempt.After(now) {
			// A transient access-check failure backs the reminder off: sleep
			// until its retry time so the loop does not spin on a due
			// reminder whose delivery keeps failing.
			if backoff := attempt.Sub(now); backoff > delta {
				delta = backoff
			}
		}
		if wait < 0 || delta < wait {
			wait = delta
		}
	}

	return wait
}

func (s *Service) processDue(ctx context.Context) {
	now := s.now()

	s.mu.Lock()
	due := make([]Reminder, 0)
	for _, reminder := range s.reminders {
		if !reminder.Active || reminder.NextDueAt.After(now) {
			continue
		}
		if s.nextAttempt[reminder.ID].After(now) {
			continue
		}
		due = append(due, reminder)
	}
	s.mu.Unlock()

	slices.SortFunc(due, func(a, b Reminder) int {
		if cmp := a.NextDueAt.Compare(b.NextDueAt); cmp != 0 {
			return cmp
		}

		return strings.Compare(a.ID, b.ID)
	})

	for _, reminder := range due {
		if err := s.deliverReminder(ctx, reminder); err != nil {
			s.logger.Error("failed to deliver reminder", "reminder_id", reminder.ID, "chat_id", reminder.Scope.ChatID, "topic_id", reminder.Scope.TopicID, "error", err)
		}
	}
}

func (s *Service) deliverReminder(ctx context.Context, reminder Reminder) error {
	_, nextDue, active, err := computeDeliveryWindow(reminder, s.now())
	if err != nil {
		return err
	}

	if s.canDeliver != nil {
		allowed, err := s.canDeliver(ctx, reminder.Scope.ChatID)
		if err != nil {
			// Transient failure: fail closed on sending, keep the occurrence
			// pending, retry after the backoff.
			s.deferAccessRetry(reminder.ID)

			return fmt.Errorf("access check: %w", err)
		}
		if !allowed {
			// Policy denial: no message is sent (no content leak), the
			// occurrence is skipped, and the schedule advances exactly as it
			// would after a delivery — mirroring downtime semantics.
			s.logger.Warn("reminder delivery denied by access policy",
				"reminder_id", reminder.ID,
				"chat_id", reminder.Scope.ChatID)

			return s.recordDelivery(ctx, reminder, s.now(), nextDue, active)
		}
	}

	params := &t.SendMessageParams{
		ChatID: tu.ID(reminder.Scope.ChatID),
		Text:   "Reminder: " + reminder.Text,
	}
	if reminder.Scope.TopicID != 0 {
		params.MessageThreadID = reminder.Scope.TopicID
	}
	sent, err := s.sender.SendMessage(ctx, params)
	if err != nil {
		return err
	}
	s.recordDelivered(ctx, reminder, sent, params.Text)

	return s.recordDelivery(ctx, reminder, s.now(), nextDue, active)
}

// recordDelivery advances the reminder state after an occurrence was handled
// (sent or skipped by policy): recurring schedules move to nextDue and
// one-shots complete.
func (s *Service) recordDelivery(ctx context.Context, reminder Reminder, deliveredAt, nextDue time.Time, active bool) error {
	if err := s.store.UpdateReminderDelivery(ctx, reminder.ID, deliveredAt, nextDue, active); err != nil {
		return err
	}

	s.mu.Lock()
	delete(s.nextAttempt, reminder.ID)
	if !active {
		delete(s.reminders, reminder.ID)
	} else {
		reminder.LastDeliveredAt = deliveredAt
		reminder.NextDueAt = nextDue
		reminder.Active = true
		reminder.UpdatedAt = deliveredAt
		s.reminders[reminder.ID] = reminder
	}
	s.mu.Unlock()
	s.signalWake()

	return nil
}

func (s *Service) deferAccessRetry(reminderID string) {
	s.mu.Lock()
	s.nextAttempt[reminderID] = s.now().Add(accessRetryBackoff)
	s.mu.Unlock()
}

func computeDeliveryWindow(reminder Reminder, now time.Time) (time.Time, time.Time, bool, error) {
	if reminder.NextDueAt.After(now) {
		return time.Time{}, time.Time{}, reminder.Active, fmt.Errorf("reminder %s is not due yet", reminder.ID)
	}

	switch reminder.Schedule.Type {
	case ScheduleTypeOneShot:
		return reminder.NextDueAt, time.Time{}, false, nil
	case ScheduleTypeIntervalDays, ScheduleTypeIntervalWeeks:
		occurrence := reminder.NextDueAt
		next := nextIntervalDue(reminder, occurrence)
		for !next.After(now) {
			occurrence = next
			next = nextIntervalDue(reminder, occurrence)
		}

		return occurrence, next, true, nil
	case ScheduleTypeWeekdays, ScheduleTypeMonthly:
		occurrence := reminder.NextDueAt
		next, err := nextCalendarDue(reminder.Schedule, occurrence)
		if err != nil {
			return time.Time{}, time.Time{}, false, err
		}
		for !next.After(now) {
			occurrence = next
			next, err = nextCalendarDue(reminder.Schedule, occurrence)
			if err != nil {
				return time.Time{}, time.Time{}, false, err
			}
		}

		return occurrence, next, true, nil
	default:
		return time.Time{}, time.Time{}, false, fmt.Errorf("unsupported schedule type %q", reminder.Schedule.Type)
	}
}

func nextIntervalDue(reminder Reminder, from time.Time) time.Time {
	switch reminder.Schedule.Type {
	case ScheduleTypeIntervalDays:
		return from.Add(time.Duration(reminder.Schedule.IntervalValue) * 24 * time.Hour)
	case ScheduleTypeIntervalWeeks:
		return from.Add(time.Duration(reminder.Schedule.IntervalValue) * 7 * 24 * time.Hour)
	default:
		return time.Time{}
	}
}

func (s *Service) buildReminder(scope state.ConversationScope, creatorUserID int64, req CreateRequest) (Reminder, error) {
	now := s.now()
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		return Reminder{}, &ValidationError{Message: "text is required"}
	}

	schedule, nextDueAt, err := buildSchedule(now, req)
	if err != nil {
		var validation *ValidationError
		if errors.As(err, &validation) {
			return Reminder{}, validation
		}

		return Reminder{}, &ValidationError{Message: scheduleValidationHint(req.ScheduleType)}
	}

	id, err := newReminderID()
	if err != nil {
		return Reminder{}, err
	}

	return Reminder{
		ID:            id,
		Scope:         scope,
		CreatorUserID: creatorUserID,
		Text:          req.Text,
		Schedule:      schedule,
		NextDueAt:     nextDueAt.UTC(),
		Active:        true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}

func buildSchedule(now time.Time, req CreateRequest) (Schedule, time.Time, error) {
	schedule := Schedule{Type: ScheduleType(strings.TrimSpace(req.ScheduleType))}

	switch schedule.Type {
	case ScheduleTypeOneShot:
		runAt, err := time.Parse(time.RFC3339, strings.TrimSpace(req.RunAt))
		if err != nil {
			return Schedule{}, time.Time{}, &ValidationError{Message: "run_at must be RFC3339 with timezone offset"}
		}
		if !runAt.After(now) {
			return Schedule{}, time.Time{}, &ValidationError{Message: "run_at must be in the future"}
		}

		return schedule, runAt.UTC(), nil
	case ScheduleTypeIntervalDays, ScheduleTypeIntervalWeeks:
		if req.IntervalValue <= 0 {
			return Schedule{}, time.Time{}, &ValidationError{Message: "interval_value must be positive"}
		}
		schedule.IntervalValue = req.IntervalValue

		runAt, err := time.Parse(time.RFC3339, strings.TrimSpace(req.RunAt))
		if err != nil {
			return Schedule{}, time.Time{}, &ValidationError{Message: "run_at must be RFC3339 with timezone offset"}
		}
		if !runAt.After(now) {
			return Schedule{}, time.Time{}, &ValidationError{Message: "run_at must be in the future"}
		}

		return schedule, runAt.UTC(), nil
	case ScheduleTypeWeekdays:
		mask, location, minutes, err := parseCalendarFields(req)
		if err != nil {
			return Schedule{}, time.Time{}, err
		}
		schedule.Timezone = location.String()
		schedule.TimeOfDayMinutes = minutes
		schedule.WeekdayMask = mask

		next, err := firstWeekdayDue(now, location, mask, minutes)
		if err != nil {
			return Schedule{}, time.Time{}, err
		}

		return schedule, next.UTC(), nil
	case ScheduleTypeMonthly:
		if req.DayOfMonth < 1 || req.DayOfMonth > 31 {
			return Schedule{}, time.Time{}, &ValidationError{Message: "day_of_month must be between 1 and 31"}
		}
		_, location, minutes, err := parseCalendarFields(req)
		if err != nil {
			return Schedule{}, time.Time{}, err
		}
		schedule.Timezone = location.String()
		schedule.TimeOfDayMinutes = minutes
		schedule.DayOfMonth = req.DayOfMonth

		next, err := firstMonthlyDue(now, location, req.DayOfMonth, minutes)
		if err != nil {
			return Schedule{}, time.Time{}, err
		}

		return schedule, next.UTC(), nil
	default:
		return Schedule{}, time.Time{}, fmt.Errorf("unsupported schedule_type %q", req.ScheduleType)
	}
}

func parseCalendarFields(req CreateRequest) (WeekdayMask, *time.Location, int, error) {
	if strings.TrimSpace(req.Timezone) == "" {
		return 0, nil, 0, &ValidationError{Message: "timezone is required for calendar schedules"}
	}
	location, err := time.LoadLocation(strings.TrimSpace(req.Timezone))
	if err != nil {
		return 0, nil, 0, &ValidationError{Message: "timezone must be a valid IANA timezone"}
	}
	minutes, err := parseTimeOfDay(strings.TrimSpace(req.TimeOfDay))
	if err != nil {
		return 0, nil, 0, err
	}
	mask, err := ParseWeekdays(req.Weekdays)
	if err != nil && ScheduleType(strings.TrimSpace(req.ScheduleType)) == ScheduleTypeWeekdays {
		return 0, nil, 0, &ValidationError{Message: "weekdays must contain valid weekday names"}
	}

	return mask, location, minutes, nil
}

func parseTimeOfDay(raw string) (int, error) {
	parsed, err := time.Parse("15:04", raw)
	if err != nil {
		return 0, &ValidationError{Message: "time_of_day must use HH:MM 24h format"}
	}

	return parsed.Hour()*60 + parsed.Minute(), nil
}

func firstWeekdayDue(now time.Time, location *time.Location, mask WeekdayMask, minutes int) (time.Time, error) {
	base := now.In(location)
	for i := 0; i < 14; i++ {
		day := base.AddDate(0, 0, i)
		if !mask.Has(day.Weekday()) {
			continue
		}
		candidate := time.Date(day.Year(), day.Month(), day.Day(), minutes/60, minutes%60, 0, 0, location)
		if candidate.After(base) {
			return candidate, nil
		}
	}

	return time.Time{}, errors.New("failed to compute next weekday schedule")
}

func firstMonthlyDue(now time.Time, location *time.Location, dayOfMonth, minutes int) (time.Time, error) {
	base := now.In(location)
	for i := 0; i < 24; i++ {
		month := base.AddDate(0, i, 0)
		candidate := monthlyOccurrence(month.Year(), month.Month(), location, dayOfMonth, minutes)
		if candidate.After(base) {
			return candidate, nil
		}
	}

	return time.Time{}, errors.New("failed to compute next monthly schedule")
}

func nextCalendarDue(schedule Schedule, from time.Time) (time.Time, error) {
	location, err := time.LoadLocation(schedule.Timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("load timezone: %w", err)
	}

	base := from.In(location).Add(time.Minute)
	switch schedule.Type {
	case ScheduleTypeWeekdays:
		return firstWeekdayDue(base, location, schedule.WeekdayMask, schedule.TimeOfDayMinutes)
	case ScheduleTypeMonthly:
		return firstMonthlyDue(base, location, schedule.DayOfMonth, schedule.TimeOfDayMinutes)
	default:
		return time.Time{}, fmt.Errorf("unsupported calendar schedule type %q", schedule.Type)
	}
}

func monthlyOccurrence(year int, month time.Month, location *time.Location, dayOfMonth, minutes int) time.Time {
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, location).Day()
	day := dayOfMonth
	if day > lastDay {
		day = lastDay
	}

	return time.Date(year, month, day, minutes/60, minutes%60, 0, 0, location)
}

// CanManage reports whether the user may cancel the reminder: its creator or a
// bot admin. Zero, a requester without a personal identity, may not.
func (s *Service) CanManage(reminder Reminder, userID int64) bool {
	if userID == 0 {
		return false
	}

	return reminder.CreatorUserID == userID || slices.Contains(s.adminIDs, userID)
}
func (s *Service) signalWake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func newReminderID() (string, error) {
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate reminder id: %w", err)
	}

	return "rem_" + hex.EncodeToString(bytes[:]), nil
}

func scheduleValidationHint(scheduleType string) string {
	switch ScheduleType(strings.TrimSpace(scheduleType)) {
	case ScheduleTypeOneShot:
		return "run_at must be a future RFC3339 timestamp with an explicit timezone offset."
	case ScheduleTypeIntervalDays, ScheduleTypeIntervalWeeks:
		return "run_at must be a future RFC3339 timestamp and interval_value must be positive."
	case ScheduleTypeWeekdays:
		return "Provide a valid IANA timezone, HH:MM time_of_day, and a nonempty list of weekday names."
	case ScheduleTypeMonthly:
		return "Provide a valid IANA timezone, HH:MM time_of_day, and day_of_month between 1 and 31."
	default:
		return "schedule_type must be one_shot, interval_days, interval_weeks, weekdays, or monthly."
	}
}
