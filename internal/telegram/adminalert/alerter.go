package adminalert

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	tg "github.com/mymmrac/telego"
)

// Sender sends one Telegram message. *telego.Bot satisfies it.
type Sender interface {
	SendMessage(ctx context.Context, params *tg.SendMessageParams) (*tg.Message, error)
}

// Config configures an Alerter. The hooks OnSent, OnReminder and
// OnUndelivered run on the delivery worker, outside the Alerter's lock: they
// must return quickly and must not panic, since sends wait for them, and they
// must not call Close, which waits for the worker. Other calls are allowed.
type Config struct {
	// Sender is required.
	Sender Sender
	// AdminIDs are the recipients; non-positive and duplicate IDs are
	// dropped. With none, nothing is sent and transitions log at WARN.
	AdminIDs []int64
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// Scrub removes secrets from every message text; nil is the identity.
	Scrub func(string) string
	// OnUndelivered reports, once per message version, a message that reached
	// nobody: every recipient refused it, or it has been wanted for 5 minutes
	// and no recipient has it. With no recipients it is never called.
	OnUndelivered func(Key)
	// OnReminder is called at each reminder with the incident's age, even
	// with no recipients.
	OnReminder func(Key, time.Duration)
	// OnSent is called after each successful send.
	OnSent func(chatID int64, messageID int)
}

// Alerter delivers admin alerts by direct message. Raise, Resolve, Notify
// and Register only update in-memory state and wake the delivery worker;
// they never wait for Telegram, and after Close they do nothing.
type Alerter struct {
	sender Sender
	admins []int64
	logger *slog.Logger
	scrub  func(string) string
	onSent func(chatID int64, messageID int)

	onUndelivered func(Key)
	onReminder    func(Key, time.Duration)

	// ctx is the alerter's own context; Close cancels it, which aborts an
	// in-flight send and stops the worker.
	ctx    context.Context
	cancel context.CancelFunc
	// wake has capacity 1; calls send to it without blocking.
	wake      chan struct{}
	done      chan struct{} // closed when the worker exits
	closeOnce sync.Once

	mu     sync.Mutex
	closed bool
	// closedAt is when Close was called; the drain sends only what was due
	// then.
	closedAt time.Time
	keys     map[Key]*entry
	order    []Key // registered keys, sorted
	deliv    delivery
	// hooks are the OnUndelivered and OnReminder calls due; the worker makes
	// them outside the lock.
	hooks    []pendingHook
	counters Counters
}

// pendingHook is one OnUndelivered (reminder false) or OnReminder call.
type pendingHook struct {
	key      Key
	reminder bool
	age      time.Duration
}

// entry is one registered key: its state machine and what each recipient
// has received of it.
type entry struct {
	state      *keyState
	recipients map[int64]*recipient
	// undelivered is the version last reported undelivered (Ruling 10).
	undelivered uint64
	// probed is the version whose probe was made at the 5-minute bound;
	// probeDone is that version once an attempt was recorded after it.
	probed, probeDone uint64
}

// New validates cfg and starts the delivery worker. It fails only for a nil
// Sender.
func New(cfg Config) (*Alerter, error) {
	if cfg.Sender == nil {
		return nil, errors.New("adminalert: nil sender")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &Alerter{
		sender:        cfg.Sender,
		admins:        recipientIDs(cfg.AdminIDs),
		logger:        logger,
		scrub:         cfg.Scrub,
		onSent:        cfg.OnSent,
		onUndelivered: cfg.OnUndelivered,
		onReminder:    cfg.OnReminder,
		ctx:           ctx,
		cancel:        cancel,
		wake:          make(chan struct{}, 1),
		done:          make(chan struct{}),
		keys:          map[Key]*entry{},
		deliv:         delivery{notBefore: map[int64]time.Time{}},
	}
	go a.run()

	return a, nil
}

// recipientIDs keeps the positive IDs, each once, in their first order.
func recipientIDs(ids []int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}

	return out
}

// Register adds a key. An invalid spec or a key registered before is an
// error; after Close it does nothing.
func (a *Alerter) Register(spec Spec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil
	}
	if err := spec.validate(); err != nil {
		return fmt.Errorf("adminalert: register: %w", err)
	}
	if _, ok := a.keys[spec.Key]; ok {
		return fmt.Errorf("adminalert: register: key %q already registered", spec.Key)
	}
	e := &entry{state: newKeyState(spec), recipients: map[int64]*recipient{}}
	for _, id := range a.admins {
		e.recipients[id] = &recipient{}
	}
	a.keys[spec.Key] = e
	i, _ := slices.BinarySearch(a.order, spec.Key)
	a.order = slices.Insert(a.order, i, spec.Key)

	return nil
}

// Raise opens an incident, or cancels its resolve hold. Repeating it changes
// nothing; the first raise's Since is kept.
func (a *Alerter) Raise(key Key, f Fields) {
	a.call(key, KindIncident, "raise", 0, func(k *keyState, now time.Time) bool { return k.raise(now, f) })
}

