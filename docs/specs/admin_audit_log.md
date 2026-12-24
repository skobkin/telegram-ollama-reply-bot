# Administrative audit log (#117)

Status: implemented. A persistent, read-only record of who changed which administrative setting, access rule or dataset,
when, and from which interface. The viewer is a web admin page only; there is no Telegram screen for it (#243 is closed
as a duplicate of this work).

## 1. Decisions

- **Durable operator data.** The log is written to SQLite (table `admin_audit_log`, schema v22) and survives restarts.
  That is the point of an audit log, so it is an explicit exception to the volatile conversational state of
  `AGENTS.md` ("Privacy And State"), like the sticker catalog: only administrators act, so it holds administrator
  actions and nothing about chat participants beyond the chat ID an action applies to. It never holds chat history,
  message text, prompt bodies, credentials or endpoint URLs.
- **In the application layer.** Services record the changes (`internal/adminconfig`, `internal/reminders`, `internal/stickers`), the web layer
  records the few actions it performs itself (statistics resets, backup exports) and `internal/adminui` records the
  Telegram menu's statistics resets. A write made from the Telegram menu and the same write made from the web UI
  therefore produce the same record, and a future interface needs no extra code. The interface is carried by the
  context (`audit.WithSource`): the web server's authenticated handler wrapper sets `web`, the Telegram admin UI adapter
  sets `telegram`, and a record whose entry point set nothing is stored as `unknown` instead of being dropped.
- **Best-effort (D14).** A record is written after the change succeeded, while the service's write lock is still held, so
  the order of records is the order of commits. A failed audit write never undoes or fails the change: it is logged at
  Error with the action and a fixed reason word (`disk_full`, `database_locked`, ...), never a value, an actor or the
  raw error text. The write uses a context detached from the request's cancellation and deadline, bounded by its own
  5-second timeout, so a client that disconnects right after the change does not drop its record. The failure is also
  reported to Sentry, as an `audit.RecordFailure` whose message is only `audit record failed: action=<a> reason=<r>`;
  it does not wrap the underlying error, whose text could echo values. A canceled write is logged but not reported; the
  write's own 5-second timeout (a database blocked behind the single connection) is reported. The audit service sends the report through an injected function (`SetFailureReporter`, wired to
  `errreport.Capture`), so `internal/audit` has no Sentry dependency.
- **No-op writes are not audited (D14a).** Audited writes read the stored value first, under the lock. A write equal to
  the stored value is skipped entirely: no store write, no `updated_by` change and no event. Visible effects:
  - the settings change hook does not fire for an unchanged value;
  - adding a chat to the allowlist that is already on it keeps the original `added_by`;
  - clearing every override of a chat can leave an empty override row behind (the reset is skipped only when there is
    nothing to clear);
  - enabling an enabled sticker set, or disabling a disabled one, writes and records nothing; a sticker template
    import that changes nothing is still committed (it refreshes file IDs and sync times) but not recorded;
  - a configuration import (`backup.import`) is the exception: it is an explicit, confirmed action and is recorded even
    for a snapshot identical to the current configuration.
- **Values (D15).** The canonical value is stored cut to 256 characters (an ellipsis marks the cut). Prompt templates and
  multiline fields (the decision instructions) store only `sha256:<first 12 hex>, <N> bytes, <M> lines` for the old and
  new value, so two records can be compared without the text being kept. `Record` applies the same rule as a last guard
  to any value that contains a line break.
- **Administrator identity.** The record keeps the administrator's Telegram user ID, only so the viewer can name them. It
  is never logged and never rendered; the viewer shows a display name (section 5).

## 2. Record

| Field | Meaning |
|---|---|
| `id` | Autoincrement; orders records and is the paging key. |
| `at` | When it was recorded, UTC. |
| `actor_id` | The administrator's user ID (never displayed). |
| `source` | `web`, `telegram` or `unknown`. |
| `action` | The action code (section 3). |
| `scope`, `chat_id` | `global` with chat ID 0, or `chat` with the chat the action applies to. |
| `target` | The field, prompt feature, dataset or item ID. |
| `old_value`, `new_value` | Shortened canonical values or fingerprints. |
| `detail` | Counts and similar context; never chat or prompt text. |

Indexes: the primary key (keyset paging) and `(chat_id, id)` for the per-chat filter. The action set is open: later
stages add codes (scheduled-item runs).

## 3. What is recorded per action

