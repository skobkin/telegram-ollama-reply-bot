package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/telegram/adminalert"
)

// The alert keys of the bot's own operations (docs/specs/admin_alerts.md).
// They exist for every state backend.
const (
	alertLLMChatFailing   adminalert.Key = "llm.chat_failing"
	alertDatabaseFailing  adminalert.Key = "database.failing"
	alertReminderRejected adminalert.Key = "reminders.delivery_rejected"
	alertSchedulerStopped adminalert.Key = "reminders.scheduler_stopped"
	alertSearchRejected   adminalert.Key = "search.provider_rejected"

	alertSearchRejectedAtBoot adminalert.Key = "search.provider_rejected_at_boot"
)

// The constant texts of these alerts.
const (
	llmChatFailingTitle   = "Chat model requests are failing"
	llmChatFailingHint    = "The bot may be unable to reply in some or all chats. Check that the LLM backend is running, and its URL, API key, credits and the selected chat models, per-chat ones included. Planned downtime of the backend triggers this too."
	databaseFailingTitle  = "Database operations are failing"
	databaseFailingHint   = "Settings, reminders or statistics may not be saved. Check the free disk space, the permissions of the database file and the bot's logs."
	reminderRejectedTitle = "Telegram refuses a reminder"
	reminderRejectedHint  = "For example, the chat removed the bot or the topic is gone. The bot keeps retrying: remove the reminder on the schedule page of the web admin. The log names it."
	schedulerStoppedTitle = "Reminder scheduler stopped"
	schedulerStoppedHint  = "No reminders or scheduled tasks run until the bot is restarted. Check the logs for the cause."
	searchRejectedTitle   = "A search provider rejects the bot"
	searchRejectedHint    = "Its API key was refused or its credits are used up: check the key and the account. This clears when the provider works again, at the next search after it was taken out of the provider list, or at a restart."

	searchRejectedAtBootTitle = "A search provider was rejected at start"
	searchRejectedAtBootHint  = "Its API key was refused or its credits are used up: check the key and the account, then restart the bot. The provider stays off until then."
)

// The limits of the counted incidents: failureLimit counted failures in a
// row, with the span from the first to the latest one. A failure less than
// failureSeparation after the last counted one is the same trouble and is not
// counted. A success drops the other parts that have not failed for
// failureExpiry: they have stopped running, and a part that keeps failing
// comes back far sooner (the statistics flush, the reminder backoff).
const (
	failureLimit      = 3
	failureSeparation = 2 * time.Minute
	failureExpiry     = 15 * time.Minute
	llmFailureSpan    = 10 * time.Minute
	dbFailureSpan     = 5 * time.Minute
	rejectedCooldown  = time.Hour
)

// The parts of database.failing that the app reports itself; the statistics
// datasets are "statistics:<name>", the ingress operations are named by the
// bot. The access check of the reminders shares the bot's part.
const (
	databasePartAccessCheck   = "access_check"
	databasePartReminderStore = "reminders_store"
)

func operationalAlertSpecs() []adminalert.Spec {
	incident := func(key adminalert.Key, title, hint string) adminalert.Spec {
		return adminalert.Spec{
			Key:         key,
			Kind:        adminalert.KindIncident,
			Title:       title,
			Hint:        hint,
			ResolveHold: adminalert.DefaultResolveHold,
		}
	}

	return []adminalert.Spec{
		incident(alertLLMChatFailing, llmChatFailingTitle, llmChatFailingHint),
		incident(alertDatabaseFailing, databaseFailingTitle, databaseFailingHint),
		{
			Key:      alertReminderRejected,
			Kind:     adminalert.KindEvent,
			Title:    reminderRejectedTitle,
			Hint:     reminderRejectedHint,
			Cooldown: rejectedCooldown,
		},
		incident(alertSchedulerStopped, schedulerStoppedTitle, schedulerStoppedHint),
		incident(alertSearchRejected, searchRejectedTitle, searchRejectedHint),
		incident(alertSearchRejectedAtBoot, searchRejectedAtBootTitle, searchRejectedAtBootHint),
	}
}

// searchObservable is the part of search.Router the alerts need.
type searchObservable interface {
	SetObserver(observer search.Observer)
}

// setUpAlerts registers the alerts of a deployment with a: the history service
// ones for the remote state backend only, the operational ones always. It then
// raises what the boot probe of the search providers found (rejectedAtBoot, run
// before the alerter existed) and observes the searches from now on.
func setUpAlerts(a *adminalert.Alerter, stateBackend string, searches searchObservable, rejectedAtBoot map[string]string, now func() time.Time) (*operationalAlerts, error) {
	if stateBackend == config.StateBackendRemote {
		if err := registerHistoryAlerts(a); err != nil {
			return nil, err
		}
	}
	o, err := newOperationalAlerts(a, now)
	if err != nil {
		return nil, err
	}
	o.searchRejectedAtBoot(len(rejectedAtBoot))
	searches.SetObserver(o.searchOutcome)

	return o, nil
}

