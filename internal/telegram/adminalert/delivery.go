package adminalert

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/support/safeerr"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	tu "github.com/mymmrac/telego/telegoutil"
)

// Delivery timing (Rulings 7–9).
const (
	// sendTimeout bounds one send.
	sendTimeout = 10 * time.Second
	// retryFirst is the first wait and retryMax the cap of the doubling
	// backoffs: the shared one after a transport failure and the per
	// (recipient, key) one after other Telegram errors.
	retryFirst = 30 * time.Second
	retryMax   = 10 * time.Minute
	// rateLimitMax caps Telegram's retry_after.
	rateLimitMax = 10 * time.Minute
	// refusalRetry is how often a refusing recipient is tried again.
	refusalRetry = 10 * time.Minute
	// undeliveredAfter is how long a message version may be wanted without
	// reaching anybody before it is reported (Ruling 10).
	undeliveredAfter = 5 * time.Minute
	// closeDrain is how long Close lets the worker send what is due.
	closeDrain = 3 * time.Second
)

// refusedHint tells the operator how to fix a refusal.
const refusedHint = "the administrator must open a private chat with the bot and press Start"

// errSend is logged for a failed send in place of Telegram's error text,
// which may carry the bot token.
var errSend = errors.New("admin alert send failed")

// delivery is the state shared by all keys.
type delivery struct {
	// transportFailures counts transport failures since the last success;
	// until transportUntil nothing is sent (Ruling 8).
	transportFailures int
	transportUntil    time.Time
	// notBefore is each recipient's rate limit, across keys (Ruling 7).
	notBefore map[int64]time.Time
}

// recipient is what one administrator has received of one key.
type recipient struct {
	// delivered is the newest version sent successfully.
	delivered uint64
	// failedVersion is the version the failure fields apply to; a new
	// version resets them.
	failedVersion uint64
	failures      int
	retryAt       time.Time // zero when no per-key backoff applies
	// refusedVersion is the version whose refusal was logged (Ruling 9).
	refusedVersion uint64
}

// countFailure records a failed attempt at version and returns the number
// of failed attempts at it.
func (r *recipient) countFailure(version uint64) int {
	if r.failedVersion != version {
		r.failedVersion = version
		r.failures = 0
		r.retryAt = time.Time{}
	}
	r.failures++

	return r.failures
}

// job is one message for one administrator, as it stood when picked.
type job struct {
	key     Key
	adminID int64
	version uint64
	kind    msgKind
	text    string // before scrubbing and capping
}

// run is the delivery worker: one send at a time, the state re-read before
// each, and one timer for the earliest thing worth waking for.
func (a *Alerter) run() {
	defer close(a.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		j, wakeAt, hooks, ok := a.next(time.Now())
		a.callHooks(hooks)
		if !ok {
			return
		}
		if j != nil {
			a.deliver(j)

			continue
		}
		var fire <-chan time.Time
		if !wakeAt.IsZero() {
			timer.Reset(time.Until(wakeAt))
			fire = timer.C
		}
		select {
		case <-a.ctx.Done():
		case <-a.wake:
		case <-fire:
		}
		timer.Stop()
	}
}

// next advances every key, reports undelivered versions and picks the next
// send. With nothing to send now it returns the earliest time worth waking
// for (zero: only a call or Close can change anything). hooks are the hook
// calls to make. ok is false once the worker must stop: after the context is
// cancelled, or after Close once nothing is due.
func (a *Alerter) next(now time.Time) (j *job, wakeAt time.Time, hooks []pendingHook, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx.Err() != nil {
		return nil, time.Time{}, nil, false
	}
	now = a.clock(now)
	consider := func(t time.Time) {
		if t.After(now) && (wakeAt.IsZero() || t.Before(wakeAt)) {
			wakeAt = t
		}
	}
	for _, key := range a.order {
		consider(a.advanceKey(a.keys[key], now))
	}
	for _, key := range a.order {
		consider(a.checkUndelivered(a.keys[key], now))
	}
	hooks, a.hooks = a.hooks, nil
	for _, key := range a.order {
		e := a.keys[key]
		w := e.state.want()
		if w.kind == msgNone {
			continue
		}
		for _, id := range a.admins {
			if w.only != nil && !w.only[id] {
				continue
			}
			r := e.recipients[id]
			if r.delivered >= w.version {
				continue
			}
			if at := a.readyAt(id, r, w.version); at.After(now) {
				consider(at)

				continue
			}

			return &job{key: key, adminID: id, version: w.version, kind: w.kind, text: a.textOf(key, w)}, time.Time{}, hooks, true
		}
	}
	if a.closed {
		// Draining: what is not due now is abandoned.
		return nil, time.Time{}, hooks, false
	}

	return nil, wakeAt, hooks, true
}

