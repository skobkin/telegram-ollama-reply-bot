package reminders

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/state"

	t "github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	tu "github.com/mymmrac/telego/telegoutil"
)

var (
	ErrReminderNotFound  = errors.New("reminder not found")
	ErrReminderForbidden = errors.New("reminder access forbidden")
	// ErrReminderNoIdentity rejects a requester who is not one particular user.
	ErrReminderNoIdentity = errors.New("reminder requester has no personal identity")
	// ErrReminderBusy reports that update or removal gave up waiting for an
	// in-flight reminder delivery (or another change) because its context ended.
	// Nothing was changed. The returned error also wraps the context's error.
	ErrReminderBusy = errors.New("reminder is busy being delivered")
	// ErrNotReopenable reports that only a finished one-shot task can be
	// reopened (see Store.ReopenOneShotTask).
	ErrNotReopenable = errors.New("only a finished one-shot task can be reopened")
)

type Sender interface {
	SendMessage(ctx context.Context, params *t.SendMessageParams) (*t.Message, error)
}

// DeliveryRecorder appends a reminder message that Telegram confirmed to the
// retained conversation history of its chat, so the model can see what the bot
// said unprompted. The bot implements it (the same method serves tool sends);
// history stays volatile. The call bounds itself: it runs on its own budget for
// a confirmed send, detached from the caller's cancellation.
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

// accessRetryBackoff spaces retries of a reminder whose delivery failed
// transiently: the access check or the send failed, or the store could not
// record the outcome. A due reminder that keeps failing would otherwise be
// retried in a tight loop, since nextWait returns zero for it.
const accessRetryBackoff = 5 * time.Minute

// reminderDeliveryTimeout bounds the access check and the Telegram send of one
// reminder delivery. Telegram sends carry no deadline of their own, and the
// delivery holds the write lock, so a stalled send must end here instead of
// blocking update and remove calls indefinitely. Recording a sent reminder in
// history runs on the recorder's own bounded budget for a confirmed send (see
// DeliveryRecorder).
const reminderDeliveryTimeout = 30 * time.Second

// reminderPrefix starts the text of every delivered reminder.
const reminderPrefix = "🔔 "

type Service struct {
	store      Store
	sender     Sender
	logger     *slog.Logger
	adminIDs   []int64
	canDeliver CanDeliverFunc
	now        func() time.Time

	// writeSem serialises everything that changes a stored reminder's schedule
	// or state: the whole deliver-and-record of one due reminder, update and
	// removal. It is a one-slot semaphore rather than a mutex so that waiting
	// for it honours the caller's context (see lockWrite). It is taken before
	// mu and never while holding it.
	//
	// This lock exists because processDue delivers from a copy of the
	// reminder taken earlier and recordDelivery writes its advanced schedule
	// back, which would overwrite an update (or revive a removed recurring
	// reminder) that landed in between; recordDelivery therefore re-reads the
	// stored reminder and must never overwrite a newer schedule.
	//
	// Holding it across the Telegram send is deliberate: deliveries are already
	// sequential in processDue, so the only extra waiters are update and remove
	// calls, which wait at most one delivery instead of racing it. That wait is
	// bounded by deliveryTimeout (the send itself has no deadline) plus the
	// recorder's budget for the history record, and by the waiter's own
	// context, whichever ends first. With the remote history backend the
	// outbox queues that record while the daemon is away, so an outage does not
	// hold the lock.
	writeSem chan struct{}
	// deliveryTimeout bounds one delivery; reminderDeliveryTimeout by default.
	deliveryTimeout time.Duration

	mu          sync.Mutex
	reminders   map[string]Reminder
	nextAttempt map[string]time.Time
	// rejected holds the reminders whose send Telegram refused and that were
	// reported to onRejected; forgotten once delivered, edited or removed.
	// Both are under mu.
	rejected   map[string]struct{}
	onRejected func()
	wake       chan struct{}
	// recorder is attached after the scheduler is already running (the bot is
	// built later), so it is read and written under mu.
	recorder DeliveryRecorder
	// taskRunner, historyGate and taskSettings are attached late like the
	// recorder (see task_dispatch.go) and are read and written under mu.
	taskRunner   TaskRunner
	historyGate  HistoryGate
	taskSettings TaskSettings
	// inFlight holds the tasks whose run is under way; dispatchable keeps them
	// out of the schedule, so one task never overlaps itself. Under mu.
	inFlight map[string]runInfo
	// taskRuns tracks the run goroutines; Run waits for them when it stops. Add
	// is called under the write lock, and only while stopping is false: Run sets
	// stopping (under mu) before it waits, so no Add races the Wait.
	taskRuns sync.WaitGroup
	// lifecycle is the context Run was given; it ends when the scheduler is
	// stopped, and the runs of tasks see it end (an interruption, not a
	// failure). stopping is set once Run is winding down. Both under mu.
	lifecycle context.Context
	stopping  bool
	// drainTimeout bounds Run's wait for in-flight task runs. Under mu.
	drainTimeout time.Duration
	// failureNotifier is told about failed scheduled runs (attached late).
	failureNotifier FailureNotifier
	// lastDeferLog rate-limits the debug line about deferred tasks. Under mu.
	lastDeferLog time.Time
	// auditor receives one event per admin action that changed an item (#117);
	// nil means auditing is off. It is set once at wiring time, before Run
	// and before any admin can act, and is only read afterwards, so it needs
	// no lock.
	auditor audit.Recorder
}

