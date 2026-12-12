# History service: bot integration and outage behaviour (#150)

**Status:** Accepted
**Related:** [storage contract](history_storage_contract.md),
[volatile history service](volatile_history_service.md), [admin alerts](admin_alerts.md)

## 1. Configuration

`STATE__BACKEND` is `memory` (default) or `remote`. Remote mode uses `STATE__REMOTE__URL` (`http`
or `https`), `STATE__REMOTE__AUTH_TOKEN` and `STATE__REMOTE__TIMEOUT`, validated at boot. A URL
with userinfo is rejected: the token is the only credential. The token and any URL password are
registered in the secret scrubber. History limits set on the bot in remote mode only produce a boot
warning: they apply in the daemon.

There is never a fallback to a local store.

## 2. Startup

The bot sends `Hello` with bounded retries.

| Outcome | Behaviour |
|---|---|
| Invalid configuration | Exit non-zero |
| Daemon rejects the bot (token or protocol) | Exit non-zero, no admin DM |
| Daemon unreachable | Start paused and raise the `historyd.unavailable` alert (not yet implemented: until the outage handling lands, exit non-zero) |

## 3. Client behaviour

- `STATE__REMOTE__TIMEOUT` bounds one operation, retries included. Running out of it is
  `ErrUnavailable`; the caller's own cancellation and deadline pass through unchanged.
- History reads, appends with a message ID, reaction calls, conversation stats and image cache reads
  retry `ErrUnavailable`, with up to three attempts. Everything else is sent once: appends without a
  message ID, remembered search URLs, resets, the summary commit, image `Set`, `Health` and `Hello`.
  For `Hello` that is per client call: startup repeats the call itself (§2).
- After `EPOCH_CHANGED` the client adopts the daemon's epoch and resends the call once, which is
  safe because the daemon rejects it before the handler runs. Never resent: the summary commit, and
  a history read of a turn that is already pinned to an epoch.
- Requests are fitted to the daemon's bounds rather than refused: long message texts, image
  descriptions and summaries are cut at a rune boundary, only the nearest three quoted messages are
  kept, long search URLs are dropped and only the newest 64 kept, and invalid UTF-8 is replaced. A
  cut message is logged at WARN. Search queries are not cut: an over-long one is `ErrInvalid`.
- Plain HTTP ignores the proxy environment, so the token and history never cross a proxy in clear
  text; HTTPS follows it. Redirects are not followed.
- `AlreadyPresent` is reported to callers only when the first attempt returned it; after a retry the
  client reports the message as appended.
- The client tracks the daemon epoch. A turn pins the epoch at ingress, but only when its ingress
  append succeeded; until the outage handling lands, a turn whose append failed is still answered.
- The turn fails closed when a later history read or summary commit sees another epoch. Writes
  ignore the pin, so a restart with no later read still delivers a reply built from one complete
  history. An in-flight summary commit from an old epoch is rejected.

## 4. Availability

States: `available`, `unavailable`, `incompatible`. The monitor leaves `available` after a failed
`Health` or several consecutive transport errors; one slow search or image cache error does not.
It offers the state, a change notification and `WaitAvailable(ctx)`. The memory backend is always
available.

`incompatible` (rejection while running) is never retried as a normal call. Recovery needs a
successful `Hello`, attempted periodically.

## 5. Update gate

While not `available` the bot consumes no Telegram updates, admin commands included.

- A forwarder sits between the long polling channel and the handler. It closes its output only when
  the source closes, so shutdown and polling failure detection keep working.
- Long polling uses no buffer, so a blocked batch stays unconfirmed and Telegram sends it again
  after a bot restart.
- After recovery the backlog is released one update at a time, each waiting until it is recorded,
  so history keeps Telegram's order.

Telegram keeps undelivered updates for 24 hours.

## 6. Write outbox

A bounded in-RAM queue of appends that could not reach the daemon. It wraps the store, so every
recording path uses it. It is never read, so it is not a second store.

- While it holds anything, all appends queue behind it. It is flushed in order before the gate
  reopens.
- Overflow drops the oldest entries, counted and logged.
- Work that depends on a recorded message (held reaction replay) runs after the entry is committed.
- It is flushed once at shutdown, within a bound. Remaining entries are lost and counted.

It serves static reminders, which are delivered on time; bot messages sent as the daemon went away;
and incoming messages already being handled, which are recorded but not answered. Remembered search
URLs are not queued.

Anything needing history reads fails closed: replies, proactive decisions, summarization, history
tools and the URL fetch policy check.

The image tools (`list_recent_images`, `analyze_image`) and the URL fetch policy first look at the
triggering message and its reply chain, which the turn already holds. When that alone answers the
call (the image or the URL is there), no store read is made and the call succeeds during an outage.
This is not fail-open: nothing is answered from partial history, only from the request itself. Any
case that needs the store fails closed.

Summarization folds at most 200 messages per read. A pass may plan a chunk of up to twice
`HistorySummaryThreshold` messages, so with a threshold above 100 a backlog beyond 200 messages is
summarized in chunks of 200, each committed on its own, within one pass (bounded by the pass's
chunk limit; the rest continues on later triggers).

Scheduled tasks (#175) wait with `WaitAvailable`, bounded by their own timeout, then use their
normal failure path.

## 7. Repeated and old messages

- A repeated delivery (`AlreadyPresent`) is treated as handled and gets no reply.
- A message older than a configurable age (admin setting, default 10 minutes) is recorded but gets
  no reply, proactive participation, link auto-summary or bot reaction. Old commands are ignored,
  including admin commands and replies to admin prompts. Callback queries are not age-checked. This
  applies to both backends.
- Message dates far in the future are logged as probable clock skew.

## 8. `/stats`

A `history` block, computed live and never persisted: backend, availability, store aggregates,
daemon uptime, epoch and epoch changes, gate time and count, outbox depth, drops, flushes and
losses, and skipped old messages. An `alerts` block comes from the alert component. The admin UI
statistics screen shows the same.

## 9. Known limitation

After a week without updates Telegram may restart `update_id`. A long-lived daemon can then reject
reaction updates for a retained message until that message leaves history.