// clock is now, or while Close drains the time of Close, so that the drain
// sends only what was due then. Callers hold the lock.
func (a *Alerter) clock(now time.Time) time.Time {
	if a.closed {
		return a.closedAt
	}

	return now
}

// checkUndelivered reports the key's wanted version once when it reached
// nobody (Ruling 10): there is at least one recipient and either every one
// refused it, or it has been wanted for undeliveredAfter and nobody has it
// after a probe. At that bound the probe cuts the shared transport backoff
// short so that one attempt is made at once; the version is reported only
// once an attempt was recorded after it (see record), so a version is never
// reported before an attempt and a recovered outage is not reported. It
// returns when the time bound will be reached, or zero. Callers hold the
// lock.
func (a *Alerter) checkUndelivered(e *entry, now time.Time) time.Time {
	w := e.state.cur
	if w.kind == msgNone || e.undelivered == w.version {
		return time.Time{}
	}
	var recipients, refused int
	for _, id := range a.admins {
		if w.only != nil && !w.only[id] {
			continue
		}
		r := e.recipients[id]
		if r.delivered >= w.version {
			return time.Time{}
		}
		recipients++
		if r.refusedVersion == w.version {
			refused++
		}
	}
	if recipients == 0 {
		return time.Time{}
	}
	if refused < recipients {
		if bound := w.wantedAt.Add(undeliveredAfter); bound.After(now) {
			return bound
		}
		if e.probed != w.version {
			e.probed = w.version
			if a.deliv.transportUntil.After(now) {
				a.deliv.transportUntil = now
			}

			return time.Time{}
		}
		if e.probeDone != w.version {
			return time.Time{}
		}
	}
	e.undelivered = w.version
	a.counters.Undelivered++
	key := e.state.spec.Key
	a.logger.Error("alert undelivered", "key", key, "kind", w.kind.String(), "version", w.version,
		"recipients", recipients, "refused", refused)
	if a.onUndelivered != nil {
		a.hooks = append(a.hooks, pendingHook{key: key})
	}

	return time.Time{}
}

// callHooks makes the queued hook calls, outside the lock.
func (a *Alerter) callHooks(hooks []pendingHook) {
	for _, h := range hooks {
		if h.reminder {
			a.onReminder(h.key, h.age)
		} else {
			a.onUndelivered(h.key)
		}
	}
}

// readyAt is when version may next be sent to the recipient: after the
// shared transport backoff, the recipient's rate limit and its backoff or
// refusal retry for this version.
func (a *Alerter) readyAt(id int64, r *recipient, version uint64) time.Time {
	at := a.deliv.transportUntil
	if nb := a.deliv.notBefore[id]; nb.After(at) {
		at = nb
	}
	if r.failedVersion == version && r.retryAt.After(at) {
		at = r.retryAt
	}

	return at
}

// textOf returns the text to send; a resolved text gets the titles of the
// other incidents still open, sorted by key.
func (a *Alerter) textOf(key Key, w wanted) string {
	if w.kind != msgResolved {
		return w.text
	}
	var open []string
	for _, other := range a.order {
		if other == key {
			continue
		}
		if title, ok := a.keys[other].state.openTitle(); ok {
			open = append(open, title)
		}
	}

	return withStillOpen(w.text, open)
}

// deliver sends j outside the lock and records the outcome against the
// version sent.
func (a *Alerter) deliver(j *job) {
	params := &tg.SendMessageParams{
		ChatID:             tu.ID(j.adminID),
		Text:               finish(j.text, a.scrub),
		LinkPreviewOptions: &tg.LinkPreviewOptions{IsDisabled: true},
	}
	ctx, cancel := context.WithTimeout(a.ctx, sendTimeout)
	msg, err := a.sender.SendMessage(ctx, params)
	expired := ctx.Err() != nil
	cancel()
	if err != nil && a.ctx.Err() != nil {
		// Aborted by Close: not a failure.
		return
	}
	res := classify(err, expired)

	a.mu.Lock()
	a.record(j, res, err, time.Now())
	a.mu.Unlock()
	if res.outcome == outcomeSent && a.onSent != nil && msg != nil {
		a.onSent(j.adminID, msg.MessageID)
	}
}

type outcome int

const (
	outcomeSent outcome = iota
	// outcomeTransport is any error that is not a Telegram answer,
	// including the send timeout.
	outcomeTransport
	outcomeRateLimited
	// outcomeRefused: the administrator has no chat with the bot.
	outcomeRefused
	// outcomeRejected is any other Telegram error.
	outcomeRejected
)

