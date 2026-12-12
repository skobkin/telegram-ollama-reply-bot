# Web admin UI (#240)

The settings outgrew the Telegram `/admin` menu: one setting per screen is slow when a large part of the
configuration has to be reviewed or changed. The bot binary serves a second admin UI over HTTP: server-rendered pages,
one stylesheet, a small optional script, everything embedded in the binary (no build step, no framework, no third-party
scripts, fonts or CDN requests). Admins sign in with Telegram and are the users listed in `BOT__ADMIN_IDS`. The code
is in `internal/web` (pages, sessions, CSRF), `internal/web/auth/telegramoidc` (sign-in client), `internal/web/stats`
(statistics views) and `internal/httpserver` (the listener).

## 1. Purpose and boundaries

- Review and change many settings on one page, global and per chat, with a review step before anything is saved.
- A status page as the landing page, statistics views designed for a browser, prompts with a diff, chats, an overrides
  overview and access.
- TLS is not the bot's job: a reverse proxy terminates it.
- Not in scope: bulk chat actions, prompt file upload and download (a text area has no Telegram length limit), a JSON
  API for other tools, time trends in statistics (the data has no time buckets), retiring the Telegram menu, and the
  sticker catalog (it stays in the Telegram menu).

Never shown by any page, and never written to a log line at normal levels:

- chat history, summaries or message text;
- endpoint URLs, credentials, tokens or the client secret;
- admin user IDs. The web UI writes none to any log line, at any level; who made a change is recorded only in the
  stored audit fields (`updated_by`), as with the Telegram menu. The statistics reset line, for example, names the
  dataset and the outcome, not the admin.

