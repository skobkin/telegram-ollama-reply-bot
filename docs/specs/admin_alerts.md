# Admin emergency alerts (#150)

**Status:** Accepted
**Operational sources:** #230 (§7)

## 1. Purpose

Tell the administrators in `BOT__ADMIN_IDS` about emergencies by direct message. It must work when
everything except the Telegram connection is broken: LLM backends, `historyd`, image recognition,
System One, SQLite and runtime settings.

## 2. Boundaries

- Lives in `internal/telegram/adminalert`. It must not import, directly or transitively,
  `adminconfig`, persistence, `llm`, `tooluse`, `execution`, `state`, `historyd`, `secretscrub` or
  Sentry; a test enforces this. Sentry, menu handling and secret scrubbing are injected functions.
- Sends through its own Telegram client and HTTP connection, so a dead polling connection cannot
  block alerts.
- Only positive IDs are recipients, each once. With none configured it sends nothing and logs every
  transition at WARN.

## 3. API

Sources declare typed keys and register a spec per key: kind, title, hint, grace, resolve hold and
cooldown. A key is either an incident (`Raise`/`Resolve`) or an event (`Notify`); the wrong call for
a key's kind, or an unregistered key, logs a warning and does nothing. Spec values are literal:
`ResolveHold: 0` means no hold, and sources pass `DefaultResolveHold` (2 minutes) explicitly.

- `Raise(key, fields)` opens an incident; repeating it changes nothing and keeps the original
  start. `fields.Since`, when given at the first raise, replaces the raise time as the displayed
  and scheduled start; a `fields.Since` in the future is ignored and the raise time is used.
- `Resolve(key)` closes it after the hold.
- `Notify(key)` reports a one-off event; repeats within the cooldown are combined into one later
  message with a count.
- `Snapshot()` returns the counters (incidents raised and resolved, events, sends, failed sends,
  undelivered messages) and the open incidents sorted by key, in grace or hold included. An
  incident is "notified" once at least one administrator received its opening message or a
  reminder; a send that timed out does not count.
- Hooks: `OnUndelivered(key)` (§5), `OnReminder(key, age)` at each reminder with the incident's
  age at that reminder, even with no recipients (one call when a late check passes several), and
  `OnSent(chat, message)` after each successful send.

Calls never block on Telegram and are no-ops after `Close`; `Snapshot` still answers.

## 4. Content

Titles and hints are constants. The only field is a time (since). Error text, chat content and
prompts are never passed in. Plain text without link previews, capped at 1024 characters, and run
through the secret scrubber. Event messages carry the time of the last occurrence. The first
message of a burst has no count; a trailing message (one that ends a cooldown) ends with
"(1 more time since the last message)" or "({n} more times since the last message)", so it never
repeats the previous message word for word.

## 5. Delivery

Delivery follows state rather than a queue: for every key and administrator the component
remembers which message version was last delivered and retries with backoff until the current one
arrives. An administrator who missed earlier messages gets only the current one. Delivery is at
least once: a send that timed out may have arrived, and the retry can duplicate it.

- "Resolved" goes only to administrators whose last delivered message of the key was an opening
  message or a reminder (a timed-out one counts); a delivered "resolved" settles it. This is
  tracked per key, so a pending "resolved" is still owed when a new incident of the same key
  starts. A pending "resolved" stays wanted until the next opening message of the key becomes
  wanted, so a new incident that ends inside its grace does not hide it. "Lasted" is measured to
  the `Resolve` call that started the completed hold. The message names the incidents still open,
  so the last message never suggests the bot is healthy while another key keeps it paused.
- A rate limit (429) delays that administrator for every key by `retry_after` (at most 10 minutes;
  30 seconds when absent), never by sleeping inline. A longer `retry_after` is capped, so the send
  is tried again every 10 minutes. A new message does not reset it.
- A transport failure (no Telegram answer, including the 10-second send timeout, or an HTTP 5xx
  answer, which carries no Telegram error) ends the round and delays all sends: 30 seconds
  doubling to 10 minutes, reset by any success. Other Telegram errors back off per administrator
  and key the same way; a new message resets that backoff.
- An administrator who never started the bot (403, or "chat not found") is logged once per
  message, with the hint to open a chat with the bot and press Start, and tried again silently
  every 10 minutes and at once for a new message.
- A message that reaches nobody is logged at ERROR and reported once per message through
  `OnUndelivered`: when every recipient refused it, or when it has been wanted for 5 minutes and
  no recipient has it after a probe. At the 5-minute bound one attempt is made at once, cutting
  the shared transport backoff short, and the message is reported only if nobody has it after an
  attempt that follows the bound (a transport failure counts for every key). It is never reported
  before an attempt, and an outage that ends before the bound is not reported. With no recipients
  it is never reported.

## 6. Timing

| Rule | Value |
|---|---|
| Grace before the first message | per key (`historyd.unavailable`: 2 minutes); fixed at the first raise |
| Hold before "resolved" | per key, normally 2 minutes; a new raise within it cancels the message |
| Reminders | 6 hours after the start, then every 24 hours |
| Warning about Telegram dropping updates | for keys that ask for it: a line in the opening message and every reminder, plus a reminder at 20 hours |
| Event cooldown | per key; later events give one trailing message with the count |

