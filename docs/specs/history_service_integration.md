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

The bot sends `Hello` up to twice, one second apart. More attempts would only delay intake, since an
unreachable daemon does not stop the start; two still catch a bad token on a running daemon.

| Outcome | Behaviour |
|---|---|
| Invalid configuration | Exit non-zero |
| Daemon rejects the bot (token or protocol), or `Hello` fails with any other non-transient error | Exit non-zero, no admin DM |
| Daemon unreachable (only then) | Start paused (`unavailable` since the first failed attempt, logged at WARN) and raise the `historyd.unavailable` alert |

A bad token on a daemon that only comes up after the bot started never makes the bot exit: the
paused bot's first successful contact finds the rejection, the bot becomes `incompatible` and the
administrators get the `historyd.incompatible` alert. A paused start whose daemon answers within the
alert's grace sends no message.

## 3. Client behaviour

- `STATE__REMOTE__TIMEOUT` bounds one operation, retries included. Running out of it is
  `ErrUnavailable`; the caller's own cancellation and deadline pass through unchanged.
- History reads, appends with a message ID, reaction calls, conversation stats and image cache reads
  retry `ErrUnavailable`, with up to three attempts. Everything else is sent once: appends without a
  message ID, remembered tool URLs, resets, the summary commit, image `Set`, `Health` and `Hello`.
  For `Hello` that is per client call: startup repeats the call itself (§2).
- After `EPOCH_CHANGED` the client adopts the daemon's epoch and resends the call once, which is
  safe because the daemon rejects it before the handler runs. Never resent: the summary commit, and
  a history read of a turn that is already pinned to an epoch.
- Requests are fitted to the daemon's bounds rather than refused: long message texts, image
  descriptions and summaries are cut at a rune boundary, only the nearest three quoted messages are
  kept, long tool-returned URLs (search and feed results) are dropped and only the newest 64 of one
  call kept (the feed tools return at most 30 per call), and invalid UTF-8 is replaced. A cut message
  is logged at WARN. Search queries are not cut: an over-long one is `ErrInvalid`.
- Plain HTTP ignores the proxy environment, so the token and history never cross a proxy in clear
  text; HTTPS follows it. Redirects are not followed.
- `AlreadyPresent` is reported to callers only when the first attempt returned it; after a retry the
  client reports the message as appended.
- The client tracks the daemon epoch. A turn pins the epoch at ingress, but only when its ingress
  append succeeded. A message whose ingress append failed, or was queued in the outbox (§6), is not
  answered, and neither is a repeated delivery (§7).
- The turn fails closed when a later history read or summary commit sees another epoch. Writes
  ignore the pin, so a restart with no later read still delivers a reply built from one complete
  history. An in-flight summary commit from an old epoch is rejected.

## 4. Availability

States: `available`, `unavailable`, `incompatible`. The monitor leaves `available` after a failed
`Health` or several consecutive transport errors; one slow search or image cache error does not.
It offers the state, a change notification and `WaitAvailable(ctx)`. The memory backend is always
available.

