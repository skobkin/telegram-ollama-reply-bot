# Upgrade Notes

## 0.37.1 — changes since 0.37.0

### Prompts that a backend can cache (#260)

No configuration change is needed.

- **Changed**: the system prompt no longer contains values that change with every request, so a backend with prefix
  caching can reuse the tools and the unchanged history. The current time, the history metadata, the trigger and the
  requester's profile are now in a block at the start of the last user message. The summary of older messages is a
  message of its own before the history.
- **Changed**: the time in that block is the start of the turn and stays the same during its tool calls.
  `get_current_time` still returns the live time.
- **Action**: check custom chat prompts that refer to the trigger or the requester's profile. `{{.Context}}` now contains
  only facts about the chat: its type and title, the topic and the group rule. The bot always adds the other values
  itself, also when a prompt does not use `{{.Context}}`.

### Cached prompt tokens in the LLM statistics (#260)

- **New**: `/statistics/llm` shows the share of prompt tokens that the backend took from its cache. It shows "—" when the
  backend does not report `usage.prompt_tokens_details`.
- **Changed**: the JSON export `tg-llm-bot/llm-request-statistics` has schema version 2. It only adds fields.
- **Downgrade**: the stored LLM request statistics have format version 2. Version 0.37.0 leaves them untouched, but does
  not read them and does not save its own LLM request statistics.

## 0.37.0 — changes since 0.36.0

### Pages fetched through a proxy are checked locally (#126)

Relevant when `HTTP_PROXY` or `HTTPS_PROXY` is set.

- **New**: before a page or feed is requested through the proxy, the bot looks its host up itself and refuses private or
  denied addresses. A failed lookup allows the request. New variable `CONTENT__FETCH__PROXY_DNS_CHECK`, default `true`.
- **Action**: set it to `false` when only the proxy has working DNS, or when the local DNS returns placeholder addresses
  such as `198.18.0.0/15` for public sites ("fake IP" setups), because proxied fetches would then be refused.
- **Changed**, with or without a proxy and with the check off as well: hosts without a dot, names under `.localhost`,
  `.local`, `.internal` and `.home.arpa`, and numeric forms such as `127.1` or `0x7f000001` are refused. Without a proxy
  they were already refused when they led to a private address.
- **Fixed**: a proxy on a private address that is configured without a scheme (`HTTP_PROXY=proxy:3128`) was blocked by
  the bot's own address check.

### No link previews and no embedded web images (#226)

No configuration change is needed.

- **Changed**: Telegram no longer requests a URL from the bot's messages before somebody clicks it. Link previews are off
  in the bot's plain messages and reminders, and replies cannot embed media by URL: an image becomes an ordinary link,
  and an HTML media tag is shown as text. Injected text could otherwise make the model leak chat content inside such a
  URL.
- Code samples with `![` or a media tag with attributes (`<img src=…>`, also `<Image />` or `Map<Source, T>`) contain an
  invisible zero-width space, which is copied along with the code.

### Stickers in one step (#193)

No configuration or database change is needed.

- **Changed**: `send_sticker` takes `sticker` (a sticker id, an emoji or a short English mood) instead of `id`. A clear
  match is sent at once; otherwise nothing is sent and the model gets a few candidates to choose from.
- **Action**: update custom prompts that describe the old flow (`list_stickers` first, then `send_sticker` with an `id`).

### More emergency alerts for administrators (#230)

No configuration change is needed. The alerts go to `BOT__ADMIN_IDS`, with both state backends.

- **New**: administrators get a direct message when
  - the chat model keeps failing (at least 3 separate failures in a row over at least 10 minutes); planned downtime of
    the LLM backend triggers this too when somebody uses the bot meanwhile, and so can one broken per-chat model;
  - database operations keep failing (at least 3 separate failures in a row over at least 5 minutes);
  - Telegram refuses a reminder for good, for example because the chat removed the bot (once per reminder);
  - the reminder scheduler stops on an error;
  - a search provider rejects its API key or has no credits left.
- **Changed**: the startup warning about missing administrators now appears with both state backends and reads
  `no administrators configured: admin alerts go only to logs and Sentry`.

### Prompt editor in the web admin (#256)

- **New**: the editor compares the text in it with both its base and the saved text, and **Preview changes** shows these
  differences without saving.

## 0.36.0 — changes since 0.35.0

### Image description limits for requests to the bot (#222)

No configuration change is needed.

- **Changed**: when a message addressed to the bot carries an image, or replies to one, one processing timeout used to
  cover all of the downloads and recognitions together. Now each image gets one processing timeout
  (`💬 Replies & history ▸ Processing timeout`, default `30s`) for its download and another for its recognition, before
  the turn's own processing timeout starts. With two uncached images a request can therefore wait up to four processing
  timeouts for descriptions. The recognition before a proactive decision keeps its one shared deadline.
- A recognition still has to finish within one processing timeout: with a slow vision model, raise it.

### Scheduled tasks (#175)

The database is migrated automatically (schema v24). No configuration change is needed.

- **New**: besides reminders, the model can create **scheduled tasks**: a stored prompt that the bot runs as a full
  model turn when it is due, in the chat and topic where it was created, and posts the result (or stays silent). The
  model creates them with `add_scheduled_task` when asked explicitly. **Tasks are off by default**: turn them on with
  *Tools ▸ Scheduled tasks* in the admin menu or in the web settings, globally or per chat (the switch
  `scheduled_tasks_enabled`); off, the tool is not offered and existing tasks are kept and skipped. Four new runtime
  settings (stored in the database, not in ENV): the switch, `scheduled_tasks_max_per_chat` (default 5; active and
  paused tasks count), `scheduled_tasks_pause_after_failures` (default 3, 0 never) and `scheduled_task_timeout`
  (default 0 = the processing timeout). A failed run posts a notice with a Retry button for the creator or an admin;
  with `WEB__ENABLED=true` the `Chats ▸ Schedule` page lists tasks too (kind and failed filters, counters, the full
  prompt on the detail page, a run-now action). An administrator's run-now and Retry are recorded in the audit log as `schedule.run`. See
  `docs/specs/scheduled_tasks.md`.
- **Changed**: a delivered reminder now starts with `🔔 ` instead of `Reminder: `. Anything that matched the old
  prefix (a filter, a user habit) needs the new one.
- **Privacy**: the title and the model-written prompt of a task are stored in the database like reminder text
  (durable, visible to administrators on the web schedule page, never logged at normal log levels or recorded in history). Chat history and
  what a task reads stay volatile.
- **Limits worth knowing**: a task sees only the retained in-memory history (bounded, lost on restart); the shortest
  schedule is daily; a run interrupted by a restart is lost for a recurring task, while an interrupted one-time task
  runs again after the restart (it may repeat a post in rare cases); removing a task during its run lets that run
  finish; with the default `known_only` URL fetch policy a URL that appears only in the task prompt is not a trusted
  source, so the task cannot fetch it directly (use web search, a feed, or the `unrestricted` policy).
- **Downgrade**: schema v24 adds columns, which an older version ignores. A task row is always stored with the legacy
  `is_active` flag at 0 and only its title in the legacy `text` column, so an older version neither loads a task nor
  posts its prompt: **tasks never fire on an older version** (and its paused or failed items are ignored as well). The
  tool statistics gain the scheduled mode (payload version unchanged); an older version that finds scheduled runs in the
  stored tool dataset quarantines it, which loses the tool statistics. Reminders sent by an older version start with
  `Reminder: ` again.
- **Intermediate builds**: this applies to unreleased development builds only, not to 0.35.0 or earlier releases. A
  build at schema 21 to 23 reads items by their `state`, not by `is_active`, so run against a database that already has
  tasks it would load them as reminders and post a task's title (never its prompt). A development database that was
  already migrated to v24 before the `paused_by_failures` column existed (v24 was edited in place while unreleased) must
  be recreated.

### Named custom interaction profiles (#163)

The database is migrated automatically (schema v23). No configuration change is needed.

- **New**: besides the five built-in interaction profiles you can keep any number of **named custom profiles** (a
  copy of a built-in or custom profile, with its own thresholds, weights and action switches). With `WEB__ENABLED=true`
  they are created, edited and deleted under `Settings ▸ Profiles` in the web admin, and assigned as the global default
  or per chat in the web settings and in the Telegram admin menu's interaction profile editor (which lists them by
  name after the built-ins; the coefficients are only editable in the web admin). A profile that the global default or a
  chat uses cannot be deleted; a profile with both actions off never acts on its own. The statistics pages label
  custom profiles by name ("Deleted profile (…)" for one removed since). Profile changes are in the audit log
  (`profile.create`, `profile.update`, `profile.delete`).
- **Backup** (see the settings backup entry below): the backup file includes the custom profiles, and an import
  replaces them with the file's. A file made before profiles existed has an empty list and still imports, leaving you
  without custom profiles (the file is the whole configuration). A file whose settings use a custom profile must contain
  that profile or it is refused.
- **Statistics**: the interaction statistics still track up to 8 profiles individually, and the five built-ins and
  the custom profiles share those slots. The counts of any further profile go to the overflow bucket. A slot is held
  until the interaction statistics are reset, a deleted profile's included; a reset frees them.
- **Downgrade**: schema v23 adds the `interaction_profiles` table, which an older version ignores. An older version does
  not know `custom:` profile IDs, so a chat (or the global default) that still uses one is treated as having an unknown
  profile and stays silent until you pick a built-in profile again (before downgrading, set those chats to a built-in
  profile).

### Administrative audit log (#117)

The database is migrated automatically (schema v22). No configuration change is needed.

- **New**: changes made in the admin menu or the web admin UI are recorded in a persistent audit log: settings, chat
  overrides, prompts, the access policy and allowlist, configuration imports and exports, statistics resets and
  schedule pause, resume and remove. Each record keeps the time, the interface (`web`, `telegram`), the administrator's
  user ID, the action, the chat and shortened old and new values; prompt texts are stored only as a fingerprint with the
  size. With `WEB__ENABLED=true`, the web UI's `Audit log` page lists the records (newest first, filters by
  administrator, chat and action); it names administrators by their private chat's display name, else "Administrator #N"
  by their position in `BOT__ADMIN_IDS`, and never shows their IDs. There is no Telegram screen for it. A failed audit
  write is logged and never undoes the change. Sticker catalog edits are recorded too: template imports that change
  the catalog (with counts), enabling, disabling and removing a set (never descriptions or file IDs), and edits of one
  sticker with the old and new values of what changed.
- **New setting**: `Audit log retention` (`⚙ System`, and the web global settings page), 180 days by default; `0` keeps
  records forever. Older records are deleted at start and once a day. The log starts empty.
- **Behavior change**: a write that equals the stored value is now skipped entirely: no database write, no `updated_by`
  change, and the settings change hook is not called. Adding a chat that is already on the allowlist keeps its original
  "added by"; resetting a chat with no overrides records nothing. A configuration import is the exception and is
  recorded even for an identical file.
- **Privacy**: the log is durable operator data and keeps administrator user IDs (never displayed or logged) and chat IDs
  for as long as the retention setting says. Chat history and message text are not part of it.
- **Downgrade**: schema v22 adds the `admin_audit_log` table and the `audit_retention_days` column. An older version
  ignores both; the records stay in the database and are shown again after you upgrade.

### Scheduled items: pause, resume and a web admin page (#224)