// connectLLMObservers connects the request metrics of the main and the
// dedicated image service (nil when absent). The one observer slot of the main
// service also feeds the alert on a failing chat model.
func connectLLMObservers(c *statistics.Collector, alerts *operationalAlerts, main, image *llm.Service) {
	connectLLMMetrics(c, image)
	main.SetObserver(alerts.llmObserver(c))
}

// operationalAlerts turns what the bot's operations report into admin alerts.
type operationalAlerts struct {
	alerter *adminalert.Alerter
	// shuttingDown is set by beginShutdown.
	shuttingDown atomic.Bool

	chat, db *failureTracker

	// searchMu guards the search providers rejected since the boot and
	// whether their incident is open.
	searchMu       sync.Mutex
	searchRejected map[string]bool
	searchOpen     bool
}

// newOperationalAlerts registers the specs with a. now is the clock of the
// failure trackers.
func newOperationalAlerts(a *adminalert.Alerter, now func() time.Time) (*operationalAlerts, error) {
	for _, spec := range operationalAlertSpecs() {
		if err := a.Register(spec); err != nil {
			return nil, err
		}
	}

	o := &operationalAlerts{alerter: a, searchRejected: map[string]bool{}}
	tracker := func(key adminalert.Key, span time.Duration) *failureTracker {
		return &failureTracker{
			span:    span,
			now:     now,
			raise:   func() { o.raise(key) },
			resolve: func() { a.Resolve(key) },
			parts:   map[string]streak{},
		}
	}
	o.chat = tracker(alertLLMChatFailing, llmFailureSpan)
	o.db = tracker(alertDatabaseFailing, dbFailureSpan)
	o.db.readPart = databasePartAccessCheck

	return o, nil
}

// beginShutdown stops new alerts: from the shutdown signal on, failures are
// expected. It is idempotent and safe from any goroutine.
func (o *operationalAlerts) beginShutdown() {
	o.shuttingDown.Store(true)
}

func (o *operationalAlerts) raise(key adminalert.Key) {
	if !o.shuttingDown.Load() {
		o.alerter.Raise(key, adminalert.Fields{})
	}
}

// llmObserver passes every observation on to next and counts the chat and
// tool-turn ones. It is for the main service only.
func (o *operationalAlerts) llmObserver(next llm.RequestObserver) llm.RequestObserver {
	return chatFailureObserver{next: next, tracker: o.chat}
}

type chatFailureObserver struct {
	next    llm.RequestObserver
	tracker *failureTracker
}

func (c chatFailureObserver) ObserveLLM(obs statistics.LLMObservation) bool {
	if obs.Kind == statistics.LLMKindChat || obs.Kind == statistics.LLMKindToolTurn {
		switch {
		case obs.Outcome == statistics.LLMOutcomeOK:
			c.tracker.success("chat")
		case obs.BackendUnavailable:
			c.tracker.failure("chat")
		}
	}

	return c.next.ObserveLLM(obs)
}

// database records how one operation of a part ended. A cancellation says
// nothing; a deadline is a failure (a stalled database).
func (o *operationalAlerts) database(ctx context.Context, part string, err error) {
	switch {
	case errors.Is(err, context.Canceled) || (err != nil && errors.Is(ctx.Err(), context.Canceled)):
	case err == nil:
		o.db.success(part)
	default:
		o.db.failure(part)
	}
}

// reminderDeliveryRejected reports a reminder Telegram refuses for good.
func (o *operationalAlerts) reminderDeliveryRejected() {
	if !o.shuttingDown.Load() {
		o.alerter.Notify(alertReminderRejected)
	}
}

// schedulerStopped reports the reminder scheduler ending on an error. Only a
// restart starts it again, so it is never resolved.
func (o *operationalAlerts) schedulerStopped() {
	o.raise(alertSchedulerStopped)
}

// searchRejectedAtBoot reports the providers the boot probe removed. They stay
// removed until the restart, so the incident is never resolved.
func (o *operationalAlerts) searchRejectedAtBoot(count int) {
	if count > 0 {
		o.raise(alertSearchRejectedAtBoot)
	}
}

// searchOutcome is the search router's observer. A provider is rejected from a
// definitive rejection until it succeeds or a search no longer selects it;
// other errors change nothing.
func (o *operationalAlerts) searchOutcome(selected []string, name string, err error) {
	o.searchMu.Lock()
	defer o.searchMu.Unlock()
	for rejected := range o.searchRejected {
		if !slices.Contains(selected, rejected) {
			delete(o.searchRejected, rejected)
		}
	}
	switch {
	case err == nil:
		delete(o.searchRejected, name)
	case provider.IsDefinitiveRejection(err):
		o.searchRejected[name] = true
	}
	open := len(o.searchRejected) > 0
	if open == o.searchOpen {
		return
	}
	o.searchOpen = open
	if open {
		o.raise(alertSearchRejected)
	} else {
		o.alerter.Resolve(alertSearchRejected)
	}
}