// AttachDeliveryRecorder wires the history recorder for delivered reminders.
// It is safe to call while the scheduler is running; nil detaches it.
func (s *Service) AttachDeliveryRecorder(recorder DeliveryRecorder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recorder = recorder
}

// AttachDeliveryRejectedNotifier sets who is told that Telegram refused a
// reminder for good: once per reminder until it is delivered, edited or
// removed. It gets no argument, so nothing about the reminder can travel on.
func (s *Service) AttachDeliveryRejectedNotifier(notify func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRejected = notify
}

// reportRejection notifies when err is Telegram refusing the send with 400 or
// 403 (the bot was removed, the topic is gone). A rate limit, a server error
// and a transport failure say nothing about the reminder.
func (s *Service) reportRejection(reminderID string, err error) {
	var apiErr *telegoapi.Error
	if !errors.As(err, &apiErr) || (apiErr.ErrorCode != http.StatusBadRequest && apiErr.ErrorCode != http.StatusForbidden) {
		return
	}

	s.mu.Lock()
	_, seen := s.rejected[reminderID]
	s.rejected[reminderID] = struct{}{}
	notify := s.onRejected
	s.mu.Unlock()

	if !seen && notify != nil {
		notify()
	}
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
		rejected:    make(map[string]struct{}),
		inFlight:    make(map[string]runInfo),
		wake:        make(chan struct{}, 1),

		writeSem:        make(chan struct{}, 1),
		deliveryTimeout: reminderDeliveryTimeout,
		drainTimeout:    taskDrainTimeout,
	}
}

// lockWrite takes the write lock, giving up when ctx ends first. The returned
// error wraps ErrReminderBusy and the context's error; nothing was changed.
func (s *Service) lockWrite(ctx context.Context) error {
	select {
	case s.writeSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrReminderBusy, ctx.Err())
	}
}

func (s *Service) unlockWrite() { <-s.writeSem }