The database is migrated automatically (schema v21). No configuration change is needed.

- **New**: with `WEB__ENABLED=true`, `Chats ▸ Schedule` lists the reminders of every chat (filter by group chat and by
  active or paused) and lets an admin remove, pause and resume them, each after a confirmation page. Paused items stay
  silent until resumed: a recurring item continues with its next occurrence (missed ones are skipped), an overdue
  one-time reminder is delivered at once. Pausing is an admin control over delivery; the creator can still remove or
  change the item through the bot. The model's `list_chat_schedule` now reports each item's `state`.
- **Privacy**: the list shows reminder text trimmed for group chats and no text for private chats; the detail page shows
  the full text. Reminder text is stored in the database as before; nothing new is stored.
- **Downgrade**: schema v21 adds a reminder `state` column and a trigger. An older version ignores paused items, which
  stay silent until you resume them in this version. Items the older version completes or cancels stay finished after
  you upgrade again.

### Settings backup in the web admin UI (#242)

No configuration change and no database change are needed. Only with `WEB__ENABLED=true`.

- **New**: `Settings ▸ Backup` exports the global settings, per-chat overrides, prompts and the access policy with the
  allowlist as one `.torbak` file (zstd-compressed, then encrypted with a passphrase; an empty passphrase is allowed
  with a warning), and imports such a file. An import **replaces the whole configuration** after a review page that
  lists every change; a setting the file does not mention returns to its default.
- **The file contains chat IDs, private chats' included** (they are user IDs), and the prompts and instructions you
  wrote, like the JSON statistics exports do. Keep it private, and use a passphrase.
- It does not contain chat history, statistics, stickers, reminders, the audit log or anything from the environment
  (endpoints, tokens). A reverse proxy in front of the UI must allow request bodies of 1 MiB for the upload.
- **Downgrade**: nothing to undo; an older version has no backup page.

### LLM request statistics (#194)

No configuration change and no database migration are needed.

- **New**: a persistent statistics dataset, `llm_requests`, counts the requests sent to a language model by kind, origin
  and model: latency, tokens, timeouts and failures (aggregates only, no prompts, answers or identifiers). It is kept in
  the existing `statistics_snapshots` table as one more row and restored on start. With the web admin UI enabled it is
  shown at `Statistics ▸ LLM`, with a JSON download and a confirmed reset; the Telegram menu has no screen for it.
- **Downgrade**: nothing to undo. An older version ignores the `llm_requests` row and leaves it in place; upgrading
  again picks it up.

### Sticker pages in the web admin UI (#244)

No configuration change and no database migration are needed. Only with `WEB__ENABLED=true`.

- **New**: `Settings ▸ Stickers` lists the cataloged sticker sets and their stickers, and edits a sticker's semantic ID,
  description, tags and enabled flag. The edits are recorded in the audit log. Adding, refreshing, exporting, importing,
  enabling, disabling and removing sets stay in the Telegram menu.

## 0.35.0 — changes since 0.34.0

### Old, repeated and unrecorded messages (#150)

The database is migrated automatically (schema v20). No configuration change is needed.

- **Behavior change**: a message older than the new `Skip replies to messages older than` setting (default 10 minutes) is
  recorded in history but not answered: no reply, reaction or summary, and old commands are ignored. This applies with
  either history backend, for example after the bot was paused or offline. A proactive decision whose message waited
  in its chat's queue (see "Separate time budgets" below) until it became that old is skipped as well.
- **To keep the previous behavior**: set it to `Off (always reply)` in the `💬 Replies & history` section of the
  global settings in the admin UI.
- **Behavior change**, either backend: a message Telegram delivers again while it is already in history is no longer
  answered a second time, and a message whose history write fails gets no reply. Neither can be turned off.
- **Downgrade**: an older version ignores the new column and answers old messages again.

### History daemon outages (#150)

Only for `STATE__BACKEND=remote`. No bot variable changes are needed; the deployment changes are listed below.

- **Behavior change**: the bot no longer exits when `historyd` cannot be reached at startup. It starts paused and
  resumes once the daemon answers. A daemon that rejects the bot (token or protocol) still makes it exit.
- **Behavior change**: while the daemon is unreachable or rejects the bot, the bot is paused: it reads no new
  Telegram messages, and commands (including `/stats`) wait. Telegram keeps the backlog for 24 hours.