`incompatible` (rejection while running) is never retried as a normal call. Recovery needs a
successful `Hello`, attempted periodically. While `incompatible`, only `Hello` is probed, so a daemon
that then goes away is not noticed: the state, and with it the `historyd.incompatible` alert ("rejects
the bot"), stays until a `Hello` succeeds, and only then does an outage show as `unavailable`. An
`incompatible` state therefore hides a later outage.

## 5. Update gate

While not `available` the bot consumes no Telegram updates, admin commands included.

- A forwarder sits between the long polling channel and the handler. It closes its output only when
  the source closes, so shutdown and polling failure detection keep working.
- Long polling uses no buffer, so a blocked batch stays unconfirmed and Telegram sends it again
  after a bot restart.
- While paused the gate does not read from Telegram at all, so nothing is confirmed. A poller that
  stops during a pause is noticed only after recovery.
- After recovery the backlog is released one update at a time, each waiting until it is recorded,
  so history keeps Telegram's order. One step waits at most 30 seconds, then the next update goes
  through. The catch-up ends at the first update dated at least 5 seconds after the reopening.
- With `HTTP__LISTEN_ADDR` set, `GET /healthz` answers `paused` (status 200) while the gate is
  closed, `unavailable` and `incompatible` alike, and `app health bot` exits 0 for it: restarting the
  bot does not end a history outage. The memory backend never pauses.

Telegram keeps undelivered updates for 24 hours.

## 6. Write outbox

A bounded in-RAM queue of appends that could not reach the daemon. It wraps the store, so every
recording path uses it. It is never read, so it is not a second store.

- An append that fails because the daemon cannot be reached is queued when it has a message ID (the
  daemon deduplicates by ID). An append without one is queued only when its request certainly never
  reached the daemon (a failed dial or name lookup); otherwise it may have been stored and is counted
  lost.
- While it holds anything, all appends queue behind it. It is flushed in order before the gate
  reopens: the gate follows the outbox, which is available only when the daemon is and the queue is
  empty.
- Reads go to the daemon while it holds entries, and see a consistent prefix: the history as of the
  moment the queue started, since everything later queues behind it, not a history with holes.
- It holds at most 1000 entries and 4 MiB. Overflow drops the oldest entries, counted and logged.
- An entry that fails 5 times within one period in which the daemon is `available` is dropped and
  counted lost, so a message the daemon never takes cannot pause the bot forever. The count starts
  over when the daemon leaves `available`, so failures at the onset of separate outages do not add
  up.
- Work that depends on a recorded message runs after the entry is committed: a reaction held for a
  queued bot message is replayed once the outbox stores that message. A replay that fails is held
  again, but it is usually lost when its 15-second hold runs out; it is not retried.
- Reaction updates are not queued. One handled as the daemon goes away is held for its message for
  15 seconds and then lost.
- The monitor and the outbox worker keep running through the shutdown drain: they end only when the
  outbox is closed and the monitor stopped after the drain, not at the shutdown signal. The worker
  may therefore store queued entries while the drain runs, and the outbox is then flushed once more
  at close, within 3 seconds, taking what is left. Remaining entries are lost and counted.
- After the shutdown signal, a pause (an edge away from `available`) is quieted, as the daemon may
  be stopping together with the bot: the app logs it at INFO instead of ERROR, with no Sentry
  message and no alert raise; the monitor's own WARN stays. A recovery still resolves an open alert.
  A daemon restart seen during the drain is still reported (WARN, Sentry message
  `historyd restarted: conversation history was reset`, `epoch_changed` alert), on purpose: once
  the bot restarts, nothing else would report that the history was reset.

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

Summarization folds at most 200 messages per read. A pass may plan a chunk of up to twice the
*Summarize after* setting, whose maximum (100) keeps a chunk within that read limit. A larger
backlog is summarized chunk by chunk, each committed on its own, within one pass (bounded by the
pass's chunk limit; the rest continues on later triggers).

Scheduled tasks (#175) wait with `WaitAvailable`, bounded by their own timeout, then use their
normal failure path.

## 7. Repeated and old messages

- A repeated delivery (`AlreadyPresent` on the first attempt) is treated as handled and gets no
  reply.
- A message older than a configurable age is recorded but gets no reply, proactive participation,
  link auto-summary or bot reaction. The global admin setting `stale_message_age` ("Skip replies to
  messages older than") takes `2m`, `5m`, `10m` (default), `30m`, `1h`, `3h` or `off`. A message
  without a date is never old. This applies to both backends.
- A proactive decision task checks the age again once it holds its chat's slot: a message can turn
  old while it waits behind the operations ahead of it (each may spend image recognition, the
  decision and the action). Such a task ends before the decision, counted as an old message and as
  lost eligibility in the interaction statistics.
- Old messages that would be handled before history are dropped unrecorded: admin commands,
  `/stats`, `/reset`, unknown commands, replies to admin prompts and shared chats sent to the admin
  menu. Old user commands (`/start`, `/help`, `/summarize` and its alias `/s`) are recorded but not
  handled. Callback queries are not age-checked.
- Message dates far in the future are logged as probable clock skew.

## 8. `/stats`

`/stats` and the admin UI Statistics screen show the general counters, then two live blocks from
one provider wired for both backends. The web admin UI's Status page (`docs/specs/web_admin.md` §8)
shows the same two blocks, from the same provider, as labelled facts. The blocks are computed on each request and never persisted:
they are not saved by the statistics persister and not part of the JSON export or the PNG reports.
They carry counters, states and error kinds only: no chat IDs, keys, text, URLs, addresses, tokens
or error text.

- `history`: `backend` (`memory` or `remote`), `availability` (`state`, `since`),
  `conversations` (`streams`, `messages`, `approx_bytes`, `stream_evictions`, `trimmed_messages`,
  `summary_commits`, `summary_rejections`) or `conversations_error`, `image_cache` (`entries`,
  `approx_bytes`, `hits`, `misses`, `evictions`) or `image_cache_error`, and
  `old_messages_skipped`. The remote backend adds `daemon` (`build_version`, `epoch` as its first
  8 characters, `uptime`, `error`, `epoch_changes`, `observed_failures`), `gate` (`closures`,
  `closed_total`, `closed_since`, `catch_up_updates`) and `outbox` (`depth`, `bytes`, `queued`,
  `flushed`, `dropped`, `lost`).
- `alerts`: `open` (each with `key`, `since`, `notified`, `resolving`; `[]` when none), `raised`,
  `resolved`, `events`, `sent`, `send_failures`, `undelivered`. Shown for both backends; with the
  memory backend `open` stays empty, as only the remote one registers alert keys.

Durations are Go duration strings rounded to the second; times are RFC 3339 in UTC and omitted when
unknown. A section that could not be read shows an error kind instead of its totals, from a fixed
set: `unavailable`, `incompatible`, `epoch_changed`, `timeout` (the 2 s display bound was reached),
`error`. The store and daemon calls run concurrently under that one 2 s deadline. While the monitor
says the daemon is not `available`, no call is made: `conversations_error`, `image_cache_error`
and the daemon `error` take that state's kind, and the rest comes from local counters.

With the daemon available, each block sends a real `Hello`. It may notice a daemon restart, which
is then counted in `epoch_changes` and raises the usual restart alert; this is intended.

`/stats` is a Telegram update, so during a pause it waits behind the update gate (§5). The block is
then seen only through a Statistics screen re-created by the admin UI (for example after an alert
message buries the menu).

The Statistics screen keeps its 3800-character budget: the interaction section is shown whole as
long as it fits the budget itself, and the JSON gets what is left, cut at a line boundary and ending
with `…`. A cut removes the end of the JSON first, which is the `alerts` block.

## 9. Known limitation

After a week without updates Telegram may restart `update_id`. A long-lived daemon can then reject
reaction updates for a retained message until that message leaves history.