// Run loads the stored items and delivers them as they fall due, until ctx is
// cancelled. Scheduled task runs are asynchronous and see ctx end, which
// interrupts them; Run then waits for them to wind down, for at most the drain
// timeout (see SetTaskDrainTimeout), before it returns. A service runs once:
// the stopping flag is never reset, so after Run returns it takes no manual
// runs and cannot be started again.
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	s.lifecycle = ctx
	s.mu.Unlock()
	defer s.drainTaskRuns()

	// Paused items are loaded too: they stay in the working set so that a
	// resume after a restart finds them; schedulable keeps them out of the
	// wait and the delivery. The write lock covers the load and the fill, so a
	// Pause or AdminRemove at boot cannot be overwritten by the stale copy.
	if err := s.lockWrite(ctx); err != nil {
		// Only a cancelled context fails the lock: shutdown, like the loop below.
		return nil //nolint:nilerr // shutdown before the first load is a clean stop
	}
	loaded, err := s.store.ListReminders(ctx, ListFilter{})
	if err != nil {
		s.unlockWrite()

		return fmt.Errorf("load reminders: %w", err)
	}

	s.mu.Lock()
	for _, reminder := range loaded {
		s.reminders[reminder.ID] = reminder
	}
	s.mu.Unlock()
	s.unlockWrite()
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

// drainTaskRuns stops accepting runs and waits for the ones in flight, but not
// longer than the drain timeout: runs still going then finish on their own.
func (s *Service) drainTaskRuns() {
	s.mu.Lock()
	s.stopping = true
	timeout := s.drainTimeout
	s.mu.Unlock()

	idle := make(chan struct{})
	go func() {
		s.taskRuns.Wait()
		close(idle)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-idle:
	case <-timer.C:
		s.logger.Warn("scheduled task runs still in flight after the drain timeout", "running", s.RunningTasks(), "timeout", timeout)
	}
}

// ListChatReminders returns the live (active, paused and failed) items of one chat
// ordered by due time; State tells them apart.
func (s *Service) ListChatReminders(ctx context.Context, chatID int64) ([]Reminder, error) {
	if chatID == 0 {
		// A zero ChatID would mean "every chat" to the store.
		return nil, nil
	}
	result, err := s.store.ListReminders(ctx, ListFilter{ChatID: chatID})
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
	if err := s.lockWrite(ctx); err != nil {
		return Reminder{}, err
	}
	defer s.unlockWrite()

	reminder, err := s.manageableReminder(ctx, scope, requesterUserID, reminderID, true)
	if err != nil {
		return Reminder{}, err
	}
	if !reminder.State.Live() {
		// A one-shot task whose run is in flight: done already, so there is
		// nothing to write, only the run's settling to stop from reopening it.
		if !s.markRemovedWhileRunning(reminderID) {
			return Reminder{}, ErrReminderNotFound
		}

		return reminder, nil
	}
	if err := s.store.CancelReminder(ctx, reminderID); err != nil {
		return Reminder{}, err
	}

	s.mu.Lock()
	delete(s.reminders, reminderID)
	delete(s.nextAttempt, reminderID)
	delete(s.rejected, reminderID)
	s.mu.Unlock()
	s.signalWake()

	reminder.State = StateDone

	return reminder, nil
}

// manageableReminder loads a live (active, paused or failed) item of the request's
// chat that the requester may change. An item of another chat is reported as not found.
// With allowRunning a one-shot task whose run is in flight is returned too, in its
// stored done state: its occurrence was consumed at dispatch, and removing it is
// still possible. The caller holds writeMu.
func (s *Service) manageableReminder(ctx context.Context, scope state.ConversationScope, requesterUserID int64, reminderID string, allowRunning bool) (Reminder, error) {
	reminder, ok, err := s.store.GetReminder(ctx, reminderID)
	if err != nil {
		return Reminder{}, err
	}
	live := ok && reminder.State.Live()
	if ok && !live && allowRunning && reminder.Kind.OrDefault() == KindTask && s.taskRunning(reminderID) {
		live = true
	}
	if !ok || !live || reminder.Scope.ChatID != scope.ChatID {
		return Reminder{}, ErrReminderNotFound
	}
	if !s.CanManage(reminder, requesterUserID) {
		return Reminder{}, ErrReminderForbidden
	}

	return reminder, nil
}

