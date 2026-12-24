# Runtime settings in the admin menu (#139)

Behavioral limits and choices that administrators tune live in SQLite and are
edited from the admin menu, so changing them never needs a restart (which
would also drop the in-memory history). Deployment configuration stays in the
environment: endpoints, credentials, MCP servers, memory budgets, admin
identities, fetch deny lists and the other hard toggles.

## 1. Approaches considered

| Approach | Trade-off | Outcome |
|---|---|---|
| Keep ENV as the default, the DB overrides it ("Reset to ENV default") | No upgrade steps, but every value has two sources | Rejected |
| ENV as a ceiling, the DB value bounded by it | Matches "bounded by deployment limits", keeps two sources | Rejected |
| Import once, then retire the ENV variables | One source per value; a breaking change with an upgrade note | **Chosen** |

Schema migration v18 copies the current value of each retired variable into
the global settings row, or a hard-coded default when it is unset. The
migration file explains every hard-coded number. From then on the bot no
longer reads those variables; at startup one WARN lists every set variable
under the bot's prefixes that the configuration does not read, by name only.

Migration rules for retired values:

- A value that does not parse becomes the default; a value out of range is
  clamped to the nearest bound. A WARN names the variable, never the value.
- A negative value becomes the default. `BOT__PROCESSING_TIMEOUT=0` ("no
  deadline") becomes the 15-minute maximum; `LLM__TOOL_LOOP_MAX_ITERATIONS<=0`
  meant the default of 6 and stays 6.
- The `LLM__` history-limit aliases win over the `BOT__` names, as before.
- Model routes: the effective model of every feature stays the same. The
  global chat model is filled from `LLM__FEATURES__CHAT__MODEL` when empty; the
  summarize and image-recognition columns are filled only when their effective
  model today differs from the chat model they would fall back to afterwards.

## 2. Settings

All are global-only, except image recognition, describing images before
deciding and scheduled tasks, which also have a per-chat override. Values are resolved once per operation into a snapshot: a change
never affects a request that is already running.

| Setting | Kind | Range | Default | Former ENV | Section |
|---|---|---|---|---|---|
| Tool-call rounds | int | 1–20 | 6 | `LLM__TOOL_LOOP_MAX_ITERATIONS` | Tools ▸ General |
| Proactive sticker cooldown | duration | 0–1h (0 off) | 30s | — (constant) | Tools ▸ General |
| Processing timeout | duration | 10s–15m | 30s | `BOT__PROCESSING_TIMEOUT` | Replies & history |
| History window | int | 0–200 (0 = full history, no summaries) | 15 | `BOT__UNCOMPRESSED_HISTORY_LIMIT` | Replies & history |
| Summarize threshold | int | 1–100 | 5 | `BOT__HISTORY_SUMMARY_THRESHOLD` | Replies & history |
| Decision history | int | 1–100 | 10 | — (new) | Interactivity |
| Decision timeout | duration | 5s–5m | 60s | `SYSTEMONE__TIMEOUT` | Interactivity |
| Decision request size | bytes | 8 KiB–1 MiB | 96 KiB | `SYSTEMONE__INPUT_BUDGET_BYTES` | Interactivity |
| Describe images before deciding | bool + chat override | — | off | — (new, #232) | Interactivity |
| Minimum article length | int (characters) | 100–100000 | 2000 | `BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH` | Link summaries |
| Repost cooldown | duration | 1m–720h | 12h | `BOT__AUTO_SUMMARY__URL_COOLDOWN` | Link summaries |
| Links per message | int | 1–10 | 3 | `BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE` | Link summaries |
| Image recognition | bool + chat override | — | on | `LLM__IMAGE_RECOGNITION_ENABLED` | Tools ▸ Images |
| Image recognizer | openai_compat / minimax_vlm | — | openai_compat | `LLM__IMAGE_RECOGNITION__RECOGNIZER` | Tools ▸ Images |
| Generation cooldown | duration | 0–24h (0 off) | 60s | `IMAGE_GENERATION__CHAT_COOLDOWN` | Tools ▸ Images |
| Generation timeout | duration | 10s–5m | 60s | `IMAGE_GENERATION__TIMEOUT` | Tools ▸ Images |
| Parallel generations | int | 1–16 | 2 | `IMAGE_GENERATION__MAX_CONCURRENT` | Tools ▸ Images |
| Search providers | ordered list | 0–2 | none | `SEARCH__BACKEND`, `SEARCH__CHAIN` | Tools ▸ Web |
| Extractors | ordered list | 1–3 | readability, trafilatura, domdistiller | `CONTENT__EXTRACT__BACKENDS` | Tools ▸ Web |
| Fetch timeout | duration | 1s–2m | 10s | `CONTENT__FETCH__TIMEOUT` | Tools ▸ Web |
| Fetch size limit | bytes | 64 KiB–32 MiB | 2 MiB | `CONTENT__FETCH__MAX_BODY_BYTES` | Tools ▸ Web |
| Fetch redirects | int | 1–20 | 5 | `CONTENT__FETCH__MAX_REDIRECTS` | Tools ▸ Web |
| Fetch user agent | text (printable ASCII, ≤ 512) | — | desktop Firefox | `CONTENT__FETCH__USER_AGENT` | Tools ▸ Web |
| Scheduled tasks | bool + chat override | — | off | — (new, #175) | Tools ▸ Scheduled tasks |
| Tasks per chat | int | 1–50 | 5 | — (new, #175) | Tools ▸ Scheduled tasks |
| Pause after failures | int | 0–100 (0 = never pause) | 3 | — (new, #175) | Tools ▸ Scheduled tasks |
| Scheduled task timeout | duration | 0–30m (0 = processing timeout) | 0 | — (new, #175) | Tools ▸ Scheduled tasks |
| Log level | debug / info / warn / error | — | info | `LOG__LEVEL` | ⚙ System |
| Audit log retention | int (days) | 0–3650 (0 = keep forever) | 180 | — (new, #117) | ⚙ System |
| Chat / summarize / image recognition model | model name | — | — | `LLM__FEATURES__*__MODEL` | Models |

Notes:

- **Decision history** caps the messages the System One decision sees.
  Decisions used to receive the whole reply window, and long histories made the
  decision backend fail. With a limit below the retained tail, messages between
  the earlier summary and the last N are not shown to the decision model.
- **Decision timeout** and **Processing timeout** are independent budgets of a
  proactive operation (#232): the decision is bounded by the decision timeout
  alone, and a reaction or reply that follows gets a fresh processing timeout.
  With *Describe images before deciding* on, the recognition before the decision
  is bounded by the processing timeout, once per message. Explicit turns use the
  processing timeout for the whole turn, as before. A chat's messages are
  handled one at a time, so the worst-case hold per chat is recognition +
  decision + action.
- **Images of a request to the bot** (#222) are described before the turn's
  processing timeout starts. The image of the message and the image of the
  message it replies to each get one processing timeout for the download
  (getFile and the file transfer together) and another for the recognition
  call, so with both images uncached a request can take up to four processing
  timeouts before the turn begins.
- **Decision request size** applies to proactive decisions; the decision tools
  keep their own fixed budget.
- **Search providers** lists only providers whose API key is set
  (`PROVIDERS__*__API_KEY`). A stored provider whose key was later removed is
  skipped per request and shown as "no API key". An empty list turns search
  off; the per-chat web search switch remains the permission. At startup each
  selected provider with a key is probed on its own; one that rejects its key
  (refused or out of credits) is skipped with a WARN and shown as "API key
  rejected at start" until the key is fixed and the bot restarts. The bot
  still starts: the selection lives in the database, and a bot that cannot
  start could not be reconfigured. Transient probe failures keep the provider.
- **Image recognizer**: MiniMax can only be selected while its API key is set.
  If MiniMax is stored but the key is missing, or the key is rejected at
  startup, recognition is off at runtime (the stored choice is kept) and the
  Images section and a startup WARN say why. Images are never sent to a
  recognizer the administrator did not pick.
- **Models**: there is no environment fallback any more. Without a chat model
  the bot still starts with a startup WARN and a Sentry message; explicit turns
  and /summarize answer that no model is selected, and the dashboard warns.
  Proactive turns and link summaries do not start, and history compaction and
  image description skip without reporting an error. Summarize and image
  recognition fall back to the global chat model. A model list that cannot be
  fetched at startup still stops the boot.
- **Log level**: applied as soon as the database is open, before the Telegram
  checks. Only the lines before that use info. While it is debug, the
  dashboard warns: debug logs may contain private details.

- **Scheduled tasks** (#175; see `docs/specs/scheduled_tasks.md`): the switch is off globally and a chat may override it either way. Off
  hides the creation tool; existing tasks are kept and skipped. **Tasks per
  chat** caps the scheduled tasks of one chat (active and paused ones
  count; failed and finished ones do not; lowering it never removes tasks). **Pause after failures** pauses a task
  after that many failed runs in a row, 0 never. **Scheduled task timeout**
  bounds one run; 0 uses the processing timeout. These values are resolved when
  a run starts, like every other snapshot.
- **Audit log retention** (`audit_retention_days`): how long the administrative
  audit log keeps its records. The bot deletes older records at start and once a
  day, using the value at that time; lowering it takes effect at the next run, 0
  keeps everything. See `docs/specs/admin_audit_log.md`.

## 3. Admin menu

```
🌍 Global settings
  [👤 Persona ›]          [🤖 Models ›]
  [🧠 Interactivity ›]    [💬 Replies & history ›]
  [📰 Link summaries ›]   [🛠 Tools ›]
  [📝 Prompts ›]          [⚙ System ›]       System: global only

🛠 Tools
  [⚙ General ›] [🔍 Web ›] [🖼 Images ›] [🕛 Scheduled tasks ›]
```

Every setting shows a help text and its constraints ("Range 10s–15m · default
30s") on its section screen and in its editor. Numbers and durations are
edited with preset buttons or typed input; ordered lists with on/off and
up/down buttons. Options that cannot be used in this deployment are shown
with the reason and cannot be selected.