type sendResult struct {
	outcome outcome
	code    int           // Telegram's error code
	wait    time.Duration // the rate limit
	// ambiguous: the send timed out and may have arrived.
	ambiguous bool
}

// classify sorts a send error (Rulings 7–9). expired reports that the send
// context ran out.
func classify(err error, expired bool) sendResult {
	if err == nil {
		return sendResult{outcome: outcomeSent}
	}
	var apiErr *ta.Error
	// An answer of "ok": false without an error body yields a nil apiErr.
	if !errors.As(err, &apiErr) || apiErr == nil {
		var netErr net.Error
		timedOut := expired || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())

		return sendResult{outcome: outcomeTransport, ambiguous: timedOut}
	}
	res := sendResult{code: apiErr.ErrorCode}
	switch {
	case apiErr.ErrorCode == http.StatusTooManyRequests:
		res.outcome = outcomeRateLimited
		res.wait = retryFirst
		if p := apiErr.Parameters; p != nil && p.RetryAfter > 0 {
			res.wait = time.Duration(min(p.RetryAfter, int(rateLimitMax/time.Second))) * time.Second
		}
	case apiErr.ErrorCode == http.StatusForbidden,
		apiErr.ErrorCode == http.StatusBadRequest && strings.Contains(strings.ToLower(apiErr.Description), "chat not found"):
		res.outcome = outcomeRefused
	default:
		res.outcome = outcomeRejected
	}

	return res
}

// record applies the outcome of sending j at now. Callers hold the lock.
func (a *Alerter) record(j *job, res sendResult, err error, now time.Time) {
	e := a.keys[j.key]
	r := e.recipients[j.adminID]
	a.advanceKey(e, a.clock(now))
	if res.outcome != outcomeSent {
		a.counters.SendFailures++
	}
	// An attempt completes the probe of its version; a transport failure
	// answers the probe of every key, since nothing else is sent in that
	// round.
	if e.probed == j.version {
		e.probeDone = j.version
	}
	if res.outcome == outcomeTransport {
		for _, other := range a.keys {
			if other.probed == other.state.cur.version {
				other.probeDone = other.probed
			}
		}
	}
	attrs := []any{"key", j.key, "admin_id", j.adminID, "kind", j.kind.String(), "version", j.version}
	switch res.outcome {
	case outcomeSent:
		a.counters.Sent++
		r.delivered = max(r.delivered, j.version)
		r.failures = 0
		r.retryAt = time.Time{}
		a.deliv.transportFailures = 0
		a.deliv.transportUntil = time.Time{}
		e.state.markDelivered(j.adminID, j.version, j.kind)
		a.logger.Info("alert delivered", attrs...)
	case outcomeTransport:
		if res.ambiguous && (j.kind == msgOpen || j.kind == msgReminder) {
			// It may have arrived: owe the resolved message, keep retrying.
			e.state.markMaybeDelivered(j.adminID, j.version, j.kind)
		}
		a.deliv.transportFailures++
		wait := backoff(a.deliv.transportFailures)
		a.deliv.transportUntil = now.Add(wait)
		a.logger.Warn("alert delivery failed", append(attrs, "attempt", r.countFailure(j.version),
			"retry_in", wait, "error", safeerr.WrapTransport(errSend, err))...)
	case outcomeRateLimited:
		a.deliv.notBefore[j.adminID] = now.Add(res.wait)
		a.logger.Warn("alert delivery failed", append(attrs, "attempt", r.countFailure(j.version),
			"retry_in", res.wait, "error_code", res.code, "error", errSend)...)
	case outcomeRefused:
		r.countFailure(j.version)
		r.retryAt = now.Add(refusalRetry)
		if r.refusedVersion != j.version {
			r.refusedVersion = j.version
			a.logger.Warn("alert recipient refused", append(attrs, "error_code", res.code,
				"retry_in", refusalRetry, "hint", refusedHint, "error", errSend)...)
		}
	case outcomeRejected:
		n := r.countFailure(j.version)
		wait := backoff(n)
		r.retryAt = now.Add(wait)
		a.logger.Warn("alert delivery failed", append(attrs, "attempt", n,
			"retry_in", wait, "error_code", res.code, "error", errSend)...)
	}
}

// backoff is the wait after the n-th consecutive failure: retryFirst doubling
// up to retryMax.
func backoff(n int) time.Duration {
	d := retryFirst
	for i := 1; i < n && d < retryMax; i++ {
		d *= 2
	}

	return min(d, retryMax)
}

func (k msgKind) String() string {
	switch k {
	case msgOpen:
		return "open"
	case msgReminder:
		return "reminder"
	case msgResolved:
		return "resolved"
	case msgEvent:
		return "event"
	default:
		return "none"
	}
}