// UpdateReminder changes the text and/or the schedule of a reminder of the
// request's chat for its creator or a bot admin, with the same checks as
// RemoveReminder. The topic stays as stored. A new schedule is built from
// scratch and the next due time is recomputed; without one the schedule and
// the due time are kept. All validation runs before the single store write, so
// a rejected or failed update leaves the reminder exactly as it was.
func (s *Service) UpdateReminder(ctx context.Context, scope state.ConversationScope, requesterUserID int64, reminderID string, req UpdateRequest) (Reminder, error) {
	if err := s.lockWrite(ctx); err != nil {
		return Reminder{}, err
	}
	defer s.unlockWrite()

	reminder, err := s.manageableReminder(ctx, scope, requesterUserID, reminderID, false)
	if err != nil {
		return Reminder{}, err
	}

	now := s.now()
	updated := reminder
	updated.UpdatedAt = now

	if req.Text != nil && reminder.Kind.OrDefault() == KindTask {
		// A task's text is only its title (the legacy column an older binary
		// reads, D20c) and the model's words live in the prompt; editing one
		// here would let the two drift apart. Tasks get their own edit tools
		// later; until then only the schedule can change.
		return Reminder{}, &ValidationError{Message: "text cannot be changed on a scheduled task: only its schedule can be updated."}
	}

	if req.Text != nil {
		text := strings.TrimSpace(*req.Text)
		if text == "" {
			return Reminder{}, &ValidationError{Message: "text must not be empty"}
		}
		updated.Text = text
	}

	switch {
	case strings.TrimSpace(req.ScheduleType) != "":
		schedule, nextDueAt, err := buildSchedule(now, CreateRequest{
			ScheduleType:  req.ScheduleType,
			RunAt:         req.RunAt,
			Timezone:      req.Timezone,
			IntervalValue: req.IntervalValue,
			Weekdays:      req.Weekdays,
			DayOfMonth:    req.DayOfMonth,
			TimeOfDay:     req.TimeOfDay,
		})
		if err != nil {
			var validation *ValidationError
			if errors.As(err, &validation) {
				return Reminder{}, validation
			}

			return Reminder{}, &ValidationError{Message: scheduleValidationHint(req.ScheduleType)}
		}
		updated.Schedule = schedule
		updated.NextDueAt = wholeSeconds(nextDueAt)
		if reminder.State == StateFailed {
			// A failed one-shot task is kept only for a retry. A new schedule
			// is always in the future, so it is what the retry becomes: the
			// task is active again and runs at that time. Its counters are
			// statistics and stay; the failure streak ends with its next
			// successful run, as for any task.
			updated.State = StateActive
		}
	case req.hasScheduleFields():
		return Reminder{}, &ValidationError{Message: "schedule_type is required when changing the schedule: pass the full new schedule including schedule_type, or omit the schedule fields to keep the current one."}
	case req.Text == nil:
		return Reminder{}, &ValidationError{Message: "nothing to update: provide text and/or a new schedule starting with schedule_type."}
	}

	if err := s.store.UpdateReminder(ctx, updated); err != nil {
		return Reminder{}, err
	}

	s.mu.Lock()
	s.reminders[reminderID] = updated
	delete(s.nextAttempt, reminderID)
	delete(s.rejected, reminderID)
	s.mu.Unlock()
	s.signalWake()

	return updated, nil
}

// hasScheduleFields reports whether any schedule field besides schedule_type
// is set.
func (r UpdateRequest) hasScheduleFields() bool {
	return strings.TrimSpace(r.RunAt) != "" ||
		strings.TrimSpace(r.Timezone) != "" ||
		r.IntervalValue != 0 ||
		len(r.Weekdays) > 0 ||
		r.DayOfMonth != 0 ||
		strings.TrimSpace(r.TimeOfDay) != ""
}