- Grace and hold work together against crash loops: a resolve during the grace starts the hold.
  If the grace ends while raised, the opening message is sent; if it ends during the hold,
  nothing is sent yet, and a raise during that hold sends it at once. An incident whose hold ends
  before any opening message was due ends silently. Flapping slower than grace plus hold is not
  damped (known limit).
- A reminder not later than the opening message is skipped. A reminder that falls due during a
  hold is skipped, not sent later; the schedule continues. The update-loss line says from when
  updates are lost (24 hours after the start), so the administrator learns of it before Telegram
  starts dropping them.
- The first event message is sent after the key's grace (normally 0).

State is in memory: after a bot restart, conditions that still hold are raised again. An incident
still raised at shutdown is not followed up after a restart unless its source raises it again, so
the administrators' last message about it may stay an opening message or a reminder.

`Close` treats a running resolve hold as complete (the condition is known clear), so a pending
"resolved" for the administrators owed it is due at once and sent during the drain; an incident
still raised is left alone. It gives the worker up to 3 seconds to send what was due when it was
called, without waiting for grace, cooldown, backoff or rate-limit timers, then aborts a send in
flight. An aborted send is neither a failure nor undelivered.

## 7. Sources

History service keys, registered for the remote state backend only:

| Key | Meaning |
|---|---|
| `historyd.unavailable` | The daemon cannot be reached; the bot is paused |
| `historyd.incompatible` | The daemon rejects the bot while running; the bot is paused |
| `historyd.epoch_changed` | The daemon restarted and history was lost |

Operational keys (#230), registered for every state backend (`internal/app/operational_alerts.go`):

| Key | Opens | Resolves |
|---|---|---|
| `llm.chat_failing` | 3 counted failures in a row of chat or tool-turn requests of the main service, with at least 10 minutes from the first to the latest failure | The first successful one |
| `database.failing` | One part has 3 counted failures in a row, with at least 5 minutes from the first to the latest failure | No part is failing (see below) |
| `reminders.delivery_rejected` (event, 1 hour cooldown) | Telegram refuses a reminder with 400 or 403 | - |
| `reminders.scheduler_stopped` | The reminder scheduler ended on an error while the bot is running | Only a restart |
| `search.provider_rejected` | A search provider rejects its key or has no credits left (`provider.IsDefinitiveRejection`) at runtime | That provider succeeds, or a search no longer selects it |
| `search.provider_rejected_at_boot` | The boot probe rejected a provider the same way | Only a restart |

- **Counting.** A failure less than 2 minutes after the last counted one is not counted again, so
  a burst is one failure and an alert needs 3 separate ones. A success clears its part, and also
  drops every other part whose latest failure is older than 15 minutes: that part has stopped
  running and must not hold the incident open. A part that keeps failing comes back far sooner
  (the statistics flush every 30 seconds, the reminder backoff of 5 minutes). A successful access
  check clears only itself: it reads, which can work while every write fails (a full disk).
- **Chat model.** Every origin counts. Counted failures are timeouts, transport errors (no
  answer), 5xx and 401, 402, 403 and 404. Cancellations, other answers (400, 429, a reply without
  choices) and requests that are refused before they reach the backend (no model, an unsupported
  capability) neither count nor reset the streak. Summaries, image recognition and System One do
  not count. Models can be chosen per chat, so one bad choice can raise the alert while other
  chats work. Planned downtime of the backend raises it too.
- **Database.** The parts are the save of each statistics dataset (store errors only: an encode
  error or an oversized snapshot says nothing about the database, and a clean dataset is no
  information), the chat catalog write, the access check (shared by incoming messages and
  reminders; an admin's private chat reads nothing and is not counted) and the writes of the
  reminder service (its read of one item counts only when it fails). An answer that an item is
  missing is a success. A cancellation says nothing; a deadline, also the delivery deadline of a
  reminder, is a failure. A single failed write on a quiet bot opens nothing. An open incident
  resolves only when some operation succeeds.
- **Refused reminders.** Once per reminder until it is delivered, edited or removed (kept in
  memory). Rate limits, server errors and transport failures are not reported: then Telegram may
  be unreachable and no alert would get out either. This is an event, not an incident, because a
  chat that removed the bot is retried forever.
- **Search.** A provider rejected by the boot probe is removed until the restart, hence its own
  key: it must not hide a later rejection of another provider. Other provider errors neither open
  nor resolve. A search happens only while a usable provider is selected, so with web search off
  or no provider selected `search.provider_rejected` stays open until a restart.
- None of these alerts is raised once shutdown began.

Deliberately not alerted (#230):

- Image generation and MCP servers: optional tools whose failures are already answered in the
  conversation, and they would be noisy.
- Startup failures: the process exits before alerts can be relied on, and a restarting container
  would repeat the message.
- "Polling recovered": there is nothing left to do, and while polling fails Telegram is likely
  unreachable anyway.