Chats are named by what the chat catalog holds (title, display name or username), as in the Telegram menu. The
statistics pages go further: a private chat (a positive chat ID, which is the user's ID) is printed as "Private chat" and
never listed or linked, and a group is printed by its numeric ID.

Never stored: web users or sessions in the database (sessions are in memory) and endpoint URLs or credentials as
database fields (see the configuration boundary in `AGENTS.md`). The UI adds no table and no migration.

## 2. Configuration (ENV)

Deployment configuration only (`internal/config/web.go`); the web UI has no runtime-tunable settings of its own.

| Variable | Meaning | Validation |
|---|---|---|
| `HTTP__LISTEN_ADDR` | Listener address, `host:port`. Empty: no listener. It can run without the web UI, serving only `GET /healthz`. | Port 1-65535. The bot fails the start if it cannot bind. |
| `WEB__ENABLED` | Serve the web UI on the listener. Default `false`. | With `true`, the next three must be valid, else the bot refuses to start. Without it they are not checked. |
| `WEB__PUBLIC_URL` | Origin the admin's browser opens the UI at. | Absolute origin, no path, query, fragment or credentials. `https`; plain `http` only for `localhost` and `127.0.0.1`. A trailing slash is stripped. |
| `WEB__OIDC__CLIENT_SECRET` | Client Secret of the bot's Telegram Login setup. | Not blank. Registered in `newSecretScrubber`; error texts never quote it. |

The OAuth client ID is the bot's numeric Telegram ID, taken from the verified bot identity at startup, not from ENV.
`HTTP` and `WEB` are prefixes of the unread-ENV check, so a mistyped name under them (for example `HTTP__LISTEN`) is
listed by name at startup and on the status page.

Listener limits (`internal/httpserver`): header read timeout 10 s, read timeout 30 s, write timeout 60 s, idle timeout
120 s, request headers up to 64 KiB, request body up to 1 MiB (an oversized declared body gets 413), graceful stop
within 5 s after the app context is canceled. A multipart form keeps at most 1 MiB in memory.

### Health endpoint

`GET /healthz` needs no authentication and returns one state word and nothing else, `text/plain` with
`Cache-Control: no-store`: `ok` with status 200, `starting` with status 503. Other methods get 405. The listener starts
right after logging and error reporting are up, so a bot stuck in startup answers `starting`; the web UI is mounted
later, just before the bot reports `ok`, and until then every other path answers 404. `app health bot` reads only
`HTTP__LISTEN_ADDR`, dials loopback (a wildcard host becomes `127.0.0.1` or `::1`) without proxies or redirects, prints
the state and exits 0 for `ok` and `paused`, 1 for `starting`, no answer or no listener. The image has no default
`HEALTHCHECK` (the listener is off by default); the README shows a compose snippet.

REBASE(#231): the history daemon adds a `paused` state, served with status 200 (restarting a paused bot does not fix a
history outage). `app health bot` already exits 0 for it; nothing produces it yet. The places are marked
`// REBASE(#231):` in `internal/httpserver/health.go`, `internal/app/health.go` and `internal/app/app.go`.

## 3. Routes

Every route except the first block needs a signed-in administrator. `{id}` is a chat ID in canonical decimal form (a
non-zero int64; anything else is a 404). A chat the bot has not seen opens as `chat <id>`.

| Method | Path | Page and notes |
|---|---|---|
| GET | `/healthz` | Health state word (section 2). Served by the listener, not by the web UI handler. |
| GET | `/auth/login` | Sign-in page; a signed-in admin is redirected to `/status`. |
| POST | `/auth/login` | Starts the Telegram sign-in and redirects to Telegram. No session exists yet, so it needs only the Origin check. |
| GET | `/auth/callback` | Telegram's return. Verifies, creates the session, redirects to `/status`. Rate limited on failures. |
| GET | `/static/{file}` | Embedded assets under content-hashed names (`app.<hash>.css`, `app.<hash>.js`). No session. Unknown names are a plain 404. |
| POST | `/auth/logout` | Ends the session, clears the cookie, redirects to `/auth/login`. |
| GET | `/` | Redirects to `/status`. |
| GET | `/status` | Status page (section 8). |
| GET | `/global/settings` | Every section on one page, with anchor navigation. |
| POST | `/global/settings/review` | Validates the submitted form and shows the review (old to new). Nothing is written. |
| POST | `/global/settings/edit` | Back from the review to the form with the changes in it. |
| POST | `/global/settings/save` | Applies the reviewed changes as one batch. A stale field gives 409 and the review again. |
| GET | `/global/prompts` | The prompt templates and the decision instructions, with their source. |
| GET | `/global/prompts/{feature}` | Editor with the diff against the built-in text (instructions: against no instructions). |
| POST | `/global/prompts/{feature}` | Saves one prompt (section 8). |
| POST | `/global/prompts/{feature}/reset` | Restores the built-in template, or clears the decision instructions. |
| GET | `/chats` | Chat list: search `q`, type filter `type=all\|groups\|private`, 25 per page, allowlist state per chat. |
| GET | `/chats/overrides` | Overrides overview (section 8). |
| GET | `/chats/{id}` | One chat: access state, effective mode and profile, what it overrides, links, allowlist and reset actions. |
| GET | `/chats/{id}/settings` | The same sections as Global; each field is inherited (with the global value) or overridden. |
| POST | `/chats/{id}/settings/review` | As the global review. |
| POST | `/chats/{id}/settings/edit` | As the global edit. |
| POST | `/chats/{id}/settings/save` | As the global save, for the chat's overrides. |
| GET | `/chats/{id}/prompts` | The chat's prompts. |
| GET | `/chats/{id}/prompts/{feature}` | Editor with the diff against the global prompt. |
| POST | `/chats/{id}/prompts/{feature}` | Saves one chat prompt. |
| POST | `/chats/{id}/prompts/{feature}/reset` | Removes the chat's template or instructions, so the global one applies. |
| GET | `/chats/{id}/reset/{kind}` | Confirmation for `settings` (overrides only, prompts stay) or `all`. |
| POST | `/chats/{id}/reset/{kind}` | Runs the reset, only with `confirm=1`; otherwise it changes nothing and redirects to the confirmation. |
| GET | `/access` | Access policy and the allowlist (50 per page). |
| GET | `/access/policy/{policy}` | Confirmation of a policy change (with a warning for an empty allowlist). |
| POST | `/access/policy` | Changes the policy, only with `confirm=1`. |
| GET | `/access/remove/{id}` | Confirmation of removing a chat from the allowlist. |
| POST | `/access/allowlist` | `action=add` (the chat must be known to the bot) or `action=remove` (only with `confirm=1`). |
| GET | `/statistics` | Overview (general counters). |
| GET | `/statistics/participation`, `/scores`, `/latency`, `/compare` | Interaction views with the scope bar. `/compare` takes `by=profile\|model\|chat`. |
| GET | `/statistics/tools` | Tools table. `view=models` compares generation models; `sort` and `dir` sort the table; `chat` narrows to one group. |
| GET | `/statistics/tools/{name}` | One tool. A name without usage or catalog entry is a 404 that does not echo the name. |
| GET | `/statistics/export/interaction.json`, `/general.json`, `/tools.json` | JSON downloads from the exporters the Telegram menu uses. |
| GET | `/statistics/reset/{dataset}` | Confirmation page for `interaction`, `tools` or `general`. |
| POST | `/statistics/reset/{dataset}` | Runs the reset (global within the dataset, as in the Telegram menu) and reports whether it was saved. |
| any | everything else | A signed-in admin gets the not-found page; anyone else is redirected to sign-in, so paths cannot be probed anonymously. |

`{feature}` is a prompt template name or `decision_instructions`; an unknown one is a 404. The navigation follows the
scope: Status, Global (Settings, Prompts), Chats (List, Overrides), Access, Statistics. Prompts and the overrides
overview are views inside Global and Chats, not top-level pages.

## 4. Sign-in

Sign-in is Telegram's OpenID Connect flow (<https://core.telegram.org/bots/telegram-login>), implemented with the
standard library in `internal/web/auth/telegramoidc`. The flow needs no network path from Telegram to the bot: the
callback is opened by the admin's own browser and the bot only makes outbound requests.

```mermaid
sequenceDiagram
    participant B as Admin's browser
    participant W as Bot web UI
    participant T as oauth.telegram.org
    B->>W: POST /auth/login
    W-->>B: redirect with state, nonce and PKCE challenge, login cookie
    B->>T: sign in and consent
    T-->>B: redirect to /auth/callback with code and state
    B->>W: GET /auth/callback
    W->>T: POST /token with code, verifier, client secret
    T-->>W: ID token
    W->>T: GET JWKS (cached)
    W->>W: verify token, check BOT__ADMIN_IDS
    W-->>B: session cookie, redirect to /status
```

- **Start.** A fresh `state`, PKCE verifier and `nonce` (32 random bytes each, unpadded base64url) and an expiry 10
  minutes ahead are sealed with AES-256-GCM (random nonce per seal, the cookie name as associated data) under a random
  key made when the bot starts, and carried by the `__Host-login` cookie. The server keeps nothing per start, so no
  number of starts can crowd out another browser's sign-in, and there is no limit on starts. A restart changes the key,
  so sign-ins in flight end with it. The browser is sent to `https://oauth.telegram.org/auth` with `response_type=code`,
  `client_id` (the bot ID), `redirect_uri` (`<public URL>/auth/callback`), `scope=openid profile`, `state`, `nonce`,
  `code_challenge` (SHA-256 of the verifier) and `code_challenge_method=S256`.
- **Callback.** The login cookie is opened first; a cookie that is missing, malformed, altered, sealed under another
  key or expired is a plain 400. Once the cookie has been checked it is expired in the response, whatever the outcome;
  a callback refused as rate limited returns before that and keeps it, so the administrator can retry. The cookie can
  be replayed until it expires, but it is useless without a fresh authorization code, which Telegram issues once.
  `state` is compared in constant time before anything is sent to Telegram; a provider `error`, or a missing `code` or
  `state`, fails the sign-in.
- **Token request.** `POST https://oauth.telegram.org/token` with `grant_type=authorization_code`, `code`,
  `redirect_uri` and `code_verifier`, HTTP Basic authentication (bot ID and Client Secret). Redirects are never
  followed on this request, so the form body cannot be re-sent elsewhere. Responses are limited to 1 MiB, the client
  timeout is 15 s, and the HTTP client honours the standard proxy variables like the bot's other clients. Errors carry
  only the status and, when it is a short RFC 6749 code such as `invalid_grant`, that code; never the code, secret or
  token.
- **ID token checks.** Compact JWS only. The `alg` header must be `RS256`, checked before any key lookup (`none`, HS*
  and everything else are refused); a `kid` is required. The signature is verified with the RSA key of that `kid` from
  `https://oauth.telegram.org/.well-known/jwks.json`. Then: `iss` equals `https://oauth.telegram.org`; `aud` (string or
  array) contains the bot ID; `exp` is present and not past (60 s clock leeway); `iat`, when present, is not in the
  future (60 s leeway); `nonce`, when present, must be a non-empty string equal to the one sent.
- **JWKS cache.** Keys are cached for one hour. A `kid` that is not in a fresh cache triggers one refetch (key
  rotation); a stale cache is refetched before the lookup. Keys that are not RSA signature keys, have no `kid` or are
  malformed are skipped.
- **User ID.** The numeric user ID is read from the `id` claim (a JSON integer or a numeric string, greater than 0).
  There is deliberately no fallback to `sub`: a numeric `sub` from another namespace could collide with an
  administrator's ID. A token without a usable `id` fails the sign-in. The `name` claim (or `preferred_username`) is
  read but never used for authorization or shown.
- **Authorization.** The session layer, not the sign-in method, decides: the verified ID must be in `BOT__ADMIN_IDS`.
  A verified user who is not an administrator gets a plain 403 "Not allowed" page and no session. Another sign-in
  method (the one-time link, #241) plugs in at the same place: it only has to produce a verified user ID.
- **Rate limiting of callbacks.** More than 10 failed callbacks from one address within 60 seconds end in 429 (with
  `Retry-After: 60`) until the window passes. Only failures of a sign-in that really started count: a callback without
  a valid login cookie is rejected cheaply and not counted, and neither is a verified non-administrator. A callback is
  counted when it starts and handed back when it ends without a counted failure, so callbacks sent at the same time
  cannot all reach the token endpoint before the first failure is recorded; a counted failure's minute starts when its
  callback started. The limiter keeps at most 1024 addresses.
  The address is the connecting peer, unless the peer is inside `WEB__TRUSTED_PROXIES`:
  then it is read from `X-Forwarded-For` (every header line, split on commas), walking the entries from the right. A
  trusted entry is another proxy and the walk continues; the first entry that is not trusted is the client. If every
  entry is trusted the leftmost is used. An entry that is not an IP address (or is empty), or no header at all, falls
  back to the peer, so a misconfigured proxy shares one limit instead of opening a way around it. The rightmost
  untrusted entry is what the nearest trusted proxy appended, so a client cannot choose its key by writing to the
  left of the header. Without `WEB__TRUSTED_PROXIES`, or from a peer outside it, forwarding headers are ignored;
  `X-Real-IP` and `Forwarded` are never read. Entries must be bare addresses: one with a port (`203.0.113.7:51234`) or
  brackets (`[2001:db8::1]`), as some proxies and load balancers write them, counts as malformed and leaves the limit
  shared, so configure the proxy to write the bare address. Addresses are normalized (IPv4-mapped IPv6 unmapped, zone
  dropped); the key is the IPv4 address or, for IPv6, its /64, because one subscriber usually holds a whole /64 and
  would otherwise get a fresh key per request. Keys are never logged. The list must contain only proxies: a host
  inside a listed range can choose its own key (connecting directly, its header is believed; through the proxy, the
  entry the proxy appends for it is trusted and the walk continues into what it wrote), so keep the ranges narrow
  and make the listener reachable only through the proxy. A zero-length range (`0.0.0.0/0`, `::/0`) is refused at
  boot. Log lines say only that a sign-in succeeded, failed, was refused or was rate limited,
  with the error text of the check that failed; they carry no user ID, name or token.

Operator setup is in the README ("Web admin UI").

## 5. Sessions

- A session is a random 32-byte ID (base64url) in the `__Host-session` cookie: `Path=/`, no `Domain`, `HttpOnly`,
  `Secure`, `SameSite=Lax`, no `Max-Age` (it goes with the browser session; the server-side limits end it regardless).
  `Lax` is needed because the callback is a top-level navigation back from Telegram. The login cookie `__Host-login`
  has the same attributes and `Max-Age=600`.
- Lifetimes: idle 2 hours (every request restarts it), absolute 12 hours. At most 64 sessions: at the cap, expired
  sessions go first, then the oldest by creation time.
- Sessions live in memory only. They end when the bot restarts, and nothing about them is persisted.
- Admin membership is rechecked on every request. A session whose user is no longer an administrator is dropped on its
  next request and the browser is sent to sign in.
- Every sign-in issues a new session ID and ends any session the browser still presented. Logout deletes the session
  and expires the cookie.
- The session's Telegram user ID is the `actorID` of every settings write, so `updated_by` keeps its meaning.
- Each session has its own CSRF token and a one-shot flash message (shown on the next page, so it survives the redirect
  after a POST). An error page does not show the flash and leaves it for the next page.

## 6. CSRF and request origin

- Every state-changing request is a POST. Before any session lookup it must name the UI's own origin in `Origin`, or,
  when the browser sent no `Origin`, in `Referer`; a request with neither, a foreign one or `null` is refused with 403.
  The comparison normalizes case and drops the scheme's default port, so `https://host:443` equals `https://host`.
- It must then carry the session's CSRF token in the `csrf` form field, compared in constant time; a missing or wrong
  token is a 403 and the handler does not run. A POST without a session gets the origin check, then a redirect to
  sign-in; nothing runs.
- `POST /auth/login` has no session yet, so it has only the origin check. What ties the callback to the browser that
  started it is the sealed login cookie, `state` and the PKCE verifier.
- Confirmations (policy change, allowlist removal, chat resets) are separate pages whose POST carries `confirm=1`; a
  POST without it changes nothing and redirects to the confirmation.

## 7. Response headers

Set on every response by the web handler (`internal/web/server.go`):

| Header | Value |
|---|---|
| `Content-Security-Policy` | `default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' <auth origin>` (see below) |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `same-origin` |
| `Cache-Control` | `no-store` on every response except `/static/`; assets send `public, max-age=31536000, immutable` and an `ETag` instead |

`form-action` carries the sign-in provider's origin, derived from the OIDC client's configured authorization URL
(`https://oauth.telegram.org` by default), in addition to `'self'`, on every page. The login form's POST is answered by a
303 redirect to that endpoint, and Chromium and WebKit apply `form-action` to the whole redirect chain, so with
`'self'` alone the sign-in would be blocked. No other origin is added; a sign-in method that does not redirect
elsewhere adds none.

`Referrer-Policy` is `same-origin`, not the `no-referrer` the first draft of this spec named. Under `no-referrer`
browsers send `Origin: null` on every non-GET request that is not CORS (Fetch's "append a request Origin header"), and
the origin check (section 6) refuses `null`, so every form POST, sign-in included, would answer 403 in a real browser.
`same-origin` sends the real `Origin` on same-origin posts and no referrer cross-origin, which keeps what `no-referrer`
was for. `Origin: null` stays refused.

The bot sets no HSTS header: that belongs to the reverse proxy that terminates TLS. `/healthz` is served by the
listener and sets only its own `Cache-Control: no-store`; the listener's own refusals (404 while nothing is mounted,
413 for a declared oversize body) carry `Cache-Control: no-store` and `X-Content-Type-Options: nosniff`.

## 8. Pages

### Shared catalogue rule

The settings catalogue lives in `internal/adminconfig` and both UIs read it: `FieldSpec` (kind, range, default,
presets, help, parsing and formatting), `Sections` (which fields each section holds), the hiding rules, the reasons an
option cannot be used in this deployment (`Deployment`), the section status lines, the global warnings and value
formatting (`DisplayValue`). A setting is defined once. A new setting is one `FieldSpec` plus one section entry and
appears in both UIs; only the Telegram callback codes stay in `internal/adminui`. The web packages must not import
`internal/adminui` or `internal/telegram/...` (an import-boundary test checks it). The Telegram menu's behavior and
screen texts do not change because of the web UI.

### Status

Build and uptime; the global-settings warnings the Telegram dashboard shows (no generation model, debug logging, an
interactive profile without a decision model); selected models; the image recognizer state and the shortfall of the
processing timeout against image generation; web search state and the provider order with availability; the access
policy and the allowlist size; unread ENV variables by name only. Counters and states only. If the settings cannot be
read the page says so and leaves out the blocks that need them.

REBASE(#231): the live `history` and `alerts` blocks (they hold the history size figures) are added after the rebase
onto #231. The place is marked `// REBASE(#231):` in `internal/web/routes_status.go`.

### Global and chat settings: review and save

- One page per scope with every section. Each field shows its control by kind (text, number with unit, duration, byte
  size, select, switch, ordered list), help text, the constraints line and the default. Options that cannot be used in
  this deployment are disabled with the reason. In a chat each field is marked inherited (with the global value) or
  overridden.
- The form posts the value each field was rendered from. Review (`POST .../review`) takes only the changed fields,
  validates all of them (`ParseAndValidate`) and shows old to new; a validation failure returns the form with the
  messages and the submitted values. Nothing is written until save.
- Save is one batch in `adminconfig.Service` (`ApplyGlobalChanges`, `ApplyChatChanges`): all changes are validated, then
  applied in one transaction, and only then does a global batch fire the existing global change hook, once per changed
  field (a chat batch fires none). It is all-or-nothing. A change equal to the stored value is skipped (no write, no
  hook).
- A batch covers set, clear and "use global". Clear on a global field is the existing "reset to default" for clearable
  fields. In a chat, "use global" removes the override (a checkbox, an emptied text or select, or the "inherit" choice of
  a three-state switch).
- Stale refusal: if a field's stored value differs from the one the page was rendered from (another admin or the
  Telegram menu changed it meanwhile), nothing is written. The response is 409 with the review shown again from the
  current values, the stale fields marked and listed; the other changes are kept.
- The existing confirmations carry over. The review of a global interactive profile as the default says how many chats
  inherit it. An access policy change has its own confirmation page.
- The script is an enhancement only: an unsaved-changes bar and count, highlight of changed fields, a warning before
  leaving with unsaved changes, and list reordering. Without it the forms work as they are.

### Prompts

- Global and chat prompts list the prompt templates and the decision instructions with their source (built-in, global,
  chat, or none for instructions). A prompt is saved on its own, not through the settings form, because it is saved one
  at a time with a diff.
- The editor shows a text area and a line diff of the text against its base: the built-in template (global scope), the
  global template (chat scope), or the global instructions (chat instructions). The diff is drawn by the server with
  three lines of context; a side over 2000 lines is not diffed and the page says so.
- Save is compare-and-set. The form carries a hash of the text it was rendered from. A different hash refuses the save
  with 409 and shows the current text. The service repeats the check atomically with the write (`ErrPromptChanged`), so
  a change between the page's read and the write is refused as well. Templates are validated with `ValidatePromptBody`
  (limit 32 KiB, `adminconfig.PromptBodyLimit`), instructions by their field spec; a failure is 422 with the text kept.
  The browser's CRLF is normalized to LF. Saving the text already in effect is "no changes", so a copy of the built-in
  or global text is never frozen.
- Reset restores the built-in template (global), removes the chat's template or instructions (chat), or clears the
  global instructions, as the Telegram menu does. Saves and resets log one Info line each (the feature and the chat ID,
  0 for global), never the prompt text.

### Chats, overrides overview, access

- The chat list uses `QueryChats`. The overrides overview has a row for each chat of the catalog that deviates from
  global and a column for each setting or prompt that at least one chat overrides (decision instructions count as a
  prompt); a cell exists only where the chat deviates and links to the field. A setting that is hidden in this
  deployment is tagged inactive and links to the chat instead.
- Chat resets are the two of the Telegram menu: overrides only (prompts and instructions stay) and everything (settings,
  chat prompts and instructions). Both are confirmed. Neither changes access.
- Access shows the policy and the allowlist. Adding needs a chat the bot already knows (the Telegram chat picker is not
  available on the web); an unknown ID is refused with a message. Removal and a policy change are confirmed. A
  confirmed change that is no change (the policy is already active, the chat is not on the allowlist) writes nothing,
  so the audit fields are untouched, and says so ("already active", "not on the allowlist") instead of reporting
  success.

## 9. Statistics

The Telegram reports pack everything into two images. The web pages start again from the data instead of copying them.
The data is aggregate only: counters and histograms since the start of an observation period, with no time buckets
(`interaction_statistics.md`, `tool_statistics.md`).

Rules for every view:

- One question per view, stated as its heading.
- Every rate shows its denominator, for example `42.0% (21/50)`. A rate with a zero denominator is "—", never `0%` and
  never `NaN`, in the chart label, the table and the text block alike. A count the selection does not provide is "—"
  too, and is never read as zero.
- Comparisons sit side by side in one table.
- Overflow buckets, incomplete attribution and inexact filtered totals are noted next to the numbers they affect, and
  page-level notices cover what affects the whole selection: the same facts the Telegram screens and the JSON exports
  disclose.
- Charts are bars, stacked bars and histograms drawn by the templates as inline SVG, styled by the page's stylesheet.
  There is no chart library. Colors follow `prefers-color-scheme`.
- Every chart and table has a collapsed **Data as text** block with the same numbers as plain aligned text, for pasting
  into a note or to an agent. The rows of a table and the lines of its text block come from the same cells.
- A scope bar on top of the interaction views: all chats or one group, profile, decision model, and the observation
  period start (UTC) with the number of resets.
- A reset applies to one dataset (general, interaction, tools) and is global within it, whatever the page's selection
  is, exactly as in the Telegram menu. The reset page says so, and reports whether the reset was saved durably.
- A selection is taken as one snapshot, so a page and its numbers are one consistent copy. Unknown or malformed query
  values are ignored and the page falls back to "All".

| View | Question | Content |
|---|---|---|
| Overview | What has the bot been doing since it started? | General counters: requests by kind, token usage, mentions, summarize requests, history resets, LLM timeouts, cost. Own observation period; no scope bar, the general dataset is not keyed by chat. |
| Participation | How often does the bot join in, and does it follow through? | The path from eligible message to evaluated, selected Ignore, React or Reply, executed turns, applied reactions and sent replies, and the failures, each rate over its own denominator. |
| Scores | Where do the thresholds sit against what the model scores? | The base score histogram per profile with that profile's threshold markers, and the component scores as small multiples. Thresholds of different profiles are never marked on one histogram. The markers are the profile's current values; historical thresholds are not reconstructible, and the page says so. |
| Latency | How long does a decision take? | Decision phase, model request and executed turn latency as histograms with p50, p90 and p99 approximated from the fixed-bin histograms. |
| Compare | Which profile, decision model or chat behaves differently? | The key rates of Participation in one table, one row per profile, model or chat (`by`). Private chats are told apart by an ordinal, never by ID. |
| Tools | Which tools earn their place in the context? | One table of every registered tool: advertised turns, utilization, attempts, succeeded, failed, rejected, recovery, p50, p90 and flags (never advertised, advertised but unused, no longer registered; under a chat selection the first two read "in this selection", because they describe that chat only); a stacked bar of attempts; a by-model view; a detail page with error classes, error codes and the latency histogram. |

Notes:

- The tool table shows p50 and p90, not p95, because the snapshot holds p50, p90 and p99 and no p95. The tool detail
  page also shows p99. A percentile in the open-ended last bin is printed as a lower bound (`≥`).
- Sorting the tools table is done by the server through `sort` and `dir` links (whitelisted columns), not by script, so
  it works without JavaScript.
- The tool dataset has no profile or decision-model dimension, so the tools views have a chat select only. Model
  attribution is not kept per chat, so the by-model view says it is unavailable under a chat selection.
- The JSON exports are the downloads the Telegram menu offers, from the same exporters, and carry the same data. That
  data can include chat IDs, among them those of private chats (which are user IDs); they are administrator-only
  downloads. The pages themselves never print or link a private chat ID, and the query parser ignores a positive chat ID.

## 10. Known limits

- Sessions end when the bot restarts. There are no persistent sessions by design.
- The callback failure limit is per client address, as `WEB__TRUSTED_PROXIES` lets the UI see it (see "Rate limiting
  of callbacks"). Without that setting the address is the connecting peer, which behind a reverse proxy is the
  proxy's, so the limit is shared by every client: an anonymous client that sends failing callbacks (about 11
  requests a minute are enough, and it must keep sending) can trip it and block new web sign-ins for everyone while
  it continues. The same happens when the proxy does not append to `X-Forwarded-For`, or a proxy in the chain is
  missing from the list. Existing sessions and the Telegram menu are unaffected. Starts are not limited (nothing is
  stored per start). A forward-auth proxy in front removes anonymous access altogether, but the UI does not depend
  on one.
- The chat list and the overrides overview read the chat catalog, so they cover only chats the bot has seen. The
  overview reads settings and prompts once per chat of the catalog (several small SQLite reads each) and is not
  paginated: fine for hundreds of chats, slower for many thousands. A chat that has overrides but no catalog entry is
  not listed there, though its own page opens by ID.
- A chat can be added to the allowlist only when the bot already knows it.
- Administrator IDs are read at startup, so a change of `BOT__ADMIN_IDS` needs a restart.
- The UI is served at the root of its own host name; there is no sub-path mode.
- The sign-in flow has not been verified against a real Telegram token: it is built from the documented protocol and
  tested against fakes only. Not confirmed: that the user ID is carried in the `id` claim of
  the `profile` scope (the fallback to `sub` was removed on purpose, section 4), whether Telegram echoes `nonce` (it is
  checked when present and not required), whether PKCE is enforced on its side, and how redirect URLs are matched. If
  sign-in fails and the log says the token "carries no numeric user id", the claim is the first thing to check.

## 11. Rebase notes (#231)

The web UI ships before the history daemon. `// REBASE(#231):` marks the two places #231 plugs into: the `paused`
state of `/healthz` and `app health bot` (section 2), and the history and alerts blocks of the status page (section 8).
The subcommand dispatch (`bot`, `health`) was imported from #231 so that git drops it on the rebase; accept a docs-only
conflict in `UPGRADE.md` and `README.md` there.