func (s *Service) nextWait() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	wait := time.Duration(-1)
	for _, reminder := range s.reminders {
		if !s.dispatchable(reminder) {
			continue
		}
		delta := reminder.NextDueAt.Sub(now)
		if delta < 0 {
			delta = 0
		}
		if attempt := s.nextAttempt[reminder.ID]; attempt.After(now) {
			// A failed access check or send backs the reminder off: sleep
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
		if !s.dispatchable(reminder) || reminder.NextDueAt.After(now) {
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
		if ctx.Err() != nil {
			return
		}
		if err := s.deliverDue(ctx, reminder.ID); err != nil {
			s.logger.Error("failed to deliver reminder", "reminder_id", reminder.ID, "chat_id", reminder.Scope.ChatID, "topic_id", reminder.Scope.TopicID, "error", err)
		}
	}
}

// deliverDue handles one due item under writeMu: a reminder is delivered, a
// task is dispatched to its runner (dispatchTask). The item is looked up again
// once the lock is held: the copy processDue took may predate an update or
// removal, and an item that is gone, no longer due, backing off or (a task)
// already running is left alone.
func (s *Service) deliverDue(ctx context.Context, reminderID string) error {
	if err := s.lockWrite(ctx); err != nil {
		return err
	}
	defer s.unlockWrite()

	now := s.now()
	s.mu.Lock()
	reminder, ok := s.reminders[reminderID]
	backoff := s.nextAttempt[reminderID]
	dispatchable := ok && s.dispatchable(reminder)
	s.mu.Unlock()
	if !dispatchable || reminder.NextDueAt.After(now) || backoff.After(now) {
		return nil
	}
	if reminder.Kind.OrDefault() == KindTask {
		return s.dispatchTask(ctx, reminder)
	}

	return s.deliverReminder(ctx, reminder)
}

// deliverReminder delivers one due reminder. The access check and the send
// share one deadline (deliveryTimeout) because the caller holds the write lock;
// the history recording of a sent reminder is bounded by the recorder itself.
// The store write that advances the schedule runs on the caller's context
// instead: it is local and must not fail merely because a slow send used up
// the delivery budget, which would redeliver an occurrence that was already
// sent.
func (s *Service) deliverReminder(ctx context.Context, reminder Reminder) error {
	_, nextDue, active, err := computeDeliveryWindow(reminder, s.now())
	if err != nil {
		// A schedule that cannot be computed would be retried in a tight loop.
		s.deferRetry(reminder.ID)

		return err
	}

	deliveryCtx, cancel := context.WithTimeout(ctx, s.deliveryTimeout)
	defer cancel()

	if s.canDeliver != nil {
		allowed, err := s.canDeliver(deliveryCtx, reminder.Scope.ChatID)
		if err != nil {
			// Transient failure: fail closed on sending, keep the occurrence
			// pending, retry after the backoff.
			s.deferRetry(reminder.ID)

			return fmt.Errorf("access check: %w", err)
		}
		if !allowed {
			// Policy denial: no message is sent (no content leak), the
			// occurrence is skipped, and the schedule advances exactly as it
			// would after a delivery — mirroring downtime semantics.
			s.logger.Warn("reminder delivery denied by access policy",
				"reminder_id", reminder.ID,
				"chat_id", reminder.Scope.ChatID)

			return s.recordOutcome(ctx, reminder, nextDue, active, OutcomeSkippedAccess)
		}
	}

	params := &t.SendMessageParams{
		ChatID: tu.ID(reminder.Scope.ChatID),
		Text:   reminderPrefix + reminder.Text,
		// The text is model-written: a preview would make Telegram request a
		// URL in it without a click (#226).
		LinkPreviewOptions: &t.LinkPreviewOptions{IsDisabled: true},
	}
	if reminder.Scope.TopicID != 0 {
		params.MessageThreadID = reminder.Scope.TopicID
	}
	sent, err := s.sender.SendMessage(deliveryCtx, params)
	if err != nil {
		if ctx.Err() != nil {
			// Shutdown cancelled the send: no backoff, the next run retries.
			return err
		}
		// Keep the occurrence pending and retry after the backoff instead of
		// advancing the schedule. Without the backoff a due reminder whose
		// send keeps failing (a chat that rejects the bot, a Telegram outage)
		// would be retried in a tight loop, since nextWait returns zero for
		// it.
		s.deferRetry(reminder.ID)
		s.reportRejection(reminder.ID, err)
		if errors.Is(deliveryCtx.Err(), context.DeadlineExceeded) {
			// If Telegram did deliver it after all, the retry is a duplicate,
			// which is preferred to losing the reminder.
			return fmt.Errorf("send timed out after %s: %w", s.deliveryTimeout, err)
		}

		return err
	}
	s.mu.Lock()
	delete(s.rejected, reminder.ID)
	s.mu.Unlock()
	s.recordDelivered(deliveryCtx, reminder, sent, params.Text)

	return s.recordOutcome(ctx, reminder, nextDue, active, OutcomeDelivered)
}

// recordOutcome records a handled occurrence (sent or skipped by policy) and
// counts it under outcome. When the store read or write that advances the
// schedule fails, the occurrence stays due, so it is backed off: otherwise the
// scheduler would send it again at once, and keep resending for as long as the
// store fails. The retry after the backoff may duplicate a message that was
// already sent, which is preferred to losing the reminder. Counting happens
// only once the occurrence is settled and is best-effort (see countOutcome).
func (s *Service) recordOutcome(ctx context.Context, reminder Reminder, nextDue time.Time, active bool, outcome Outcome) error {
	if err := s.recordDelivery(ctx, reminder, s.now(), nextDue, active); err != nil {
		s.deferRetry(reminder.ID)

		return fmt.Errorf("record delivery: %w", err)
	}
	s.countOutcome(ctx, reminder.ID, outcome)

	return nil
}

// recordDelivery advances the reminder state after an occurrence was handled
// (sent or skipped by policy): recurring schedules move to nextDue and
// one-shots complete. The caller holds writeMu.
//
// The reminder passed in is the copy that was delivered. The stored reminder is
// read again first: if it was cancelled or changed since (text, schedule or due
// time), only the delivery time is recorded, the newer schedule and state stay,
// and the in-memory entry is refreshed from the stored reminder.
func (s *Service) recordDelivery(ctx context.Context, reminder Reminder, deliveredAt, nextDue time.Time, active bool) error {
	stored, found, err := s.store.GetReminder(ctx, reminder.ID)
	if err != nil {
		return err
	}
	// Rows are never deleted, so a missing one is not a change to protect;
	// the plain write below matches nothing then.
	if found && (!schedulable(stored) || changedSince(stored, reminder)) {
		return s.recordDeliveryOnly(ctx, reminder.ID, stored, deliveredAt)
	}

	nextState := StateDone
	if active {
		nextState = StateActive
	}
	if err := s.store.UpdateReminderDelivery(ctx, reminder.ID, deliveredAt, nextDue, nextState); err != nil {
		return err
	}

	s.mu.Lock()
	delete(s.nextAttempt, reminder.ID)
	if !active {
		delete(s.reminders, reminder.ID)
		delete(s.rejected, reminder.ID)
	} else {
		reminder.LastDeliveredAt = deliveredAt
		reminder.NextDueAt = nextDue
		reminder.State = StateActive
		reminder.UpdatedAt = deliveredAt
		s.reminders[reminder.ID] = reminder
	}
	s.mu.Unlock()
	s.signalWake()

	return nil
}

// recordDeliveryOnly handles a delivery whose reminder changed or was
// cancelled while it was being sent: the delivery time is kept, nothing else.
func (s *Service) recordDeliveryOnly(ctx context.Context, reminderID string, stored Reminder, deliveredAt time.Time) error {
	if err := s.store.UpdateReminderLastDelivered(ctx, reminderID, deliveredAt); err != nil {
		return err
	}

	s.mu.Lock()
	delete(s.nextAttempt, reminderID)
	if stored.State.Live() {
		stored.LastDeliveredAt = deliveredAt
		s.reminders[reminderID] = stored
	} else {
		delete(s.reminders, reminderID)
		delete(s.rejected, reminderID)
	}
	s.mu.Unlock()
	s.signalWake()

	return nil
}

// changedSince reports whether the stored reminder differs from the copy that
// was delivered in what the delivery decided on. See SameDeliveryState.
func changedSince(stored, delivered Reminder) bool {
	return !SameDeliveryState(stored, delivered)
}

// SameDeliveryState reports whether two copies of an item agree on what a
// delivery decides on: text, title, prompt, schedule and due time. Title and
// prompt belong to tasks, whose run uses a snapshot taken at dispatch and whose
// occurrence advances before it starts, so the comparison never guards a task
// delivery today; it stays complete so that an edit of the prompt is a change
// exactly like an edit of a reminder's text, whoever compares next. It compares content rather
// than UpdatedAt: the store keeps whole seconds, so the in-memory stamp of a
// reminder created or delivered in this process never equals the stored one.
// Due times are compared at the store's precision for the same reason: a
// sub-second difference must never read as a change, or every delivery would
// be treated as raced and the schedule would never advance. It is exported so
// the store's tests can prove that a stored-and-reloaded reminder of every
// schedule type still compares equal to the in-memory one.
func SameDeliveryState(a, b Reminder) bool {
	return a.Text == b.Text &&
		a.Title == b.Title &&
		a.Prompt == b.Prompt &&
		a.Schedule == b.Schedule &&
		wholeSeconds(a.NextDueAt).Equal(wholeSeconds(b.NextDueAt))
}

// deferRetry backs a reminder off after a transient delivery failure (access
// check error, failed send or failed outcome write) so the scheduler does not
// spin on it.
func (s *Service) deferRetry(reminderID string) {
	s.mu.Lock()
	s.nextAttempt[reminderID] = s.now().Add(accessRetryBackoff)
	s.mu.Unlock()
}

func computeDeliveryWindow(reminder Reminder, now time.Time) (time.Time, time.Time, bool, error) {
	if reminder.NextDueAt.After(now) {
		return time.Time{}, time.Time{}, schedulable(reminder), fmt.Errorf("reminder %s is not due yet", reminder.ID)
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
		return wholeSeconds(from.Add(time.Duration(reminder.Schedule.IntervalValue) * 24 * time.Hour))
	case ScheduleTypeIntervalWeeks:
		return wholeSeconds(from.Add(time.Duration(reminder.Schedule.IntervalValue) * 7 * 24 * time.Hour))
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
		NextDueAt:     wholeSeconds(nextDueAt),
		State:         StateActive,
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

		return schedule, wholeSeconds(runAt), nil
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

		return schedule, wholeSeconds(runAt), nil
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

		return schedule, wholeSeconds(next), nil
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

		return schedule, wholeSeconds(next), nil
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
		// Step from the first of the month: a month added to the 31st would
		// overflow past a shorter month and skip it.
		month := time.Date(base.Year(), base.Month()+time.Month(i), 1, 0, 0, 0, 0, location)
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
	var next time.Time
	switch schedule.Type {
	case ScheduleTypeWeekdays:
		next, err = firstWeekdayDue(base, location, schedule.WeekdayMask, schedule.TimeOfDayMinutes)
	case ScheduleTypeMonthly:
		next, err = firstMonthlyDue(base, location, schedule.DayOfMonth, schedule.TimeOfDayMinutes)
	default:
		return time.Time{}, fmt.Errorf("unsupported calendar schedule type %q", schedule.Type)
	}
	if err != nil {
		return time.Time{}, err
	}

	return wholeSeconds(next), nil
}

// wholeSeconds is the form a due time takes everywhere: UTC with no
// sub-second part, because the store keeps whole seconds. A due time that kept
// a fraction in memory would never equal its stored copy.
func wholeSeconds(ts time.Time) time.Time {
	return ts.UTC().Truncate(time.Second)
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
