# Admin emergency alerts (#150)

**Status:** Accepted
**Follow-up sources:** #230

## 1. Purpose

Tell the administrators in `BOT__ADMIN_IDS` about emergencies by direct message. It must work when
everything except the Telegram connection is broken: LLM backends, `historyd`, image recognition,
System One, SQLite and runtime settings.

## 2. Boundaries

- Lives in `internal/telegram/adminalert`. It must not import `adminconfig`, persistence, `llm`,
  `tooluse`, `execution` or Sentry; a test enforces this. Sentry and menu handling are injected
  hooks.
- Sends through its own Telegram client and HTTP connection, so a dead polling connection cannot
  block alerts.
- Only positive IDs are recipients. With none configured it sends nothing and still logs.

## 3. API

Sources declare typed keys and register a spec per key: title, hint, grace, resolve hold and
cooldown.

- `Raise(key, fields)` opens an incident; repeating it changes nothing.
- `Resolve(key)` closes it.
- `Notify(key, fields)` reports a one-off event; repeats within the cooldown are combined into one
  later message with a count.
- `Snapshot()` returns counters and open incidents.

Calls never block and are no-ops after `Close`.

## 4. Content

Titles and hints are constants. Fields are typed values only (since, duration, count). Error text,
chat content and prompts are never passed in. Plain text without link previews, length-capped, and
run through the secret scrubber.

## 5. Delivery

Delivery follows state rather than a queue: for every incident and administrator the component
remembers which state was last delivered and retries with backoff until the current one arrives.

- "Resolved" goes only to administrators who received the opening message.
- A rate limit delays only the affected recipient (or all, when Telegram says so), never by
  sleeping inline.
- An administrator who never started the bot is logged once and tried again at the next change.
- An incident that reaches nobody is logged and reported once through the injected hook.

## 6. Timing

| Rule | Value |
|---|---|
| Grace before the first message | per key (`historyd.unavailable`: 2 minutes) |
| Hold before "resolved" | 2 minutes; a new raise within it cancels the message |
| Reminders | after 6 hours, then daily |
| Warning about Telegram dropping updates | in a reminder past about 20 hours |

State is in memory: after a bot restart, conditions that still hold are raised again.

`Close` sends what is already due within a few seconds and abandons waits.

## 7. Sources

| Key | Meaning |
|---|---|
| `historyd.unavailable` | The daemon cannot be reached; the bot is paused |
| `historyd.incompatible` | The daemon rejects the bot while running; the bot is paused |
| `historyd.epoch_changed` | The daemon restarted and history was lost |