// failureTracker raises an incident when a part of it has failureLimit counted
// failures in a row with at least span between the first and the latest
// failure, and resolves it once no part is failing (see the limits above). It
// calls raise and resolve only when that changes, and is safe for concurrent
// use.
type failureTracker struct {
	span    time.Duration
	now     func() time.Time
	raise   func()
	resolve func()
	// readPart names the part that only reads. Its success says nothing about
	// the other parts, which write.
	readPart string

	mu sync.Mutex
	// parts holds the failing parts only.
	parts map[string]streak
	open  bool
}

type streak struct {
	count int
	// first and counted are the first and the latest counted failure; latest
	// is the latest one, counted or not.
	first, counted, latest time.Time
}

func (t *failureTracker) failure(part string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	s := t.parts[part]
	switch {
	case s.count == 0:
		s = streak{count: 1, first: now, counted: now}
	case now.Sub(s.counted) >= failureSeparation:
		s.count++
		s.counted = now
	}
	s.latest = now
	t.parts[part] = s
	if !t.open && s.count >= failureLimit && now.Sub(s.first) >= t.span {
		t.open = true
		t.raise()
	}
}

func (t *failureTracker) success(part string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.parts, part)
	if part != t.readPart {
		now := t.now()
		for name, s := range t.parts {
			if now.Sub(s.latest) > failureExpiry {
				delete(t.parts, name)
			}
		}
	}
	if t.open && len(t.parts) == 0 {
		t.open = false
		t.resolve()
	}
}

// reminderStore reports the writes of the reminder service to database.failing.
func (o *operationalAlerts) reminderStore(store reminders.Store) reminders.Store {
	return alertingReminderStore{Store: store, alerts: o}
}

type alertingReminderStore struct {
	reminders.Store
	alerts *operationalAlerts
}

// wrote records a write. An answer about the item (missing, not reopenable)
// means the database works.
func (s alertingReminderStore) wrote(ctx context.Context, err error) {
	health := err
	if errors.Is(err, reminders.ErrReminderNotFound) || errors.Is(err, reminders.ErrNotReopenable) {
		health = nil
	}
	s.alerts.database(ctx, databasePartReminderStore, health)
}

// GetReminder counts only failures: a read that works says nothing about
// writes.
func (s alertingReminderStore) GetReminder(ctx context.Context, reminderID string) (reminders.Reminder, bool, error) {
	reminder, ok, err := s.Store.GetReminder(ctx, reminderID)
	if err != nil {
		s.alerts.database(ctx, databasePartReminderStore, err)
	}

	return reminder, ok, err
}

func (s alertingReminderStore) CreateReminder(ctx context.Context, reminder reminders.Reminder) error {
	err := s.Store.CreateReminder(ctx, reminder)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) UpdateReminderDelivery(ctx context.Context, reminderID string, deliveredAt, nextDueAt time.Time, state reminders.State) error {
	err := s.Store.UpdateReminderDelivery(ctx, reminderID, deliveredAt, nextDueAt, state)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) CancelReminder(ctx context.Context, reminderID string) error {
	err := s.Store.CancelReminder(ctx, reminderID)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) SetReminderState(ctx context.Context, reminderID string, state reminders.State, nextDueAt time.Time) error {
	err := s.Store.SetReminderState(ctx, reminderID, state, nextDueAt)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) PauseTaskForFailures(ctx context.Context, reminderID string, nextDueAt time.Time) error {
	err := s.Store.PauseTaskForFailures(ctx, reminderID, nextDueAt)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) UpdateReminder(ctx context.Context, reminder reminders.Reminder) error {
	err := s.Store.UpdateReminder(ctx, reminder)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) UpdateReminderLastDelivered(ctx context.Context, reminderID string, deliveredAt time.Time) error {
	err := s.Store.UpdateReminderLastDelivered(ctx, reminderID, deliveredAt)
	s.wrote(ctx, err)

	return err
}

func (s alertingReminderStore) RecordReminderOutcome(ctx context.Context, reminderID string, outcome reminders.Outcome, at time.Time) (reminders.Reminder, error) {
	reminder, err := s.Store.RecordReminderOutcome(ctx, reminderID, outcome, at)
	s.wrote(ctx, err)

	return reminder, err
}

func (s alertingReminderStore) ReopenOneShotTask(ctx context.Context, taskID string, state reminders.State) (reminders.Reminder, error) {
	reminder, err := s.Store.ReopenOneShotTask(ctx, taskID, state)
	s.wrote(ctx, err)

	return reminder, err
}