// Resolve closes an incident after its resolve hold.
func (a *Alerter) Resolve(key Key) {
	a.call(key, KindIncident, "resolve", 0, func(k *keyState, now time.Time) bool { return k.resolve(now) })
}

// Notify reports one occurrence of an event.
func (a *Alerter) Notify(key Key) {
	a.call(key, KindEvent, "notify", 1, func(k *keyState, now time.Time) bool { return k.notify(now) })
}

// Close makes later calls no-ops, treats a running resolve hold as complete,
// gives the worker up to closeDrain to send the messages that are due now (it
// does not wait for grace, cooldown, backoff or rate-limit timers), then
// aborts a send in flight and waits for the worker to exit. An aborted send
// is not a failure. Close is idempotent; Snapshot still answers after it.
func (a *Alerter) Close() {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		a.closedAt = time.Now()
		// The condition of an incident in its hold is known clear: its
		// resolved message is due now, not after a hold that would outlive
		// the in-memory state.
		for _, key := range a.order {
			e := a.keys[key]
			a.advanceKey(e, a.closedAt)
			before := viewOf(e.state)
			e.state.completeHold(a.closedAt)
			a.logTransitions(e.state, before, 0)
		}
		a.mu.Unlock()
		a.poke()
		drain := time.NewTimer(closeDrain)
		select {
		case <-a.done:
		case <-drain.C:
		}
		drain.Stop()
		a.cancel()
	})
	<-a.done
}

// call applies op to the key's state under the lock and wakes the worker
// when the state changed. notifies is how many occurrences op adds, for the
// event log.
func (a *Alerter) call(key Key, kind Kind, name string, notifies int, op func(*keyState, time.Time) bool) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()

		return
	}
	changed := false
	e, ok := a.keys[key]
	switch {
	case !ok:
		a.logger.Warn("alert key not registered", "key", key, "call", name)
	case e.state.spec.Kind != kind:
		a.logger.Warn("alert call does not match the key's kind", "key", key, "call", name)
	default:
		now := time.Now()
		a.advanceKey(e, now)
		before := viewOf(e.state)
		changed = op(e.state, now)
		a.logTransitions(e.state, before, notifies)
		if kind == KindEvent {
			a.counters.Events++
		}
	}
	hooks := len(a.hooks) > 0
	a.mu.Unlock()
	if changed || hooks {
		a.poke()
	}
}

// poke wakes the worker without blocking.
func (a *Alerter) poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// advanceKey applies the key's due timers, logs the transitions and queues
// the OnReminder call of a reminder that became wanted. It returns the key's
// next timer, or zero. Callers hold the lock.
func (a *Alerter) advanceKey(e *entry, now time.Time) time.Time {
	before := viewOf(e.state)
	next, reminderDue := e.state.advance(now)
	a.logTransitions(e.state, before, 0)
	if inc := e.state.inc; !reminderDue.IsZero() && inc != nil {
		age := reminderDue.Sub(inc.since)
		a.logger.Log(context.Background(), a.transitionLevel(), "alert reminder", "key", e.state.spec.Key, "age", age)
		if a.onReminder != nil {
			a.hooks = append(a.hooks, pendingHook{key: e.state.spec.Key, reminder: true, age: age})
		}
	}

	return next
}

// transitionLevel is INFO, or WARN with no recipients, since the log is then
// the only place an alert appears.
func (a *Alerter) transitionLevel() slog.Level {
	if len(a.admins) == 0 {
		return slog.LevelWarn
	}

	return slog.LevelInfo
}

// keyView is the part of a key's state that transitions are told apart by.
type keyView struct {
	inc     *incident
	raised  bool
	version uint64
	pending int
}

func viewOf(k *keyState) keyView {
	v := keyView{inc: k.inc, version: k.cur.version, pending: k.ev.pending}
	if k.inc != nil {
		v.raised = k.inc.raised
	}

	return v
}

// logTransitions logs what changed in k since before and counts raised and
// resolved incidents. Logs never carry message text; their level is
// transitionLevel.
func (a *Alerter) logTransitions(k *keyState, before keyView, notifies int) {
	level := a.transitionLevel()
	ctx := context.Background()
	key := k.spec.Key
	if prev := before.inc; prev != nil && k.inc != prev {
		a.counters.Resolved++
		a.logger.Log(ctx, level, "alert resolved", "key", key,
			"duration", prev.resolvedAt.Sub(prev.since), "silent", prev.openVersion == 0)
	}
	if inc := k.inc; inc != nil {
		switch {
		case inc != before.inc:
			a.counters.Raised++
			a.logger.Log(ctx, level, "alert raised", "key", key, "since", inc.since, "grace", k.spec.Grace)
		case before.raised && !inc.raised:
			a.logger.Log(ctx, level, "alert resolving", "key", key, "hold", k.spec.ResolveHold)
		case !before.raised && inc.raised:
			a.logger.Log(ctx, level, "alert hold cancelled", "key", key)
		}
	}
	if k.cur.version != before.version && k.cur.kind == msgEvent {
		a.logger.Log(ctx, level, "alert event", "key", key, "count", before.pending+notifies, "at", k.ev.lastAt)
	}
}