- With `HTTP__LISTEN_ADDR` set (#240), `GET /healthz` answers `paused` (status 200) while the bot is paused, and
  `app health bot` exits `0` for it: a restart does not end a history outage.
- `app health historyd` checks the daemon container: it calls the daemon over loopback with its own token and exits
  `0` only when it answers. Never wire it to anything that restarts the daemon, as a restart wipes history (see the
  guide's [Container health](docs/external_history.md#container-health) section).
- **Behavior change**: a message whose history write fails on a transient error is recorded once the daemon is back,
  but it is not answered.
- **Action needed**: outages are sent as direct messages to `BOT__ADMIN_IDS`. Each administrator must have opened a
  private chat with the bot and pressed Start, or Telegram refuses the message. Without administrators the alerts go
  only to the logs and Sentry.
- Deployment, sizing and update guidance for the daemon is in
  [`docs/external_history.md`](docs/external_history.md).
- **Action needed**: set `stop_grace_period` for the bot in remote mode to at least 30 s with the default timeout (see
  the rule in the guide's [Shutdown](docs/external_history.md#shutdown) section). In remote mode the bot waits for its
  update handlers for up to `2 × STATE__REMOTE__TIMEOUT + 5 s` (15 s by default) instead of the 10 s of #235, so that a
  message Telegram already confirmed is still recorded. The *Processing timeout* setting plays no part in the shutdown,
  and Docker's default of 10 s can cut it short.
- **Action needed**: give the daemon its own image tag. With a tag shared with the bot, an update recreates the daemon
  as well and resets the history ([Updating](docs/external_history.md#updating)).

### Subcommands (#150)

No database change is needed. This is a breaking change to how the binary starts.

- **Breaking**: the binary now requires a subcommand, `bot` or `historyd`. Without one it prints usage and exits with
  code 2. `bot` is the Telegram bot as before; `historyd` is the optional history daemon.
- **No action needed** if you run the image with `docker run image` or a compose service without `command:`: the image
  now has `ENTRYPOINT ["/app/app"]` and `CMD ["bot"]`, so the default is unchanged.
- **Action needed** if you set a custom `command:` or `entrypoint:`, or pass `/app/app` after the image name: the
  `command:` (or the arguments after the image name) is now handed to `/app/app` as its arguments, so replace it with
  `["bot"]` or drop it. A custom `entrypoint:` that runs `/app/app` must add `bot` as its first argument.
- **Action needed** if you start a release-archive binary (or `go run ./cmd/bot`) yourself, for example from systemd:
  append `bot` to the command line, such as `telegram-llm-bot bot`.

### Runtime settings move to the admin menu (#139)

The database is migrated automatically (schema v18). On the first start the migration copies the values of the
variables below into the global settings, or their defaults when unset. From then on the bot no longer reads them:
change them in the admin menu (🌍 Global settings), without a restart. At startup a warning lists, by name only,
every variable under the bot's prefixes that is set but not read; remove those from your environment or compose file
once the upgrade is confirmed. `README.md` ("Runtime settings") shows where each setting lives.

| Retired variable | Setting |
|---|---|
| `LLM__FEATURES__CHAT__MODEL`, `…SUMMARIZE__MODEL`, `…IMAGE_RECOGNITION__MODEL` | 🤖 Models |
| `LLM__TOOL_LOOP_MAX_ITERATIONS` | 🛠 Tools ▸ ⚙ General ▸ Tool-call rounds |
| `BOT__PROCESSING_TIMEOUT` | 💬 Replies & history ▸ Processing timeout |
| `LLM__UNCOMPRESSED_HISTORY_LIMIT` / `BOT__UNCOMPRESSED_HISTORY_LIMIT` | 💬 Replies & history ▸ History window |
| `LLM__HISTORY_SUMMARY_THRESHOLD` / `BOT__HISTORY_SUMMARY_THRESHOLD` | 💬 Replies & history ▸ Summarize after |
| `SYSTEMONE__TIMEOUT`, `SYSTEMONE__INPUT_BUDGET_BYTES` | 🧠 Interactivity ▸ Decision timeout, Decision request size |
| `BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH`, `…URL_COOLDOWN`, `…MAX_LINKS_PER_MESSAGE` | 📰 Link summaries |
| `SEARCH__BACKEND`, `SEARCH__CHAIN` | 🛠 Tools ▸ 🔍 Web ▸ Search providers |
| `CONTENT__EXTRACT__BACKENDS`, `CONTENT__FETCH__TIMEOUT`, `…MAX_BODY_BYTES`, `…MAX_REDIRECTS`, `…USER_AGENT` | 🛠 Tools ▸ 🔍 Web |
| `LLM__IMAGE_RECOGNITION_ENABLED`, `LLM__IMAGE_RECOGNITION__RECOGNIZER` | 🛠 Tools ▸ 🖼 Images ▸ Image recognition, Image recognizer |
| `IMAGE_GENERATION__CHAT_COOLDOWN`, `…TIMEOUT`, `…MAX_CONCURRENT` | 🛠 Tools ▸ 🖼 Images |
| `LOG__LEVEL` | ⚙ System ▸ Log level |

Endpoints, credentials, memory budgets, `PROVIDERS__*__API_KEY`, the MiniMax connection, the deny lists and the other
variables in the README table stay in the environment.

- **Imported values**: a value that does not parse becomes the default and a value out of range is clamped, each with a
  warning that names the variable (never the value). A negative value becomes the default.
  **`BOT__PROCESSING_TIMEOUT=0`** ("no deadline") becomes `15m`, the new maximum. `LLM__TOOL_LOOP_MAX_ITERATIONS` of
  `0` or less meant `6` and stays `6`.
- **Breaking — models**: there are no environment model routes any more. The migration keeps every effective model as
  it was. An unset summarize or image recognition model now means "use the generation model". In the menu the
  "↺ Reset to default (…)" button of these three models became "✕ Clear".
- **Breaking — a missing model no longer stops the boot**: the bot logs a warning (and sends a Sentry message),
  the dashboard warns, mentions and `/summarize` get "No chat model is selected yet…", and proactive replies, link
  summaries, history summaries and image descriptions wait quietly until a model is selected. A model list the backend
  cannot deliver still stops the boot.
- **Search**: `SEARCH__BACKEND` and `SEARCH__CHAIN` become one ordered provider list; a chain without a known provider
  imports as an empty list, which turns web search off. A provider can only be selected while its API key is set; a
  selected provider whose key is removed later is skipped. **A search key rejected at startup (refused or out of
  credits) no longer aborts the boot**: that provider is skipped with a warning, the menu shows why, and the other
  selected providers keep working.
- **Image recognition**: the recognizer is chosen in the menu, and image recognition can now also be switched per
  chat. MiniMax can only be selected while `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY` is set. MiniMax selected
  without a key, or with a key rejected at startup, **no longer aborts the boot**: image recognition is off (images are
  never sent to the other back-end instead), the bot logs a warning and the 🖼 Images section says why.
- **Log level**: applied from the database as soon as it is open, before the Telegram checks; only the first lines
  use `info`. The dashboard warns while it is `debug`. The official image no longer sets `LOG__LEVEL`; the variable is
  exempt from the startup warning because the history daemon (#150) reads it.
- **New settings**: `Decision history` (🧠 Interactivity, default `10` messages) caps the history sent to System One
  decisions, which used to get the whole reply window and could exceed the backend's context. `Sticker cooldown`
  (🛠 Tools ▸ ⚙ General) replaces the fixed 30-second spacing of proactive stickers.
- The short-processing-timeout warning for image generation moved from the boot log to the 🖼 Images section.
- **Downgrade**: an older version ignores the new columns and reads the environment again, so keep the retired
  variables until the upgrade is confirmed. Settings changed in the menu after the upgrade are not seen by an older
  version.

### URL fetching policy (#213)

The database is migrated automatically (schema v17). No configuration change is needed.

- **Behavior change**: the model may now open only URLs it did not write: links from chat members' messages and URLs
  returned by web search. It can no longer open a URL from memory, follow a link found inside a fetched page, or open
  a link that has left the in-memory history. `README.md` ("URL fetch policy") lists the trusted sources and limits.
- **To keep the previous behavior**: set `URL fetching` to `Any URL` in the `🛠 Tools` section of the admin UI, globally
  or for single chats. `Off` withholds the tool from the model.
- `/summarize` and the auto-summarizer are not affected.
- Links with a `#fragment` are now read correctly from chat messages, also by the auto-summarizer. A fragment right
  after the host name (`https://example.com#part`) no longer gets the link ignored or rejected, `/summarize` included.
- **Downgrade**: an older version ignores the new columns and fetches any URL again.

### Built-in interaction profiles recalibrated (#238)

The built-in proactive interaction profiles (Reactions low/high, Talk low/high) now use lower thresholds and per-profile
action suitability minimums, set experimentally from the scores D1 2B produces in real chats. The previous values were
set too high for it, so proactive participation was effectively inactive. There is no migration and no new setting: the
profile identifiers, the scoring formula, the weights and the intrusion veto are unchanged, and the new values apply
automatically. `docs/specs/interactive_participation.md` lists them.

- **Participation may increase** after upgrading in every chat with an enabled profile (anything but Non-Interactive).
  A lower profile, or Non-Interactive, still dials it down.
- **Interaction statistics are not reset automatically.** The existing records were gathered under the old gates.
  Export them, then reset them by hand before a new calibration experiment, so that observations made under different
  parameters are not mixed.

### Bounded wait for update handlers at shutdown (#235)

On shutdown the bot now waits at most 10 s for the update handlers it has cancelled. If some are still running then, it
logs `update handlers still running after the shutdown deadline` with their count and goes on with the remaining
steps (statistics flush, store close, Sentry flush) instead of waiting until Docker kills it. No configuration change is
needed. Docker's default 10 s stop grace period can still cut those later steps short in the worst case; set
`stop_grace_period: 30s` on the bot service to give them time.

### The image runs as a non-root user (#236)

**Breaking for existing volumes.** The image now runs the bot as uid/gid `10001` instead of root. A new named volume mounted at `/data` gets the right
owner automatically. An existing named volume or bind mount created by an older image is owned by root, so after the
upgrade the bot stops at boot with `persistent store is not writable`, naming the path, the uid and the fix. Either:

- hand the data to the new user. Named volume (stop the bot first):
  `docker run --rm -v <volume>:/data alpine chown -R 10001:10001 /data`; bind mount:
  `sudo chown -R 10001:10001 <dir>`. Remove any `user:` override from the Compose file afterwards; or
- keep running as root with `user: "0:0"` in Compose. This works as before, but the bot logs a warning at every start
  recommending the migration above.

### Feed tools: read_feed and find_feeds (#225)

Two new read-only tools. `read_feed` reads an RSS, Atom or JSON feed and returns its items newest first (title, link,
publication time, a short plain-text summary; optional `since` and `limit`, at most 30 items). `find_feeds` lists the
feeds a web page advertises and, when it advertises none, tries `/feed`, `/rss.xml`, `/atom.xml`, `/feed.xml` and
`/index.xml` on the same site, stopping at the first feed. Both use the
same fetcher, network policy and fetch limits as `fetch_url_content`. No configuration is needed.

The `URL fetching` setting now covers all three tools:

- `Known links only` (the default): besides links from users' messages and web search results, the feed URLs
  `find_feeds` returns and the item links `read_feed` returns become trusted sources. Only those exact URLs count, as
  with search results; the model still cannot compose its own. The memory of tool-returned URLs per chat and topic grew
  from 64 to 256 entries to make room for feed item links. Residual risk: this trust is transitive. A page a user
  posted lets `find_feeds` trust the feeds that page advertises, on any host, and `read_feed` then trusts up to 30
  links per call that the feed's publisher chose. Text injected into a feed can steer which of those links the model
  opens, and the publisher can observe which link was fetched, so a feed can read a few bits of the model's choices out
  of the requests (bounded by the tool-loop limit). It cannot make the model open a URL the feed did not itself
  provide. If that is not acceptable, set the policy to `Off`; `Any URL` removes the restriction altogether.
- `Any URL`: no restriction beyond the network checks.
- `Off`: hides `read_feed` and `find_feeds` together with `fetch_url_content`, and calls to them are rejected.

The article path is unchanged and still accepts HTML only. The change adds the Go dependency `github.com/mmcdole/gofeed`
(with `github.com/mmcdole/goxpp/v2`) and raises `golang.org/x/net` and `golang.org/x/text` to the versions it requires.

### Images are described after the proactive decision (#232)

New setting 🧠 Interactivity ▸ Describe images before deciding (global, with a per-chat override), **off by default**.
This is a behaviour change. With proactive participation enabled, the bot used to call the vision model for a picture
while preparing the decision, before it knew whether it would react or reply, so every ignored picture cost a vision
request. Now the decision model sees a picture's description only when one is already cached, and otherwise just that a
picture is attached; the reaction or reply turn describes the pictures it answers. That saves a vision request per
image in busy chats, at the price that the decision model no longer knows what is in an undescribed picture. History
summaries still describe images either way.

To restore the previous behaviour, turn the setting on, globally or for the chats that need it. It then also puts the
description of the replied-to picture into the decision context, which the decision model did not see before. It
applies only where image recognition is on, the interaction profile is enabled and a decision model is set.

The schema is migrated automatically (v19); no action is needed.

### Separate time budgets for proactive decisions and actions (#232)

A proactive operation used to run on one deadline, the processing timeout (default 30 s), which covered the decision
and the reaction or reply together; the decision timeout (default 60 s) only applied inside it, so with the defaults it
never took effect and raising it alone changed nothing. The budgets are now sequential:

- the decision is bounded by the decision timeout alone (🧠 Interactivity ▸ Decision timeout), no longer by the
  processing timeout, so raising it now lets a slow decision backend finish;
- when the decision is to react or reply, the action starts a fresh processing timeout (💬 Replies & history ▸
  Processing timeout);
- with *Describe images before deciding* on, the image recognition before the decision is bounded by the processing
  timeout, once per message;
- the preflight (access check, settings, persona capture) has a short fixed deadline of 10 s.

Explicit mentions, replies and private chats are unchanged: one processing timeout covers the whole turn.

A chat's proactive messages are still handled one at a time and none is dropped, so the worst-case time a message can
hold its chat's queue is now recognition + decision + action instead of the processing timeout alone. If you raised the
decision timeout for a slow backend, expect messages in a busy chat to wait longer behind one another. No setting
changes are needed.

### Web admin UI and health check (#240)

No database change is needed. Nothing changes until you set one of the new variables.

- **HTTP listener (off by default)**: `HTTP__LISTEN_ADDR` (for example `:8080`) makes the bot listen for HTTP. With only
  that set, it serves `GET /healthz`: one word, `ok`, `starting` or, with `STATE__BACKEND=remote`, `paused` (see
  "History daemon outages"), without authentication. The bot refuses to start when it cannot bind the address, or when
  the value is not a `host:port` address. Publish the port only to the networks that need it.
- **`app health bot`**: a new subcommand for Docker health checks. It reads only `HTTP__LISTEN_ADDR`, asks the listener
  over loopback, prints the state and exits `0` (healthy: `ok` or `paused`) or `1` (starting, no answer, or no listener
  configured). The image gets no default `HEALTHCHECK`, because the listener is off by default; add one to your compose
  service, which needs `HTTP__LISTEN_ADDR`:

  ```yaml
  healthcheck:
    test: ["CMD", "/app/app", "health", "bot"]
    interval: 30s
    timeout: 5s
    start_period: 60s
  ```

- **Web admin UI (new, off by default)**: the bot can serve a web admin UI next to the Telegram `/admin` menu, which is
  unchanged. It offers the settings of the menu on one page with a review step before saving, prompts with a diff,
  chats and an overrides overview, access, a status page and statistics views for the browser. Both UIs read the same
  settings catalogue, so a setting changed in one shows in the other. Administrators sign in with Telegram and are the
  users in `BOT__ADMIN_IDS`; sessions are kept in memory and end when the bot restarts. There is no database change
  and no new stored data. See `docs/specs/web_admin.md`.
- **Web admin UI variables**: `WEB__ENABLED` (default `false`), `WEB__PUBLIC_URL` (an `https://` origin without a
  path; `http://localhost` and `http://127.0.0.1` are accepted for testing) and `WEB__OIDC__CLIENT_SECRET`, plus the
  optional `WEB__TRUSTED_PROXIES` (comma-separated addresses or CIDR ranges of your reverse proxies; set it so that
  the failed sign-in limit is kept per client and not shared by everyone behind the proxy, which must append to
  `X-Forwarded-For`). With `WEB__ENABLED=true` the bot refuses to start unless `HTTP__LISTEN_ADDR`, `WEB__PUBLIC_URL`
  and the client secret are all set. The secret is scrubbed from logs and error reports.
- **To enable the web UI**: set the three required variables above together with `HTTP__LISTEN_ADDR`, then, in
  @BotFather, open the bot's Login Widget settings, add `<WEB__PUBLIC_URL>/auth/callback` to Redirect URIs (Trusted
  Origins is not needed) and keep the signing algorithm at its default, `RS256`. The Client Secret shown in the same
  Login Widget settings is the value of `WEB__OIDC__CLIENT_SECRET`. Put a reverse proxy in front for TLS; the UI must be served at the root of its own host
  name, and both the admin's browser and the bot must reach `oauth.telegram.org`. No forward-auth exception is needed.
  The README ("Web admin UI") has the details.
- **Not yet verified against Telegram**: the sign-in flow was built from Telegram's documented OpenID Connect protocol
  and tested against fakes; it has not been run against a real Telegram token. Which claim carries the user ID (the
  `id` claim is used, with no fallback to `sub`), whether Telegram echoes `nonce`, whether it enforces PKCE and how it
  matches redirect URLs are unconfirmed. If sign-in fails after you enable it, check the bot's log first: a message
  that the token "carries no numeric user id" points at the claim. The Telegram `/admin` menu is unaffected.
- **Subcommands**: `bot` and `historyd` take no arguments; `health` takes exactly one, `bot`.

## 0.34.0 — changes since 0.33.3

### Triggers, reminders and privacy mode

No database or configuration change is needed.

- **Behavior change**: the character name no longer turns a message into an explicit trigger. This only affected
  interactivity mode `mentions_only`: a reply to the bot that contains the name is now left to proactive participation,
  like any other reply.
- **Behavior change**: in `mentions_only`, every private message is now answered, not only those that mention the bot
  or contain its name.
- **Behavior change**: a reminder can only be removed from the chat it belongs to, and proactive replies cannot remove
  reminders at all.
- **Behavior change**: anonymous group admins and channel senders can no longer create or remove reminders. Reminders
  they created earlier are delivered as before, and a bot admin can remove them.
- **New**: the log and the admin dashboard warn when Telegram privacy mode is on while proactive participation is
  configured. Optionally set `BOT__TELEGRAM__READ_ALL_GROUP_MESSAGES=true` to have the bot turn privacy mode off.

### Fetching, errors and downloads

- **Behavior change**: failed chat and summarize requests are logged and reported to Sentry as HTTP status, error type
  and error code only. Set `LOG__LEVEL=debug` to see the provider's full error.
- **Behavior change**: URL fetching also refuses the reserved, benchmarking, IETF-assignment, IPv4-compatible, Teredo
  and local NAT64 ranges, and checks NAT64 and 6to4 addresses by the IPv4 address inside them.
- Telegram file downloads no longer hang on a proxy connection that silently stopped forwarding.

### Model capabilities and the main LLM backend as a default

No database change is needed, and no stored model selection is changed.

- **Action needed** if you turned System One off by removing `SYSTEMONE__BASE_URL`: an empty value now means the main
  LLM backend serves decisions. A decision model still selected in the admin UI would be used again, proactive
  participation and decision tools included. Clear the global decision model and any per-chat overrides to keep it off.
- **Behavior change**: without `SYSTEMONE__BASE_URL`, the System One model picker now lists the main backend's decision
  models. Nothing is sent until a decision model is selected. The main backend must serve `/v1/systemone`.
- **Behavior change**: model pickers leave out models the backend advertises as unfit, such as embedding models in the
  generation picker. Models without capability metadata are listed as before.
- **New**: `IMAGE_GENERATION__BACKEND=openai_compat` with both `IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL` and
  `…__API_TOKEN` empty uses the main LLM backend. Previously this refused the boot. Setting only one of the two is still
  rejected.
- **Admin UI**: the image generation model can now be picked from the backend's list.

### Reworked admin menu

No action is needed: stored settings, prompts and access rules are unchanged.

- Global and per-chat settings share one layout of sections: Persona, Models, Interactivity, Replies & summaries, Tools,
  Prompts. The chat card, the settings button grids and the Interactivity and Tools submenus are gone.
- The interactivity mode is now set in the Interactivity section instead of buttons on the chat card.
- Decision instructions moved to Prompts.
- `Reset overrides` is replaced by `Reset settings (keep prompts)` and `Reset ALL`. The first one keeps the decision
  instructions, which the old button removed; use `Reset ALL` to remove them together with the chat's prompt templates.
- `➕ Add chat` is in Access only.
- `✕ Close` deletes the panel and stops it from being re-created after new messages; `/admin` opens it again.
- Buttons of a panel left open across the upgrade may answer "Unknown action"; send `/admin` for a fresh one.

## 0.33.2 — changes since 0.33.1

### `SYSTEMONE__BASE_URL` takes `/v1`, like the LLM backend URL

A bare server address such as `http://llama-swap:8080` keeps working and needs no change.

- The documented form is now `http://llama-swap:8080/v1`. Before this release that form produced requests to
  `/v1/v1/systemone`, which failed with HTTP 404.
- **Action needed** only if your URL has a path but no version segment, such as `http://host/gateway` for a server
  mounted under a prefix: add `/v1` (`http://host/gateway/v1`). A URL with a path is now used as given.
- The decision tools now report HTTP 401, 403 and 404 as permanent, not retryable, failures.

### The model decides more freely when to use tools

No configuration, ENV or database change is needed.

- **Behavior change**: `fetch_url_content` and `list_chat_schedule` no longer wait for an explicit user request, so the
  bot may open links shared in the chat, and search results, on its own — proactive replies included. Fetching keeps
  the existing SSRF policy; use `CONTENT__FETCH__DENY_DOMAINS` or `CONTENT__FETCH__DENY_CIDRS` to narrow it further.
- **Behavior change**: the tool policy no longer tells the model that any tool is paid, and now says when to search and
  when to open a link. Expect more `search_web` calls; check your search provider's quota. Web search can still be
  turned off globally or per chat under `🛠 Tools`.
- **MCP**: `discretionary_paid` is still accepted but is now presented exactly like `discretionary`. If you used it to
  hold back a costly tool, switch that tool to `explicit_request_only`.
- Polls, quizzes, dice, and adding or removing reminders still require a user request.
- **Custom chat prompts** need no change: the new guidance arrives through `{{.ToolPolicy}}`.

## 0.30.0 (2026-11-15) — changes since 0.29.1

### System One score answers and D1 compatibility

No configuration, ENV or database change is needed, and no statistics are reset.

- **Fixed**: score answers whose reported score differed from the expected level of their distribution by more than
  0.01 were rejected as malformed. LiquidAI D1 models report the median level by default, so they were affected
  whenever median and mean differed by more than that: a proactive decision then ended in Ignore, and
  `decision_assess` returned an error.
- **Behavior change**: the bot now computes score values from the probability distribution. `decision_assess` `score`
  can differ slightly from what a backend reports, including backends that already report the expected level.
- **Admin UI**: the System One model picker lists a recognized D1 2B first with a ⭐. Existing selections are kept,
  nothing is selected or enabled automatically, and the default interaction profile is still Non-Interactive.

### Per-chat web search permission and Tools submenu (#151)

Administrators can now allow or forbid external web search per chat. No configuration or ENV change is needed.
SQLite migration v15 (automatic at startup) adds a global `web_search_enabled` default and a nullable per-chat
override to the settings tables.

- **No behavior change on upgrade**: the global default is **on** and every chat inherits it, so `search_web` stays
  available exactly where it was (it still requires `SEARCH__BACKEND` to be configured).
- **Admin UI**: `Keep tool history` moved out of the settings button grid into the new `🛠 Tools` submenu together
  with the new `Web search` setting. The settings text still lists both values. Buttons that used to point at the
  grid entry are now reached through `🛠 Tools`; the chat card also shows `Interactivity` and `Tools` on their own row.
- **Enforcement**: a chat with web search disabled neither sees `search_web` nor can call it; the runtime rejects the
  call before the search provider is contacted. The effective value is fixed when a request starts.
- **Downgrade**: an older bot opens the migrated database normally (it treats the schema as up to date and ignores
  the new columns), so rolling back is safe; the stored web search settings are ignored there and are used again when
  you return to this version.

### Persistent interaction and tool statistics (#182, #178)

Interaction statistics are no longer volatile, and tool usage statistics are new and persistent. No configuration
or ENV change is needed. SQLite migration v13 (automatic at startup) adds the `statistics_snapshots` table; the
database file must therefore be writable and kept on a persistent volume, as before.

- **Behavior change**: the interaction statistics observation period and counters now survive restarts and container
  updates. After upgrading, the first start begins an empty interaction dataset (nothing was stored before); from
  then on it accumulates until you reset it from the admin panel. Operations that are open at a restart are shown
  as *interrupted by restart* (new `submission.interrupted_by_restart` and `execution.turns_interrupted` counters).
- **Interaction export**: `tg-llm-bot/interaction-statistics` is now schema version 2 (additive: `persistence`
  block, interrupted counters, `profile_overflow` tags, `profile_overflow_counts`). Consumers pinned to version 1
  keep working if they ignore unknown fields.
- **New**: tool usage statistics (admin panel → Statistics → Tool statistics, export `tg-llm-bot/tool-statistics`
  v1, dedicated reset). Interaction profiles are now bounded to 8 tracked values (the five built-in profiles are
  well within it).
- **Durability**: statistics are saved every 30 seconds and at graceful shutdown. After an abrupt termination up to
  about 30 seconds of observations are lost. See the README section "Statistics persistence".
- **Reset semantics**: a reset is saved immediately; the admin panel reports whether the save succeeded.
- **Downgrade**: an older bot opens the migrated database normally (it treats the schema as up to date and ignores
  the new table), so rolling back is safe; returning to this version restores the saved statistics. Do not delete
  `statistics_snapshots` unless you intend to drop the accumulated statistics. Within this feature, a bot that
  finds statistics in a *newer snapshot format* than it understands leaves them untouched and collects in memory
  only (disclosed in the admin panel).
- General statistics (`/stats`) are unchanged and still in memory only.

### MCP side-effect classification

MCP tools without `readOnlyHint=true` are now treated as potentially side-effecting even when
`destructiveHint=false`. Ambiguous failures will not recommend replay. Operators can explicitly
set `MCP__SERVERS__<NAME>__SIDE_EFFECTING` when their server requires an override.

### Conversation metadata replaces redundant tools (breaking, #179)

`get_conversation_summary`, `get_chat_activity_window`, and `get_history_bounds`
have been removed. Earlier summaries are already included in context; compact
metadata now supplies current server time/timezone, available retained-history
bounds and count, and the number of conversation messages actually supplied.
Retained RAM history is not complete Telegram history.

Custom persona templates continue to work without new placeholders or a database
migration. Remove instructions that ask the model to call the deleted tools;
use the automatically supplied summary and metadata instead. Custom prompts are
not rewritten. `get_current_time`, `datetime_format`, `datetime_math`,
`decision_choose`, and `decision_assess` remain supported.

### Model-authored reactions (#177)

Reaction candidates now follow cached Telegram chat availability (30-minute TTL).
Empty supported sets and unsuitable album targets omit the tool. Whitespace and
equivalent Unicode presentation variants are accepted. A turn can make up to
three outgoing attempts after definitive recoverable failures, with at most one
confirmed success; ambiguous failures and rate limits stop further reaction sends.
There is no automatic emoji substitution or retry and no new configuration.

### Tool result and error contract (#176)

Tool errors now carry stable codes, classifications, retryability and recovery hints.
Oversized results are reduced structurally and remain valid JSON, with explicit
truncation metadata. A result-delivery failure does not undo a confirmed action;
models are told not to repeat it blindly. No database migration is needed.

Explicit `MCP__SERVERS__<NAME>__RESULT_CHAR_BUDGET` values must now be at least
`512`; smaller values fail startup validation. Increase them before upgrading,
or omit the setting to retain the `3500` default.

### Intentional silent completion and failed-preview cleanup (#159, #156)

The generation model gains a discretionary no-argument `say_nothing` tool that ends the current turn
without another inference request or additional text. Prior tool actions remain applied; subsequent pending
calls are skipped. `set_reaction` still permits a later text reply, and restricted proactive React is unchanged.
Failed explicit turns now delete their temporary group preview best-effort instead of leaving it visible.
Private drafts stop refreshing on intentional completion and expire naturally. No configuration, database,
or custom-prompt migration is needed.

### Tone mode and teasing prompt parameters removed (breaking, #153)

The `tone_mode` and `allow_teasing` settings are gone: both were pure prompt fragments (no code branched on
them), and the editable prompt templates are strictly more expressive — bake any tone or teasing rules directly
into the `chat` prompt template (admin panel → Prompts → chat).

- The default chat prompt no longer contains the «Твой режим тона: …» and «Шутливые поддразнивания …» lines, and
  the `{{.ToneMode}}` / `{{.AllowTeasing}}` placeholders no longer exist in the template data. Schema version 11
  (applied automatically at startup) refreshes stored copies of the built-in default prompt and drops the
  `tone_mode` / `allow_teasing` columns from `global_settings` and `chat_settings`; no operator action is needed
  for stock deployments.
- **Breaking for customized prompts**: the migration does not touch custom template text (only copies that
  byte-exactly match the previous built-in default are auto-upgraded). If your edited `chat` prompt still
  contains `{{.ToneMode}}` or `{{.AllowTeasing}}`, remove those lines manually before upgrading — after the
  upgrade the placeholders render nothing, template execution fails, and the bot stops replying in chats served
  by that template.

### Runtime model selection, interactive participation, and System One decision tools (additive, #128 #157 #158)

Model selection moves from ENV-only routes into SQLite settings (global defaults + per-chat overrides), a System One
decision backend gains opt-in proactive participation and two decision tools, and everything ships behind defaults
that preserve current behavior. Schema version 12 (applied automatically at startup) adds the new columns with
behavior-preserving defaults; no operator action is required for an upgrade that changes nothing.

- **What is new**:
  - `chat_model`, `summarize_model`, `image_recognition_model` (global, with per-chat override for `chat_model`) —
    when set, the stored model overrides the `LLM__FEATURES__*` ENV route for that feature; ENV remains the fallback
    for unset fields, and a global clear action ("Reset to ENV default" in the admin UI) returns a field to the route.
  - **Startup model validation checks the effective selection** (the global override when set, otherwise the ENV
    route) against the backend's served model list. An obsolete ENV route model no longer blocks boot while a
    working runtime override is set — the unused route is reported as a warning instead. An unset override still
    validates the route, so resetting a model to an unavailable ENV fallback fails the check loudly, and a feature
    whose effective model cannot be verified fails the check as before.
  - `default_interaction_profile` / `interaction_profile` — interactive participation presets
    (`non_interactive` by default, so nothing proactive happens until an operator opts in). Enabling any interactive
    profile as the *global* default asks for a scope confirmation in the admin UI (every inheriting chat starts
    participating); per-chat overrides apply directly.
  - `systemone_model` (global default + per-chat override) — the decision model used by proactive participation
    and the `decision_choose` / `decision_assess` tools. Clearing the *global* default ("Clear global default
    model") does **not** disable the backend: chats with explicit per-chat overrides keep their effective model.
    With no override anywhere effective, proactive participation ignores messages and the decision tools are not
    advertised — the backend endpoint itself stays configured.
  - `decision_instructions` (global + per-chat, multi-line, up to 4000 chars) — operator guidance mixed into every
    decision request. A per-chat value of exactly `''` is not representable as "explicitly empty" (empty means
    inherit), the same limitation as every other inheritable string field.
  - New `SYSTEMONE__*` environment section (`BASE_URL`, `API_KEY`, `TIMEOUT` default `60s`,
    `MAX_RESPONSE_BYTES` default 4 MiB, `INPUT_BUDGET_BYTES` default 96 KiB) — see README. The endpoint and its
    credentials deliberately stay deployment configuration; model selection lives in the database.
- **Deployment guidance**: the decision backend must speak the Jev protocol (`POST /v1/systemone`) — llama.cpp
  ≥ b11361 (`llama-server` with a decision GGUF) or llama-swap ≥ v262 (routes by the body `model` field;
  deployments typically require a Bearer token via `SYSTEMONE__API_KEY`). Decision-model suggestions: Laya,
  Julia-1, and Clef are Apache-2.0; OpenJev-27B is CC BY-NC — check the license before deploying commercially.
- **Operator responsibilities**: `SYSTEMONE__INPUT_BUDGET_BYTES` is a composition limit on the serialized request,
  not a fit guarantee — keeping requests inside the decision model's context window and the server's batch limits
  (llama.cpp rejects oversized batches with HTTP 500) is the operator's job. Backends with known cross-request
  concurrency issues (llama.cpp router mode, llama-swap model swapping under parallel decision traffic) may need
  conservative interaction-profile rollouts: proactive evaluation serializes per chat but several chats, explicit
  turns, and decision-tool calls can still overlap on one backend. Consider enabling request-payload logging on
  the backend during initial calibration to see exactly what the bot sends.
- **Calibration caveat**: decision temperatures live in the GGUF metadata, so reported probabilities are not
  guaranteed calibrated; the built-in profile thresholds are heuristic starting points and may need real-world
  tuning for a specific model (profiles are thresholds over relevance/contribution/intrusion/suitability scores —
  start from `Interactive-Reactions-Low` and watch the logs).

## 0.29.1 (2026-11-15) — changes since 0.29.0

### Admin menu is not re-created while a conversation run is active (#148)

The admin menu re-creation added in 0.29.0 (#145) fires ~1.5 s after chat activity goes quiet — the same
delay at which a conversation run's live preview draft appears in private chats, so in an admin DM with an
open session the fresh menu send landed right after the draft and flash-removed it, replacing the tool-status
preview with the admin menu for the whole run. Re-creation is now deferred while a conversation run (LLM/tool
loop) is active in that admin DM (tracked via run-lifecycle events) and happens only after the run finishes.

## 0.29.0 (2026-11-15) — changes since 0.28.0

### Bot's Telegram handle available in chat prompts (#142)

The chat system prompt now knows the bot's own Telegram handle. A new `{{.BotUsername}}` placeholder
(the handle without the leading `@`, from GetMe; empty when unknown) is available to `chat` templates,
and the built-in default template gained a conditional line introducing it
(`Твой username в Telegram: @...`). Schema version 9 (applied automatically) upgrades stored copies of
the previous built-in default; custom templates are untouched — add `{{.BotUsername}}` where you want
the handle to appear (it renders as nothing when unknown, so guard with `{{if .BotUsername}}`).

### Admin menu is re-created when chat activity buries it (#145)

The interactive admin panel's menu message no longer stays scrolled away when other messages
land in the admin chat (bot replies, `/summarize` output, reminders, tool-created polls, the
admin's own messages). After chat activity stays quiet for ~1.5 s, the bot sends a fresh menu
message at the bottom of the chat and deletes the buried one; button sequences stay valid and
session lifetime is unaffected. While an input prompt (ForceReply) or chat-picker keyboard is
awaiting a reply, re-creation is suppressed so the input stays at the bottom. Callback presses
never trigger re-creation (the admin pressing a button proves the menu is visible).

### Startup validates MiniMax, Tavily, and Kagi credentials (#143)

The bot now probes the configured MiniMax VLM key and the configured search
provider keys (Tavily, Kagi, including each chain member) at startup with one
minimal real API call each (bounded at 15 s per probe). A definitive
rejection — the key is refused or the account is out of credits — aborts the
boot with the provider named in the error; transient failures (network,
timeouts, rate limits, upstream errors) are logged and the boot continues.
This catches dead keys at deploy time instead of at first use. Deployments
booting today with invalid or exhausted keys will now exit 1 until the key
is fixed or the feature is disabled. No Sentry DSN validation is added:
sentry-go verifies the DSN format at Init and offers no verification API.
The chat/image LLM tokens keep being validated by the existing model
listing; the Telegram token by GetMe; MCP by its connect handshake.

### The model can react to messages with `set_reaction` (#135)

New `set_reaction` tooluse tool: the model can attach one reaction from a fixed, Telegram-valid emoji
whitelist to messages in the chat (see README, "Model-authored reactions"). The bot's own reactions are
recorded on the history entries of the target messages like user reactions, so later model requests see them
in the same `[reactions: …]` context and can reuse them as outgoing candidates. Guards: already-used
("spent") reaction attempts are rejected before delivery, per-message cooldowns are pruned on ordinary sends,
and ambiguous send outcomes are reported to the model as unknown instead of guessed.

## 0.28.0 (2026-11-14) — changes since 0.27.0

### Live reply previews and collapsible tool history

The bot can now show a live tool-execution preview while generating a reply — a silent temporary message in groups,
a rich-message draft in private chats — and append a collapsible tool-history section to the final reply. See
README.md ("Live reply previews") for behavior details.

- New persistent settings, added by an automatic SQLite migration: global `show_reply_previews` (default **off**),
  `default_preview_mode` (default `tools`), `keep_tool_history` (default **on**); per-chat `preview_mode` and
  `keep_tool_history` (unset = inherit the global value).
- With the master switch off (the migrated default), runtime behavior is unchanged from the previous release: the
  plain typing indicator, no previews, no tool-history block.
- The master switch governs the per-chat fields: overrides stay stored but inert while it is off, and the chat
  admin screens hide the preview rows until it is enabled again.
- LLM token streaming (partial answer text inside the preview) is intentionally **not** part of this release and is
  planned as a follow-up; the internal event infrastructure already carries the event type for it.
- Rollback: redeploying the previous version leaves the new columns in place (they are simply ignored); no manual
  data migration is needed.

## 0.27.0 (2026-11-13) — changes since 0.26.0

### Reactions to bot replies are recorded and shown to the model (#100)

The bot now subscribes to `message_reaction` updates and stores reactions to its own replies on the
conversation history entry; later model requests and history summaries include them with reactor names
(`[reactions: 👍 Alice, 👎 Bob]`). Receive-only, fixed emoji set, no configuration.

- The update stream is now requested explicitly (`message`, `callback_query`, `message_reaction`) instead of
  Telegram's default set. Previously-delivered-but-ignored update types stop arriving; nothing in the old behavior is
  lost, since no handler consumed them.
- **Group chats**: Telegram delivers per-user reaction updates only to bots that are administrators in the chat.
  Deployments where the bot is a plain group member silently see no reactions; private chats are unaffected.
- Rollback is a plain redeploy of the old version: its long polling sends no `allowed_updates`, so Telegram returns to
  the default delivery set.

## 0.26.0 (2026-11-12) — changes since 0.25.0

### Extraction gate tolerates reference-dense pages; backend order is re-ranked per page

Non-breaking behavior changes in article extraction (`/summarize`, `fetch_url_content`, #132):

- The quality gate's link-density penalty now saturates — it grows with the square root of
  the density excess above the allowance — instead of linearly. Reference-heavy pages
  (Wikipedia articles, documentation wikis) legitimately extract at 8–24 links per 1000
  characters, which the linear penalty rejected on every backend, so they always fell to
  rescue mode; the probed long Wikipedia articles now pass the gate directly. At the top of
  that density range only long extractions clear the gate (roughly 36k+ characters with a
  title at 24 links/k); shorter reference-dense pages can still land in rescue mode, where
  the best non-empty result is still delivered. Boilerplate-dominated junk (nav menus, link
  farms) is still rejected — by narrower margins than before, since the saturating penalty
  is strictly weaker at every density: text-heavy boilerplate at moderate densities (up to
  roughly 12–22 links/k depending on length) that the linear penalty rejected now passes
  the gate outright, while high-density link farms (≳30 links/k with little prose) still
  fail.
- The configured backend order is re-ranked per page by built-in evaluators before
  extraction: MediaWiki pages (body markers or a wiki host) favor `readability` over
  `domdistiller`; fetched bodies of 128 KiB or more favor `domdistiller` over `trafilatura`
  (long news pages used to lock in a first-backend truncation that passed the gate).
  `CONTENT__EXTRACT__BACKENDS` keeps its meaning — the registered set, the base order, and
  the tiebreak — and no operator action is needed.
- Rescue-mode tie-break: when nothing passes the quality gate, the delivered result is still
  the best-scoring non-empty extraction, but exact score ties between backends are now
  resolved in the per-page voted order rather than the configured order.

## 0.25.0 (2026-11-11) — changes since 0.24.0 (breaking)

### GoOse extraction backend removed (breaking)

The `goose` extraction backend is gone, replaced by a new `domdistiller` backend
([go-domdistiller](https://github.com/markusmobius/go-domdistiller), a Go port of Chromium's
DOM Distiller).

- **Breaking**: `CONTENT__EXTRACT__BACKENDS` no longer accepts `goose`; a configured list
  containing it fails validation at startup (the error lists the valid names). Drop `goose`
  from the value — the default chain is now `readability,trafilatura,domdistiller`.
- Why: the #127 extraction benchmark shows GoOse pathological on large pages (~1.7 s CPU and
  ~9.6 GB of allocations on a 142 KB fixture) and systematically leaking navigation/comment
  boilerplate into its output, while domdistiller posts the best mean F1 on non-Wikipedia
  pages. Pagination following is disabled in the backend — the pipeline never follows
  next-page links.
- Pages where every configured backend abstains (no extractable text — near-empty stubs,
  some media-only shells) now end in an extraction error, where GoOse previously delivered a
  title-only remnant through the rescue path.

## 0.24.0 (2026-11-11) — changes since 0.23.1 (breaking)

### Auto-summarizer mode

New optional per-chat mode: the bot watches ordinary chat messages for links to long-form content and posts an
automatic summary as a reply to the linking message.

- The database gains `chat_settings.auto_summary_enabled` (nullable) and
  `global_settings.default_auto_summary_enabled` columns (schema version 7). The migration applies automatically at
  startup; no operator action is needed.
- The feature is **off everywhere** after upgrade — enabling it is an explicit per-chat (or global-default) decision
  made in the admin UI.
- New operational variables `BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH` (default `2000`),
  `BOT__AUTO_SUMMARY__URL_COOLDOWN` (default `12h`), and `BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE` (default `3`).
- In groups, Telegram's BotFather privacy mode must be disabled (or the bot promoted to admin) — otherwise the bot
  never receives ordinary group messages and the mode silently no-ops. See the README "Auto-summarizer" section.

### Web content fetching is SSRF-protected by default (breaking)

Article fetching (`/summarize` and the `fetch_url_content` tool) now goes through one shared,
SSRF-hardened fetcher instead of each extraction backend performing its own HTTP requests.

- **Breaking**: URLs pointing into internal networks are refused by default — loopback, private
  ranges (RFC 1918 and IPv6 equivalents), link-local (including cloud metadata endpoints
  `169.254.169.254`), CGNAT (`100.64.0.0/10`), multicast, and unspecified addresses are blocked.
  Installs that previously let the bot read articles from LAN/internal URLs must rework that
  flow; there is no allow-list. Deny lists (`CONTENT__FETCH__DENY_DOMAINS`,
  `CONTENT__FETCH__DENY_CIDRS`) only extend the built-in policy.
- DNS is validated before connecting: every address a host resolves to must pass the policy, so
  DNS rebinding to a private address fails closed.
- Redirects are re-validated per hop and capped at `CONTENT__FETCH__MAX_REDIRECTS` (default `5`);
  exceeding the budget fails the fetch instead of returning the last response.
- Response bodies are capped at `CONTENT__FETCH__MAX_BODY_BYTES` (default 2 MiB) and decoded to
  UTF-8 before extraction (windows-1251/1252, KOI8-R and other legacy encodings now extract
  correctly). Non-HTML responses are rejected early.
- New fetch-related variables: `CONTENT__FETCH__TIMEOUT` (default `10s`, previously a hardcoded
  constant), `CONTENT__FETCH__MAX_BODY_BYTES`, `CONTENT__FETCH__MAX_REDIRECTS`,
  `CONTENT__FETCH__USER_AGENT` (previously unset: Go's default for readability, a desktop Safari
  string for GoOse).
- Proxies are honored via the standard `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` environment
  variables. Note the documented tradeoff: when a proxy is used, destination IP/CIDR validation
  is delegated to the proxy (scheme and deny-domain checks still apply locally); direct
  connections (including `NO_PROXY` matches) always get the full dial-level IP policy. Closing
  this gap is tracked in the issue tracker.

### Extraction pipeline, quality gating, and Markdown output (breaking)

Extraction is now a configurable pipeline (`CONTENT__EXTRACT__BACKENDS`, default
`readability,trafilatura,goose`) run over one fetched page per request, replacing the fixed
"readability primary, GoOse fallback" pair.

- **Breaking**: `/summarize` and `fetch_url_content` now feed the model Markdown rendered from
  the winning extraction (headings, lists, links, tables, code preserved; relative links
  resolved against the final URL) instead of plain text. Summaries of structured articles
  change in character; the plain text rendering is kept as fallback and remains available on
  the result.
- A lightweight quality gate replaces "any non-empty text is success": results dominated by
  navigation/link boilerplate fall through to the next backend; the best-scoring non-empty
  result is still delivered as a rescue when nothing passes, and legitimately short articles
  are never rejected on length alone.
- The readability backend now runs on
  [go-readabilityV2](https://github.com/markusmobius/go-readabilityV2) (the same
  mozilla/readability lineage as the previous Readeck package, tracked against its v2.1.2).
- The new `trafilatura` backend ([go-trafilatura](https://github.com/markusmobius/go-trafilatura))
  adds the strongest extractor in upstream quality benchmarks with its internal fallback
  engines disabled (the pipeline itself is the fallback chain).
- `fetch_url_content` keeps its `text` field name and 2600-rune truncation; the content it
  carries is Markdown when available.
- The GoOse backend itself remains in 0.24.0; its removal (replaced by the new
  `domdistiller` backend) ships in 0.25.0 — see below. The extraction benchmark that drove
  that decision is tracked in issue #127.

## 0.23.0 (2026-11-11) — changes since 0.22.1 (breaking)

All sections below, up to and including the Koanf migration, ship in 0.23.0 and break compatibility
in two places: every environment variable is renamed to the `__`-delimited Koanf scheme, and chat
access becomes an explicit policy. Rename your env vars (see the Koanf section) and review chat
access (see the access policy section) before pulling the new image.
0.23.1 (2026-11-11) re-releases the same application code with only the release pipeline fixed;
there is nothing additional to do when upgrading from 0.23.0.

## Explicit access policy (breaking)

Access control is now an explicit policy instead of the old implicit rule "an empty whitelist means allow everyone".

- The database gains an `access_policy` column (`allowlist` or `allow_all`), migrated to **`allowlist`** for every existing install.
- **Breaking for installs with an empty whitelist**: previously the bot answered every chat; now all ordinary chats are denied until you either add them to the allowlist or explicitly switch the policy to `allow_all`. Installs with a populated whitelist behave exactly as before — entries are preserved and still allowed.
- Admin DMs (`BOT__ADMIN_IDS`) are always exempt, and `BOT__DM_ADMINS_ONLY` keeps working unchanged. Switching the policy never modifies allowlist membership, so you can switch back and forth without data loss.
- **Scheduled reminders are affected**: reminders for chats denied by the new policy stop delivering (their occurrences are skipped and schedules advance); reminders to admin DMs keep working.
- Remediation after upgrade: open `/admin` → *Access* in an admin DM, add the chats you serve, or confirm the switch to `allow_all` there.

## Interactive admin UI replaces the admin commands

The 16 IRC-style admin DM commands are removed. Administration now happens in a Telegram-native interactive panel:
send `/admin` in a private chat with the bot (users listed in `BOT__ADMIN_IDS`).

- Typing a removed command (e.g. `/config_show`) is silently ignored — it never reaches the model.
- Unknown `/commands` are dropped in all chats (debug log only); they never reach the model either.
- Expired, cancelled, or restart-orphaned replies to admin input prompts get a "no longer active" notice instead of
  reaching the model; replies that cannot be classified in admin DMs are dropped the same way (fail closed).
- `/stats` and `/reset` keep working with the same authorization (groups included) but are no longer recorded into
  conversation history or ordinary request statistics. They are advertised only in admin DM command menus; `/admin`
  never appears in group menus.
- Chosen defaults: session lifetime 30 minutes (sliding), pending inputs 10 minutes, 3 attempts on invalid input,
  catalog page size 8, prompt uploads capped at 32 KiB (enforced on actual bytes), prompt view sent as a document
  above ~3500 characters, `/cancel` with nothing pending reopens the dashboard, unreachable added chats are labeled
  "added manually (unverified)", admin screens render as plain text.

Capability map:

| Old command | New home |
|------------|----------|
| `/admin_help` | `/admin` dashboard |
| `/chat_list` | Dashboard → Chats |
| `/config_fields_global`, `/config_fields_chat` | Settings sections list every field with its value |
| `/config_show [chat_id]` | Global or chat settings hub and its sections |
| `/config_set_global <field> <value>` | Global settings → section → field editor (buttons or reply) |
| `/config_set_chat <chat_id> <field> <value>` | Chats → chat → section → field editor |
| `/config_clear_chat <chat_id> <field\|all>` | Field editor `Use global`, or the chat's confirmed resets |
| `/prompt_features` | Dashboard → Prompts |
| `/prompt_show <feature> [chat_id]` | Prompt detail → View |
| `/prompt_set_global <feature> <template>` | Prompt detail → Replace via text |
| `/prompt_set_chat <chat_id> <feature> <template>` | Prompt detail (chat scope) → Replace via text / Upload |
| `/prompt_clear_chat <chat_id> <feature>` | Prompt detail (chat scope) → Use global prompt |
| `/whitelist_add <chat_id>` | Chat settings → Add to allowlist; Access → Add chat (native picker or numeric ID) |
| `/whitelist_remove <chat_id>` | Access screen or chat settings → remove (confirmed) |
| `/whitelist_list` | Access screen |

## DM restrictions (#62)

New optional env var `BOT__DM_ADMINS_ONLY` (default `false` — unset means today's behavior):

- `true`: private-chat messages from users not listed in `BOT__ADMIN_IDS` are silently dropped
  before any processing — nothing is stored in history, cataloged, counted, or answered, and no
  command (including `/summarize`) runs for them. Group/supergroup chats and the existing
  whitelist/interactivity rules are unaffected.
- **Warning:** admins are identified solely by `BOT__ADMIN_IDS`, so enabling the flag with an empty
  `BOT__ADMIN_IDS` drops **all** private messages, including admin commands sent from the operator's
  own DMs. Set `BOT__ADMIN_IDS` first.

## Model-prompted image re-analysis tools (#107/#90 hybrid)

While image recognition is enabled, the model receives two new tools: `list_recent_images` (identify recent
image-bearing messages by `message_id` in the current chat/topic) and `analyze_image` (re-analyze one of those images
under the model's own focused prompt). The baseline cached-description flow is unchanged, and prompt-specific analyses
are never cached or stored.

- No configuration changes: the tools appear only while `LLM__IMAGE_RECOGNITION_ENABLED=true` and work with both
  the `openai_compat` and `minimax_vlm` recognizers.
- Image originals are not stored locally; the bot re-fetches them from Telegram through the `file_id` references
  already kept in ephemeral in-memory history. An image stays analyzable while a reference is reachable from the
  current chat/topic context — the stored history, the current message, or its reply chain — even if the original
  message was trimmed from the stored history. Once no reachable reference remains, the tool reports that
  predictably. A restart drops all previously retained history; images in messages arriving after the restart —
  or quoted in their reply chains — become analyzable again as soon as those references exist.
- Each valid, resolved `analyze_image` invocation can trigger one recognition operation — and only after the
  image download and validation succeed: a failed download, an image over the size bound, or an unsupported
  image type all fail before any recognizer call. Charges depend on the provider and plan (a self-hosted
  OpenAI-compatible backend may be free). Invalid prompts and unresolved images also cause no recognition
  operation, and the model may invoke the tool several times within a single reply:
  `LLM__TOOL_LOOP_MAX_ITERATIONS` bounds model/tool rounds, not the number of tool calls inside one round.
  There is no fixed recognition count per user message.
- Resolution only ever accepts the current message, its reply chain, and the current chat/topic history — never
  model-supplied file IDs, URLs, or paths.

## Image recognition back-ends (MiniMax VLM support)

Image recognition is extracted behind a dedicated recognizer layer. The default configuration is unchanged: the
`openai_compat` recognizer keeps using the multimodal chat model (`LLM__FEATURES__IMAGE_RECOGNITION__MODEL`, inheriting
the chat model) on the conversational backend, and `LLM__IMAGE_RECOGNITION_ENABLED` keeps working exactly as before.

New optional env vars (all additive — one new default applies, see `MAX_IMAGE_BYTES` below):

| Variable                                           | Description                                                                                            | Default                  |
|----------------------------------------------------|--------------------------------------------------------------------------------------------------------|--------------------------|
| `LLM__IMAGE_RECOGNITION__RECOGNIZER`               | `openai_compat` (default) or `minimax_vlm`                                                              | `openai_compat`          |
| `LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES`          | Client-side bound on downloaded image size, in bytes. Must be a positive integer; values `<= 0` are a startup error. Raise it if your users send larger images (e.g. `20971520` for 20 MiB) | `10485760` (10 MiB) |
| `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__BASE_URL`    | MiniMax endpoint base; must match the key's region                                                      | `https://api.minimax.io` |
| `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY`     | MiniMax key; required only when the recognizer is `minimax_vlm` **and** recognition is enabled; never inherited from the OpenAI-compat token | -                        |
| `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__TIMEOUT`     | Per-request HTTP timeout for MiniMax recognition calls; earlier parent-context cancellation can shorten it (see notes below) | `60s`                    |
| `LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__BASE_URL`  | Optional dedicated OpenAI-compatible endpoint for recognition. Empty reuses the conversational backend and its token. When set, recognition uses this endpoint with its own `API_TOKEN` — the conversational token is not reused | empty                    |
| `LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__API_TOKEN` | Token for the dedicated endpoint; only valid together with its `BASE_URL`                              | empty                    |

The dedicated OpenAI-compatible endpoint (like the default route) still selects its model with
`LLM__FEATURES__IMAGE_RECOGNITION__MODEL`, inherited from `LLM__FEATURES__CHAT__MODEL` when unset —
make sure the model exists on whichever endpoint serves recognition.

Example — MiniMax as the recognizer:

```env
LLM__IMAGE_RECOGNITION_ENABLED=true
LLM__IMAGE_RECOGNITION__RECOGNIZER=minimax_vlm
LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY=your-minimax-key
# optional: LLM__IMAGE_RECOGNITION__MINIMAX_VLM__BASE_URL=https://api.minimaxi.com  (China region)
```

Example — a dedicated OpenAI-compatible endpoint just for recognition:

```env
LLM__IMAGE_RECOGNITION_ENABLED=true
LLM__IMAGE_RECOGNITION__RECOGNIZER=openai_compat
LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__BASE_URL=https://vision.example.com/v1
LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__API_TOKEN=your-vision-token
LLM__FEATURES__IMAGE_RECOGNITION__MODEL=your-vision-model
```

Behavior changes to be aware of:

- The MiniMax per-request timeout (`LLM__IMAGE_RECOGNITION__MINIMAX_VLM__TIMEOUT`, default `60s`) can be
  shortened by earlier parent-context cancellation. `analyze_image` runs inside the tool loop under
  `BOT__PROCESSING_TIMEOUT` (default `30s`) and shares its remaining budget, so raise that too when you want
  longer tool-driven analyses. The initial baseline description of an incoming image is hydrated before that
  processing deadline is applied, so `BOT__PROCESSING_TIMEOUT` is not a universal limit on image processing.

- Image MIME types are now detected from the image's leading byte signature (JPEG/PNG/WebP accepted; other formats
  are rejected locally). Previously the bot hardcoded `image/jpeg`. Signature detection selects the format — it is
  not an integrity check of the image data.
- Telegram file downloads and recognition input are bounded by `LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES`
  (a bot-side limit, independent of any provider-side limits). Files whose advertised size exceeds the
  bound are skipped without downloading; unknown or underreported sizes are bounded during the download itself
  (the download is stopped once the transferred data is known to exceed the bound).
- With recognition disabled (`LLM__IMAGE_RECOGNITION_ENABLED=false`) or a model-free recognizer (`minimax_vlm`)
  selected, the startup check no longer requires an image model to be present. Previously the bot refused to boot
  when the image model was missing even with recognition disabled. With a dedicated image endpoint configured, the
  image model is checked against that endpoint, not the conversational one.
- The MiniMax route uses no image LLM model and reports no token usage; because usage is unknown, its requests
  are not tracked in the token/cost statistics (`/stats` unchanged for the OpenAI-compatible route).

## Bot output now uses Telegram Rich Messages

LLM replies, `/summarize` and `/stats` output are sent as [Rich Messages](https://core.telegram.org/bots/api)
(rich-message sending was introduced in
[Bot API 10.1](https://core.telegram.org/bots/api-changelog#june-11-2026)) and render GitHub Flavored
Markdown natively: headings, tables, task lists, footnotes, spoilers and code fences now look the way
the model intended them. The reply limit rose from 4000 to 32768 characters; over-length replies are
cropped with an ellipsis as before.

Self-hosted Bot API endpoints need a build that supports the rich-message method. Against an older
endpoint the rich send simply fails and the automatic fallback below is used — upgrade the endpoint
to get rich output.

The old MarkdownV2 sanitizer pipeline is kept as an automatic per-message fallback: when a rich
message send fails for any reason, the reply is re-sent through the legacy pipeline (still subject
to the legacy 4000-character limit) before the plain error message. Crops on either path reserve
room for appended suffixes such as the `/summarize` source link, so the suffix always survives.
There are no configuration changes.

Requirements: `telego` upgraded v1.8.0 → v1.12.1; Go ≥ 1.27.3 is now needed to build.

## Optional external MCP tool servers (Streamable HTTP)

The bot can now connect to one or more external [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) servers over the Streamable HTTP transport and expose their tools to the LLM alongside the built-ins.
Each remote tool is registered under the namespaced name `mcp_<server>__<tool>` (lowercased and
`[a-z0-9_]`-normalized). MCP is off by default (`MCP__ENABLED=false`); nothing is required to keep using the
bot as before. When servers are configured while the flag is left disabled, the bot logs a warning at startup and
runs without MCP tools; per-server validation is skipped while disabled, so a forgotten enable flag cannot block boot.

New env vars (`MCP__ENABLED`, plus per-server `MCP__SERVERS__<NAME>__*`):

| Variable                                    | Description                                                                                               |
|---------------------------------------------|-----------------------------------------------------------------------------------------------------------|
| `MCP__ENABLED`                              | Master switch; MCP tools are registered only when `true`.                                                 |
| `MCP__SERVERS__<NAME>__URL`                 | Streamable HTTP endpoint (e.g. `https://mcp.example.com/mcp`)                                             |
| `MCP__SERVERS__<NAME>__HEADERS__<SEG>`      | HTTP header; multiple segments after `HEADERS` join with `-` (e.g. `X__API__KEY` = `X-Api-Key`).          |
| `MCP__SERVERS__<NAME>__INSECURE`            | Allow plain `http://` for this server.                                                                    |
| `MCP__SERVERS__<NAME>__TIMEOUT`             | Per-tool-call timeout (Go duration, default `15s`); caps tool calls, not the standing connection.         |
| `MCP__SERVERS__<NAME>__INVOCATION_POLICY`   | Default invocation policy: `discretionary`, `discretionary_paid`, or `explicit_request_only`.             |
| `MCP__SERVERS__<NAME>__SIDE_EFFECTING`      | Force `true`/`false` for the side-effecting flag.                                                         |
| `MCP__SERVERS__<NAME>__RESULT_CHAR_BUDGET`  | Maximum characters of a tool result forwarded to the model (default `3500`); must be positive when set.   |
| `MCP__SERVERS__<NAME>__ALLOWED_TOOLS`       | Whitelist of tool names to expose. Misnamed entries fail at startup.                                      |
| `MCP__SERVERS__<NAME>__RESTRICTED_TOOLS`    | Deny-list of tool names to drop. Misnamed entries fail at startup.                                        |
| `MCP__SERVERS__<NAME>__OPTIONAL`            | When `true`, a connection failure on startup is logged and skipped instead of aborting the bot.           |

Notable behaviours:

- HTTPS is the default per server; `INSECURE=true` is required to use a `http://` URL.
- Entries in `ALLOWED_TOOLS` or `RESTRICTED_TOOLS` that the server does not advertise are a hard startup error
  for non-optional servers (catches typos early).
- Header names are given as path segments after `HEADERS`: multiple segments join with `-`
  (`HEADERS__X__API__KEY=v` sends `X-Api-Key`), while a single segment keeps its literal underscores
  (`HEADERS__X_API_KEY=v` sends `X_Api_Key`).
- `TIMEOUT` has no upper limit (slow tools such as browser automation can use `120s` or more); it caps individual
  tool calls, not the standing server connection.
- `RESULT_CHAR_BUDGET` must be a positive integer when set; values `<= 0` are a startup configuration error.
- The default invocation policy is `discretionary` for tools with `readOnlyHint=true`, and `explicit_request_only`
  otherwise. `discretionary_paid` behaves like `discretionary` but tells the model to reserve the tool for calls
  that need accuracy or freshness, since each call consumes a paid external resource.
  Tools are considered side-effecting unless `readOnlyHint=true` or the operator overrides the flag;
  `destructiveHint=false` does not imply that a tool is read-only.
- A successful `MCP__SERVERS__*` config registers only the namespaced tools; the built-in toolset is untouched.
- STDIO transport is intentionally not supported in this iteration; only Streamable HTTP is wired.

## Configuration loader migrated to Koanf (env var path delimiter changed to `__`)

The hand-rolled environment loader was replaced with
[`knadh/koanf`](https://github.com/knadh/koanf) v2 using its
[`env/v2`](https://pkg.go.dev/github.com/knadh/koanf/providers/env/v2) provider.
The provider splits env var names on a `__` delimiter to build a config path
through the `Config` struct; snake_case `_` inside a single path segment is
preserved as-is. As a result, every bot env var has been renamed.

This is a breaking change. Containers started with the old env var names will
silently fall back to defaults (or fail to boot when a required value is
missing). Rename every variable in your deployment before pulling the new
image.

The full mapping:

| Old (single underscore)                          | New (double underscore)                              |
|--------------------------------------------------|------------------------------------------------------|
| `TELEGRAM_TOKEN`                                 | `BOT__TELEGRAM__TOKEN`                               |
| `LLM_BACKEND_OPENAI_COMPAT_BASE_URL`             | `LLM__BACKENDS__OPENAI_COMPAT__BASE_URL`             |
| `LLM_BACKEND_OPENAI_COMPAT_API_TOKEN`            | `LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN`            |
| `LLM_FEATURE_CHAT_MODEL`                         | `LLM__FEATURES__CHAT__MODEL`                         |
| `LLM_FEATURE_SUMMARIZE_MODEL`                    | `LLM__FEATURES__SUMMARIZE__MODEL`                    |
| `LLM_FEATURE_IMAGE_RECOGNITION_MODEL`            | `LLM__FEATURES__IMAGE_RECOGNITION__MODEL`            |
| `LLM_IMAGE_RECOGNITION_ENABLED`                  | `LLM__IMAGE_RECOGNITION_ENABLED`                     |
| `LLM_TOOL_LOOP_MAX_ITERATIONS`                   | `LLM__TOOL_LOOP_MAX_ITERATIONS`                     |
| `LLM_UNCOMPRESSED_HISTORY_LIMIT`                 | `LLM__UNCOMPRESSED_HISTORY_LIMIT`                   |
| `LLM_HISTORY_SUMMARY_THRESHOLD`                  | `LLM__HISTORY_SUMMARY_THRESHOLD`                    |
| `BOT_ADMIN_IDS`                                  | `BOT__ADMIN_IDS`                                    |
| `BOT_PROCESSING_TIMEOUT`                         | `BOT__PROCESSING_TIMEOUT`                           |
| `STATE_MAX_BYTES`                                | `STATE__MAX_BYTES`                                  |
| `STATE_HISTORY_MAX_BYTES`                        | `STATE__HISTORY_MAX_BYTES`                          |
| `STATE_HISTORY_STREAMS_MAX`                      | `STATE__HISTORY_STREAMS_MAX`                        |
| `STATE_IMAGE_CACHE_MAX_BYTES`                    | `STATE__IMAGE_CACHE_MAX_BYTES`                      |
| `STATE_IMAGE_CACHE_TTL`                          | `STATE__IMAGE_CACHE_TTL`                            |
| `SENTRY_DSN`                                     | `SENTRY__DSN`                                       |
| `LOG_LEVEL`                                      | `LOG__LEVEL`                                        |
| `PERSISTENT_STORE_PATH`                          | `PERSISTENT__STORE_PATH`                            |
| `PROVIDER_TAVILY_API_KEY`                        | `PROVIDERS__TAVILY__API_KEY`                        |
| `PROVIDER_KAGI_API_KEY`                          | `PROVIDERS__KAGI__API_KEY`                          |
| `SEARCH_BACKEND`                                 | `SEARCH__BACKEND`                                   |
| `SEARCH_BACKEND_CHAIN`                           | `SEARCH__CHAIN`                                     |

Notes:

- `PROVIDER_*` is now `PROVIDERS__*` (the key was previously singular).
- `SEARCH_BACKEND_CHAIN` was folded into the `SEARCH__CHAIN` config field
  (the `SEARCH_BACKEND__CHAIN` sub-key is no longer supported).
- Defaults are unchanged. See `README.md` for the current defaults and the
  full env var table.

The `internal/config.Load()` signature changed from `Load() *Config` to
`Load() (*Config, error)`. Errors are returned when an env value is present
but cannot be parsed (e.g. an integer that fails to convert). Callers must
handle the new error return.

### Value parsing semantics changed

- Booleans: parsed with `strconv.ParseBool` semantics, so `TRUE`, `True`, `t`, and `1`
  all mean true. Previously anything but the exact string `true` meant false, so
  `LLM__IMAGE_RECOGNITION_ENABLED=TRUE` (or `=1`), which used to leave image recognition
  disabled, now enables it. Values like `off`/`on` previously silently meant false; they
  now abort startup.
- Integers: parsed in base 10, so leading zeros no longer switch to octal (`010` is 10,
  `08` is 8). A value that fails to parse is a hard startup error instead of silently
  falling back to the default.
- `BOT__ADMIN_IDS`: an unparseable entry is a fatal startup error. The old loader
  silently skipped it, which could silently drop an admin's access.
- An environment variable whose path collides with a config section of mismatched type
  (e.g. `MCP__SERVERS=prod`) now aborts startup. Unknown top-level prefixes (`FOO__BAR`)
  are still ignored.

## 2026-05-18 Changes against previous stable version.

These notes are for users upgrading from previous stable to the latest version that introduces persistent admin configuration, privacy-bounded in-memory state, tool-assisted chat, reminders, optional web search, and OpenAI-compatible-only LLM access.

### LLM Configuration

The bot uses only an OpenAI-compatible LLM API

Replace the old flat variables:

- `OPENAI_API_BASE_URL` -> `LLM_BACKEND_OPENAI_COMPAT_BASE_URL`
- `OPENAI_API_TOKEN` -> `LLM_BACKEND_OPENAI_COMPAT_API_TOKEN`
- `MODEL_TEXT_REQUEST` -> `LLM_FEATURE_CHAT_MODEL`
- `MODEL_SUMMARIZE_REQUEST` -> `LLM_FEATURE_SUMMARIZE_MODEL`
- `MODEL_IMAGE_RECOGNITION` -> `LLM_FEATURE_IMAGE_RECOGNITION_MODEL`

Remove these branch-only backend routing variables if you tested an earlier revision of this update:

- `LLM_BACKEND_OLLAMA_BASE_URL`
- `LLM_FEATURE_CHAT_BACKEND`
- `LLM_FEATURE_SUMMARIZE_BACKEND`
- `LLM_FEATURE_IMAGE_RECOGNITION_BACKEND`
- `LLM_FEATURE_TOOL_USE_BACKEND`

If you run Ollama, point the bot at Ollama's OpenAI-compatible endpoint:

```env
LLM_BACKEND_OPENAI_COMPAT_BASE_URL=http://ollama.localhost:11434/v1
LLM_BACKEND_OPENAI_COMPAT_API_TOKEN=dummy
LLM_FEATURE_CHAT_MODEL=gemma4:e4b
```

`LLM_FEATURE_CHAT_MODEL` is required and must be set explicitly, including in Docker deployments. The container image no longer provides baked-in model defaults.

`LLM_FEATURE_SUMMARIZE_MODEL` and `LLM_FEATURE_IMAGE_RECOGNITION_MODEL` inherit `LLM_FEATURE_CHAT_MODEL` when unset or empty. Set them only when you intentionally want summarization or image recognition to use different models.

### Persistent Store And Admin Configuration

The bot now uses SQLite for operator-managed configuration and durable reminders.

Set or mount:

- `PERSISTENT_STORE_PATH`

Default: `/data/db.sqlite`

Use a durable path outside the project directory. In containers, mount a volume at `/data` or override the path explicitly.

These prompt and persona environment variables were removed:

- `PROMPT_CHAT`
- `PROMPT_SUMMARIZE`
- `PROMPT_IMAGE_RECOGNITION`
- `RESPONSE_LANGUAGE`
- `RESPONSE_GENDER`
- `MAX_SUMMARY_LENGTH`

Their defaults are seeded into SQLite on first boot. Manage prompts, response language, persona settings, whitelist entries, and per-chat overrides from Telegram admin DMs.

`BOT_ADMIN_IDS` is now the trust root for admin access. If it is empty, admin controls are disabled.

Chat interactivity is disabled by default. Enable it from an admin DM, for example:

- `/config_set_global default_interactivity_mode mentions_or_replies`
- `/config_set_chat <chat_id> interactivity_mode mentions_only`

Per-chat persona overrides now use `character_name` instead of `alias`:

- old: `/config_set_chat <chat_id> alias <name>`
- new: `/config_set_chat <chat_id> character_name <name>`

Existing SQLite `chat_settings.alias` values migrate automatically to `chat_settings.character_name`. Custom chat
prompt templates should keep using `{{.CharacterName}}`; `{{.Alias}}` is not exposed.

### State And History

The bot now keeps privacy-bounded in-memory chat state, image cache data, summaries, and history indexes.

The old history size variable was removed:

- `STATE_HISTORY_MESSAGES_PER_STREAM`

Use these state limits instead:

- `STATE_MAX_BYTES`
- `STATE_HISTORY_MAX_BYTES`
- `STATE_HISTORY_STREAMS_MAX`
- `STATE_IMAGE_CACHE_MAX_BYTES`
- `STATE_IMAGE_CACHE_TTL`

The in-memory history store keeps full raw per-scope history until the configured memory limits force trimming or stream eviction. `LLM_UNCOMPRESSED_HISTORY_LIMIT` still controls how many newest messages are sent verbatim to the model.

### Tool-Assisted Chat

Ordinary chat replies now always use the tool-capable chat workflow. This is a breaking change: `LLM_FEATURE_CHAT_MODEL` must support OpenAI-compatible tool calls, or ordinary chat requests will fail at runtime.

Removed variable:

- `LLM_FEATURE_TOOL_USE_MODEL`

If you customized the old `tool_use` prompt template, move the relevant content manually into the `chat` prompt template. Existing custom `tool_use` rows are not copied or used. Existing `chat` prompt templates are upgraded automatically only when they exactly match the previous built-in default.

New variable:

- `LLM_TOOL_LOOP_MAX_ITERATIONS`

Default: `6`

The current tool set includes:

- `fetch_url_content`
- `search_web`
- `search_history`
- `get_conversation_summary`
- `get_current_time`
- `datetime_math`
- `datetime_format`
- `get_chat_activity_window`
- `get_history_bounds`
- `get_message_thread_context`
- `send_poll`
- `send_quiz`
- `send_dice`
- `list_chat_schedule`
- `add_schedule_item`
- `remove_schedule_item`

`/summarize` still uses the direct extractor-plus-summary workflow and does not depend on the tool loop.

### Reminders

Reminder tools are implemented and persist through SQLite.

Supported behavior:

- one-shot reminders use exact RFC3339 timestamps internally
- recurring reminders support interval days, interval weeks, weekday rules, and monthly rules
- calendar-based reminders require an IANA timezone such as `Europe/Moscow`
- reminders survive restarts and are delivered back into the original chat topic when `topic_id` is present
- after downtime, recurring reminders emit only the latest missed occurrence and then continue on schedule

### Optional Web Search

External web search is disabled by default.

New variables:

- `SEARCH_BACKEND`
- `SEARCH_BACKEND_CHAIN`
- `PROVIDER_TAVILY_API_KEY`
- `PROVIDER_KAGI_API_KEY`

Set `SEARCH_BACKEND` to one of:

- `none`
- `tavily`
- `kagi`
- `chain`

When using `SEARCH_BACKEND=chain`, set `SEARCH_BACKEND_CHAIN` to a comma-separated ordered list such as:

```env
SEARCH_BACKEND_CHAIN=tavily,kagi
```

If `SEARCH_BACKEND` is unset or set to `none`, the `search_web` tool is not exposed to the model.