| Action | Scope | Target | Values and detail |
|---|---|---|---|
| `setting.set`, `setting.clear` | global | field name | old and new value; a multiline field as a fingerprint |
| `chat.override.set`, `chat.override.clear` | chat | field name | old and new value; empty means "no override" |
| `chat.reset.settings`, `chat.reset.all` | chat | — | detail `overrides cleared: N`; nothing is recorded when there was nothing to clear |
| `prompt.set`, `prompt.reset` | global or chat | prompt feature | fingerprints of the old and new text; a reset has no new value |
| `access.policy` | global | `access_policy` | old and new policy |
| `access.allowlist.add`, `access.allowlist.remove` | chat | `allowlist` | — |
| `backup.import` | global | `configuration` | detail `global fields changed: N; snapshot holds A chats with overrides, B prompts, C allowlist entries, D custom profiles`: N counts what changed, the rest are totals in the file |
| `backup.export` | global | `configuration` | detail `encrypted: yes\|no` |
| `stats.reset` | global | dataset (`interaction`, `tools`, `general`, `llm`) | — |
| `profile.create`, `profile.update`, `profile.delete` | global | profile ID (`custom:` and 8 hex digits) | compact summary `name; react on, reply off; thresholds 0.35/0.45`: new only on create, old and new on update, old only on delete; an update that changes nothing records nothing |
| `schedule.pause`, `schedule.resume`, `schedule.remove` | chat (the item's chat) | item ID | no item text; only when the action changed the item |
| `schedule.run` | chat (the task's chat) | item ID | a scheduled task started now by a bot administrator: run-now on the web schedule page or the Retry button of a failure notice (`source` `web` or `telegram`); no task text or prompt; recorded when the run is accepted, so a refused run (busy, tasks disabled, history unavailable) records nothing. A creator who is not an administrator and presses Retry on their own task is not audited (the owner acting on their own task, like removing it through the model), and runs started by the schedule are not recorded |
| `sticker.import` | global | set name | detail `added: N, updated: N, reset: N, forgotten: N, no longer in Telegram: N`; recorded only for a new set or when a sticker was added, forgotten, or changed in ID, description, tags, enabled or availability (an import that only brings back a sticker is recorded although no counter shows it) |
| `sticker.set.enable`, `sticker.set.disable` | global | set name | — |
| `sticker.set.remove` | global | set name | detail `stickers: N` |
| `sticker.entry.update` | global | `<set>/<semantic ID>` (the new ID, else the old one, else `#<position>`) | old and new value list only the fields that changed, as `id <id or none>; on\|off; description <text or none>; tags <a, b or none>`, shortened like any value, so a description changed alone is kept whole; a save that changes nothing records nothing. No file ID or emoji is recorded for any sticker action |

A settings save that changes several fields records one event per changed field. The secrets of the deployment (tokens,
keys, endpoints) are not runtime settings and never pass through the log.

## 4. Retention (D16)

The runtime setting `audit_retention_days` (global, integer 0-3650, default 180, 0 keeps everything) is edited like any
runtime setting, in the admin menu (System) and on the web global settings page. The application prunes records older
than that many days at start and once a day; an event exactly that old is kept. A failed prune is logged and retried
at the next run. The migration starts the log empty and with the default, so nothing existing is pruned. See
`docs/specs/runtime_settings.md`.

## 5. Viewer

`GET /audit` in the web admin UI (`docs/specs/web_admin.md`, "Audit log"); read-only, newest first, 50 records per page
with keyset paging (`before=<id>`).

- **Who** is shown as the name of the administrator's private chat in the chat catalog (display name, else
  `@username`, else the chat title), else "Administrator #N" (their 1-based position in `BOT__ADMIN_IDS`), else "Former
  administrator". The administrator filter lists the configured administrators by those labels and is keyed by the
  position. No administrator ID appears in the HTML, in a filter value or in a link (group chat IDs do appear in the
  chat filter and in chat links, as on the Chats pages).
- **Chat** is "Global", a group chat by its catalog name (linked to its page; `chat <id>` when unknown), or "Private
  chat" for a positive chat ID, which is never named, numbered or linked. The chat filter offers "Global" and the
  catalog's group chats.
- **Action** is a grouped select (settings, chat overrides, prompts, access, backup, profiles, stickers, statistics, schedule, with the run of a scheduled task among the schedule actions).
  A sticker set record has the target "Sticker set <name>", an edit of one sticker "Sticker <set>/<sticker>".
- **Change** shows a setting by its label and its values as the settings pages show them; an unset chat override reads
  "not set (inherited)". A profile change (`profile.create`, `profile.update`, `profile.delete`) has the target
  "Interaction profile", never the stored `custom:` ID, and shows the compact summaries as old and new value (they
  carry the profile's name). Fingerprints and detail text are shown as stored.
- Malformed filter values and cursors are ignored. With no audit service wired the page and its navigation entry are
  absent.

## 6. Known limits

- A record keeps the user ID of its administrator; if `BOT__ADMIN_IDS` changes, older records of a removed
  administrator read "Former administrator" (or their name, when the catalog still has their private chat) and cannot be
  selected in the administrator filter.
- The log shows who and what, not why. It is not tamper-proof: anyone with write access to the database can edit it.
- Telegram menu actions that change nothing in the stored configuration (opening screens, cancelled confirmations) are
  not recorded.
