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
- Export and import of the whole configuration as one encrypted backup file (section 8, "Backup").
- TLS is not the bot's job: a reverse proxy terminates it.
- Not in scope: bulk chat actions, prompt file upload and download (a text area has no Telegram length limit), a JSON
  API for other tools, time trends in statistics (the data has no time buckets), retiring the Telegram menu, and
  managing sticker sets (adding, importing, exporting, enabling and removing them stays in the Telegram menu; the web
  UI browses them and edits single stickers) or showing sticker pictures.

Never shown by any page, and never written to a log line at normal levels:

- chat history, summaries or message text;
- endpoint URLs, credentials, tokens or the client secret;
- admin user IDs. No page prints one, and the web UI writes none to any log line, at any level. Who made a change is
  recorded in the stored audit fields (`updated_by`) and in the administrative audit log (`docs/specs/admin_audit_log.md`,
  #117). The audit log page shows administrators by name, never by ID: the display name of the administrator's private
  chat in the chat catalog, else "Administrator #N" (their 1-based position in `BOT__ADMIN_IDS`), else "Former
  administrator"; its administrator filter is keyed by that position. The statistics reset line, for example, names the
  dataset and the outcome, not the admin.

Chats are named by what the chat catalog holds (title, display name or username), as in the Telegram menu. The
statistics pages go further: a private chat (a positive chat ID, which is the user's ID) is printed as "Private chat" and
never listed or linked, and a group is printed by its numeric ID.

Never stored: web users or sessions in the database (sessions are in memory) and endpoint URLs or credentials as
database fields (see the configuration boundary in `AGENTS.md`). The UI's own state (sessions, pending imports) is never
stored; features it manages list their tables (the schedule pages manage the reminder tables, see "Schedule" in
section 8).

**Exception: scheduled items.** The text of a reminder and the title and prompt of a scheduled task (#175) are model- or
user-authored durable data, not chat history, and the schedule pages show them to administrators: the text or title
trimmed to 60 characters in the list for group chats, in full (a task's prompt too, which the list never shows) on the
item's detail page. For a private chat (a positive chat ID) the list says "Private chat" and shows no text or title; the
detail page shows the full text, title and prompt once an admin opens it deliberately. The schedule pages print no user ID and no private
chat's ID, and creators are named by the catalog entry of their private chat ("Unknown user" without one). (The backup
review is the other place that shows chat IDs, next to the catalog names: see "Backup" and the limits in section 10.)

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
`Cache-Control: no-store`: `ok` with status 200, `paused` with status 200 (the history daemon cannot serve and the
update gate is closed, see `history_service_integration.md` §5; restarting a paused bot does not fix a history
outage), `starting` with status 503. Other methods get 405. The listener starts
right after logging and error reporting are up, so a bot stuck in startup answers `starting`; the web UI is mounted
later, just before the bot reports `ok`, and until then every other path answers 404. `app health bot` reads only
`HTTP__LISTEN_ADDR`, dials loopback (a wildcard host becomes `127.0.0.1` or `::1`) without proxies or redirects, prints
the state and exits 0 for `ok` and `paused`, 1 for `starting`, no answer or no listener. The image has no default
`HEALTHCHECK` (the listener is off by default); the README shows a compose snippet.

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
| GET | `/global/settings` | Every section on one page, with a side table of contents (`nav` labelled "On this page"; a collapsed "Sections" disclosure of chips on narrow screens). |
| POST | `/global/settings/review` | Validates the submitted form and shows the review (old to new). Nothing is written. |
| POST | `/global/settings/edit` | Back from the review to the form with the changes in it. |
| POST | `/global/settings/save` | Applies the reviewed changes as one batch. A stale field gives 409 and the review again. |
| GET | `/global/prompts` | The prompt templates and the decision instructions, with their source. |
| GET | `/global/prompts/{feature}` | Editor with the diffs against the built-in text (instructions: against no instructions) and the saved text. |
| POST | `/global/prompts/{feature}` | Saves one prompt (section 8). |
| POST | `/global/prompts/{feature}/preview` | Shows the editor with the diffs of the submitted text. Nothing is written. |
| POST | `/global/prompts/{feature}/reset` | Restores the built-in template, or clears the decision instructions. |
| GET | `/global/profiles` | Interaction profiles: built-in and named custom ones, with actions, thresholds, where each is used, and a copy form per row. Present only when the profile catalog is wired. |
| POST | `/global/profiles` | Creates a custom profile as a copy (`copy_from`, `name`); a refused name is re-rendered with 422. |
| GET | `/global/profiles/{id}` | Editor of a custom profile (numbers, band bar), or the read-only view of a built-in one. |
| POST | `/global/profiles/{id}` | Saves a custom profile with its `revision`: 422 keeps the input, a stale revision gives 409 with the current values; built-in IDs answer 405. |
| GET, POST | `/global/profiles/{id}/delete` | Confirmation (`confirm=1`); a profile that the global default or a chat uses is refused with 409 and the list of where. |
| GET | `/global/stickers` | Sticker sets with their counts (section 8, "Stickers"). Only with the sticker catalog wired; otherwise the sticker routes are 404s. |
| GET | `/global/stickers/{set}` | The stickers of one set: filter `state=all\|active\|incomplete\|disabled\|missing`, 50 per page. |
| GET | `/global/stickers/{set}/{sticker}` | Editor of one sticker (`{sticker}` is the file unique ID); read-only for a sticker no longer in Telegram. `state` and `page` name the list position to go back to. |
| POST | `/global/stickers/{set}/{sticker}` | Saves one sticker with its `version`: 303 to the set, 422 keeps the input, a stale version or a busy catalog gives 409. |
| GET | `/global/backup` | Backup page: the export form and the import form (section 8, "Backup"). |
| POST | `/global/backup/export` | Validates the passphrase rules and answers with the backup file as a download; a refused form is re-rendered with 422. |
| POST | `/global/backup/import` | Multipart upload. Decodes and validates the file, keeps it as the session's pending import and shows the review; refusals are 422 (413 for an oversize file) and change nothing. |
| POST | `/global/backup/apply` | Applies the pending import, only with `confirm=1` and the pending token of this session; a stale review gives 409 and a fresh review. |
| POST | `/global/backup/cancel` | Drops the session's pending import and redirects back. |
| GET | `/chats` | Chat list: search `q`, type filter `type=all\|groups\|private`, 25 per page, allowlist state per chat. |
| GET | `/chats/overrides` | Overrides overview (section 8). |
| GET | `/chats/{id}` | One chat: access state, effective mode and profile, what it overrides, links, allowlist and reset actions. |
| GET | `/chats/{id}/settings` | The same sections as Global; each field is inherited (with the global value) or overridden. |
| POST | `/chats/{id}/settings/review` | As the global review. |
| POST | `/chats/{id}/settings/edit` | As the global edit. |
| POST | `/chats/{id}/settings/save` | As the global save, for the chat's overrides. |
| GET | `/chats/{id}/prompts` | The chat's prompts. |
| GET | `/chats/{id}/prompts/{feature}` | Editor with the diffs against the global prompt and the saved text. |
| POST | `/chats/{id}/prompts/{feature}` | Saves one chat prompt. |
| POST | `/chats/{id}/prompts/{feature}/preview` | As the global preview. |
| POST | `/chats/{id}/prompts/{feature}/reset` | Removes the chat's template or instructions, so the global one applies. |
| GET | `/chats/{id}/reset/{kind}` | Confirmation for `settings` (overrides only, prompts stay) or `all`. |
| POST | `/chats/{id}/reset/{kind}` | Runs the reset, only with `confirm=1`; otherwise it changes nothing and redirects to the confirmation. |
| GET | `/access` | Access policy and the allowlist (50 per page). |
| GET | `/access/policy/{policy}` | Confirmation of a policy change (with a warning for an empty allowlist). |
| POST | `/access/policy` | Changes the policy, only with `confirm=1`. |
| GET | `/access/remove/{id}` | Confirmation of removing a chat from the allowlist. |
| POST | `/access/allowlist` | `action=add` (the chat must be known to the bot) or `action=remove` (only with `confirm=1`). |
| GET | `/schedule` | Scheduled reminders and tasks of every chat (section 8, "Schedule"): filters `chat`, `kind=all\|reminder\|task` and `status=all\|active\|paused\|failed`, 25 per page. Only with the reminder service wired; otherwise a 404. |
| GET | `/schedule/{id}` | One item with its full text (a task's title and prompt) and configuration. `{id}` must have the shape of an item ID (`rem_` and letters, digits, `_` or `-`, at most 64 characters), anything else is a 404 before the store is asked; an unknown or removed item is a 404 that does not echo it. An optional `back` parameter (the list's own `chat`, `status`, `kind` and `page`, re-validated) makes the page and its actions lead back to that list. |
| GET | `/schedule/{id}/{action}` | Confirmation page for `remove`, `pause`, `resume` or (tasks only) `run`. An action that would change nothing redirects to the list with a message. |
| POST | `/schedule/{id}/{action}` | Runs the action, only with `confirm=1`; otherwise it changes nothing and redirects to the confirmation. Success and no-op both redirect to the list (the form's `back` filter and page) with a message. |
| GET | `/audit` | Audit log (section 8, "Audit log"): who changed what, and when. Filters `admin` (position in the administrator list), `chat` (`global` or a group chat ID), `action`; `before=<record id>` pages to older records, 50 per page. Read-only. Only with the audit service wired (`Deps.AuditLog`); otherwise a 404. |
| GET | `/statistics` | Overview (general counters). |
| GET | `/statistics/participation`, `/scores`, `/latency`, `/compare` | Interaction views with the scope bar. `/compare` takes `by=profile\|model\|chat`. |
| GET | `/statistics/tools` | Tools table. `view=models` compares generation models; `sort` and `dir` sort the table; `chat` narrows to one group. |
| GET | `/statistics/tools/{name}` | One tool. A name without usage or catalog entry is a 404 that does not echo the name. |
| GET | `/statistics/llm` | LLM request metrics (section 9, "LLM"). Filters `kind` (`chat`, `tool_turn`, `summary`, `image`, `router`) and `origin` (`explicit`, `proactive`, `scheduled`, `none`); there is no chat selection. |
| GET | `/statistics/export/interaction.json`, `/general.json`, `/tools.json`, `/llm.json` | JSON downloads from the exporters the Telegram menu uses (the LLM export, `tg-llm-bot/llm-request-statistics`, is web-only and takes the page's `kind` and `origin`). |
| GET | `/statistics/reset/{dataset}` | Confirmation page for `interaction`, `tools`, `llm` or `general`. |
| POST | `/statistics/reset/{dataset}` | Runs the reset (global within the dataset, as in the Telegram menu), only with `confirm=1`, and reports whether it was saved; otherwise it changes nothing and redirects to the confirmation. |
| any | everything else | A signed-in admin gets the not-found page; anyone else is redirected to sign-in, so paths cannot be probed anonymously. |

`{feature}` is a prompt template name or `decision_instructions`; an unknown one is a 404. The navigation has two levels. The
primary row lists the sections: Status, Settings, Chats, Access, Statistics, Audit log. A section with children links to its first
child, and while it is active a secondary row under the primary one lists its pages: Settings (Global settings,
Prompts, Profiles, Stickers, Backup), Chats (List, Overrides, Schedule). Each row marks exactly one entry: the secondary row with
`aria-current="page"`, the primary row with `aria-current="page"` when the entry's own link leads to the current page and
with `aria-current="true"` for a section whose other page is the current one (the section is current, the page is not
its link's target). A path belongs to the
entry with the longest matching path prefix, so `/chats/5/settings` is under Chats, List and `/statistics/tools/x` under
Statistics. A section with children has no `Href` of its own (it takes its first child's) and is never matched by path
itself. The navigation is built per server: an entry whose dependency is not configured is left out (Profiles, without the
profile catalog; Stickers, without the sticker catalog; Schedule, without the reminder service; Audit log, without the audit service).
Prompts and the overrides overview are views inside Settings and Chats, not top-level pages.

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
- Confirmations (policy change, allowlist removal, chat resets, statistics resets, schedule actions (pause, resume,
  remove, run now) and deleting an interaction profile) are separate pages whose POST carries `confirm=1`; a POST
  without it changes nothing and redirects to the confirmation. Applying a backup import is confirmed on its review step
  the same way, except that a POST without `confirm=1` imports nothing and returns to the Backup page with an error.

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

A dense page of counters and states, in three layers.

1. **Summary strip**: small tiles, each with a label, a big value and/or a state pill and a muted line; they wrap on
   narrow screens and link to their detail card or settings page. Version (application name as the muted line and
   tooltip), Uptime (only when the start time is known), Warnings (pill "none" or "N warnings", linking to the
   banner; the image-timeout shortfall counts as a warning), History (pill ok, paused or unavailable/incompatible,
   the backend as the muted line; a closed update gate shows "paused", which wins over the backend state as the text:
   if the history is also unavailable or incompatible the pill is an error and the state joins the muted line), Alerts
   (pill "N open": ok at 0, warn when every open alert is resolving, error otherwise), Access (policy and allowlist
   size, linking to `/access`) and Web search (pill On/Off, "N selected, M available" providers, linking to the
   provider setting; "On" is green only when at least one selected provider is available, a warning otherwise). A tile appears only when its data exists: History and Alerts need the live block (and its
   history or alerts part), Warnings, Access and Web search need the settings. If the settings cannot be read the page
   says so under the strip and leaves those tiles and the cards that need them out.
2. **Warning banner**: only when there is something to say, a full-width list under the strip of the global-settings
   warnings the Telegram dashboard shows (no generation model, debug logging, an interactive profile without a
   decision model) and the shortfall of the processing timeout against image generation, with a link to the setting.
   There is no Warnings card when there are none.
3. **Card grid**: small cards share rows and always fill them. Models (generation, summarize and System One decision models) and Images
   (the recognizer state and the image recognition and generation models); each model appears in exactly one card and
   its value links to the setting on the global settings page. Wide cards take a whole row: Web search (the on/off
   state and a provider table with the position in the selected order or a dash, and an availability pill with the
   reason in muted text), History storage (one figure per row, in titled groups: Storage, Conversations, Image cache,
   Daemon, Incoming updates, Write outbox; a group the backend does not have is left out), Admin alerts (wide while
   alerts are open, a compact "No open alerts" card with the counters otherwise) and the unread ENV variables (names
   only). All fact lists share one label column width so values line up across cards.

Counters and states only: no chat, user or message data; read errors show only their kind. The history and alerts
figures are the same as the `history` and `alerts` blocks of `/stats` (`history_service_integration.md` §8), from the
same provider, computed on each request; the tiles read structured state (availability state, backend, gate, open
alerts), not the worded facts. The page does not go through the update gate, so it keeps answering while the bot is
paused.

### Global and chat settings: review and save

- One page per scope with every section, and a table of contents beside it: a sticky side list on wide screens, a
  collapsed "Sections" disclosure of chips on narrow ones (the same two lists in the markup, one shown by the
  stylesheet). A group of sections is a label with its children indented; the link of the section being read is marked
  `aria-current="true"` by the script (a short last section is marked when the page is scrolled to the bottom, and the
  section named by the URL fragment wins there). The links work without the script.
- Each field shows its control by kind, help text, and one compact line under the help: the constraints (range, or the
  default) and, in a chat, the global value. A whole-number setting is a number input bounded by the catalogue range
  with its unit attached at the end; a duration or byte size is typed text (`1m`, `2 MiB`). On a wide screen the name,
  help and constraints are on the left and the control on the right; on a narrow one they are stacked. Number, duration
  and size controls have preset chips beneath them. A chip fills the input and the chip equal to the value is pressed;
  without the script the chips are replaced by a plain
  "Presets:" line. Options that cannot be used in this deployment are disabled with the reason. In a chat each field is
  marked inherited (with the global value) or overridden. A clearable field has its Clear slot directly under the
  control, in the same place in both scopes: "Clear (unset)" globally, "Use the global value" in a chat. A model
  picker carries that choice itself and has no such slot.
- A list setting is an ordered checklist: one row per option (a checkbox, the label, the unavailable reason, and a
  position select as the way to reorder without the script). The checked rows, sorted by position (ties in page order),
  are the value; a stored entry outside the catalogue stays as a checked row. The checklist posts `fl.<field>`
  (marker), `fl.<field>.on` and `fl.<field>.pos.<option>`; the review page posts the folded value back as the plain
  `f.<field>`, which is read too.
- A model field (a text setting named `*_model`) is a picker when the backend listed its models: `(not set)` (global) or
  `Use the global value (<global>)` (chat), the listed models, the current value when the backend does not list it, and
  `Other…`. The picker replaces the clear checkbox. It posts `f.<field>` as a model name or the reserved `__unset__`
  (a clear) or `__other__` (the name is then read from `fo.<field>`; empty is the validation error "Enter a model
  name."). The "Other model name" input is always in the page: the script shows it only while `Other…` is chosen,
  without the script it is shown with its explanation. A reserved value is never stored, whatever its source. When the
  list is unavailable (the backend failed or no lister is configured) the field is a text input with the note "Model
  list unavailable" and the clear checkbox. A boolean is an on/off switch (a checkbox showing the state as On or Off;
  the hidden `false` still precedes it); a chat's three-state boolean is a segmented control of three radios posting
  `inherit`, `true` and `false`.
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
- The review table is wrapped in a horizontal scroller, so a wide value never breaks the page.
- The script is an enhancement only, and every part of it is optional: the unsaved-changes bar with its count,
  highlight of changed fields, a warning before leaving with unsaved changes, move buttons for checklist rows (they
  replace the position selects, and the rows keep the page order the server reads), preset chips, showing the "Other
  model name" input only for `Other…`, and the table-of-contents highlight. Without it the forms work as they are.

### Prompts

- Global and chat prompts list the prompt templates and the decision instructions with their source (built-in, global,
  chat, or none for instructions). A prompt is saved on its own, not through the settings form, because it is saved one
  at a time with a diff.
- The editor shows a text area and line diffs of the text in it, against two things: the base (the built-in template
  in global scope, the global template in chat scope, the global instructions for chat instructions, nothing for global
  instructions) and the saved text. They are two tabs made of radio buttons and CSS, without script; without the
  stylesheet both read one after the other. When nothing is stored in the scope the two would be the same, so only the
  base diff is shown. The diffs are drawn by the server with three lines of context; line endings do not count, the
  instructions are trimmed as saving trims them, and a diff with a side over 2000 lines is not drawn and says so.
- **Preview changes** posts the editor to `.../{feature}/preview`, which renders the same page with the diffs of the
  submitted text and the selected tab. It writes, logs and audits nothing, and has the same session, CSRF, origin and
  size checks as saving. An invalid text is 200 with the validation error next to the diffs. The form keeps the hash it
  was opened with, and the page warns when the saved text has changed since.
- Save is compare-and-set. The form carries a hash of the text it was rendered from. A different hash refuses the save
  with 409 and shows the current text. The service repeats the check atomically with the write (`ErrPromptChanged`), so
  a change between the page's read and the write is refused as well. Templates are validated with `ValidatePromptBody`
  (limit 32 KiB, `adminconfig.PromptBodyLimit`), instructions by their field spec; a failure is 422 with the text kept.
  The browser's CRLF is normalized to LF. Saving the text already in effect is "no changes", so saving an unchanged editor
  never freezes a copy of the built-in or global text. A stored text can still equal its base, for example when it was
  edited back to it.
- Reset restores the built-in template (global), removes the chat's template or instructions (chat), or clears the
  global instructions, as the Telegram menu does. Saves and resets log one Info line each (the feature and the chat ID,
  0 for global), never the prompt text.

### Profiles

`/global/profiles`, under Settings between Prompts and Backup, manages the **named custom interaction profiles**
(`custom_interaction_profiles.md`). The page and its routes exist only while the profile catalog is wired.

- The list shows the built-in profiles (read-only) and the custom ones by name: actions, thresholds, and where each is
  used (the global default and/or chats), with a copy form per row. A custom profile is created only as a **copy** of a
  built-in or custom profile under a new name (1 to 40 characters, unique among custom profiles ignoring case, not a
  built-in's name or ID); a refused name re-renders the list with 422.
- The editor of a custom profile has the name, the two action checkboxes, and one number input per coefficient (the
  contribution weight is shown as 1 minus the relevance weight), above a band bar of the Ignore, React and Reply score
  regions. Without JavaScript the numbers are the whole interface; the script adds draggable threshold handles that write
  into the inputs. Nothing is sent before Save. A built-in profile opens a read-only view with a copy form.
- Save carries the `revision` it was rendered from. A stale revision (also when the input had other errors) gives 409 and
  the current values; invalid numbers or a name clash give 422 with the typed input kept; a save that changes nothing
  says "Nothing changed." and records nothing. Built-in IDs answer 405 on every write.
- Delete is a confirmation page (`confirm=1`). A profile that the global default or a chat override uses is refused with
  409 and the list of where, so it cannot be left dangling; unassign it first (the settings pages and the Telegram menu
  both offer custom profiles).
- Writes are audited (`profile.create`, `profile.update`, `profile.delete`; `admin_audit_log.md`) and log one Info line
  with the profile ID, never its content. The settings forms list custom profiles after the built-ins, and a review of a
  global default that enables participation (an inert custom profile does not) says how many chats inherit it.

### Stickers

`/global/stickers`, under Settings after Profiles, browses the sticker catalog and edits single stickers
(`sticker_catalog.md`, section 11, has the rules of an edit). Adding, importing, exporting, enabling, disabling and
removing sets stay in the Telegram menu. There are no image previews, which would mean proxying Telegram files: the set
pages link to `https://t.me/addstickers/<set>` instead.

- The list shows the catalog totals and, per set, its title and name, whether it is enabled, and the numbers of active,
  incomplete, disabled, no longer in Telegram and all stickers. With no set it says how to add one.
- A set page lists its stickers in stored order, 50 per page: number, emoji, semantic ID, description, tags, state and
  Edit (View for a sticker no longer in Telegram). The state filter has an Apply button. Each sticker has one state:
  not in Telegram, incomplete, disabled, "set disabled" (ready, in a disabled set; shown only under "All") or active. A
  disabled set says that its stickers are not offered to the model. Bad `state` and `page` values fall back to the
  default; a page past the end shows the last one.
- The editor has the semantic ID, description, tags (one input, comma separated) and the enabled checkbox, each with
  its rule. Tags whose input is left untouched are kept as stored, so a tag holding a comma (possible through YAML) is
  split only when the tags are edited. Save and Cancel lead back to the list position the editor was opened from.
- Save carries the sticker's `version`. A successful save redirects with a message, also when nothing changed. Invalid
  values give 422 with the input kept; a sticker changed meanwhile gives 409 with the current values; a catalog busy
  with another operation gives 409 with the input kept. An unknown set or sticker is a 404 that does not echo the path.
- A sticker no longer in Telegram is shown read-only.
- Edits are audited (`sticker.entry.update`; `admin_audit_log.md`). The web log lines carry the set name and the
  outcome, and a failed save also its cause, which holds no annotation or file ID.

### Backup

One file holds the configuration, so it can be restored after a lost database or copied to another bot. The page is
`/global/backup`, under Settings. The format is the `internal/backup` codec (its package documentation is the
specification: a fixed 60-byte header, then the body; the payload is zstd-compressed first, then encrypted with
XChaCha20-Poly1305 under an Argon2id key). The payload is the JSON of `adminconfig.Snapshot` (`internal/adminconfig`,
schema 1).

**What a backup holds:** every global setting, every chat's overrides (the decision instructions are settings, so they
travel with them), the stored prompt templates (global and per chat), the access policy and the allowlist, and
every custom interaction profile (ID, name, actions and coefficients; no revision). `updated_by` and `updated_at` are not exported (they name
administrators); an import stamps what it writes with the importing admin and the time.

**What it does not hold:** chat history, statistics, the sticker catalog, reminders and tasks, the audit log, sign-in
sessions, the chat catalog, and anything from the environment (endpoints, credentials, tokens, memory budgets, the
listener): deployment configuration is not in the database and is never in the file. The file does contain chat IDs,
private chats' included (they are user IDs), like the JSON statistics exports, and the prompts and instructions an admin
wrote.

**Export.** The form has a passphrase and its confirmation. A non-empty passphrase needs at least 8 characters and
both fields equal; an empty one is accepted only with the "Export without encryption" box ticked, next to a warning, and
a typed passphrase together with the box is refused. A refused form is re-rendered with 422, with the passphrase fields
empty. The answer is `application/octet-stream` with `Content-Disposition: attachment; filename="bot-settings-<UTC
yyyymmdd-hhmmss>.torbak"` and `Cache-Control: no-store`. If the encoded file would exceed the import limit the page
shows a warning (422) instead of a download that could not be restored. `app_version` in the file is the running
build's version.

**Import is a full replace.** Restoring a backup makes the configuration exactly what the file describes: a global
setting the file does not mention returns to its default (the value of a fresh installation, never a migration seed),
chats, prompts, allowlist entries and custom profiles that are not in the file are removed, and the chat catalog is left alone (a chat
unknown to the catalog shows as `chat <id>`). It happens in these steps, and nothing is written before the last:

1. `POST /global/backup/import` reads the upload (at most 960 KiB, the listener's body limit being 1 MiB with the
   multipart overhead; the upload's temporary files are removed when the request ends), decodes it with the passphrase,
   decodes the payload strictly (unknown fields and a newer schema are refused) and validates every value with the same
   rules as the settings pages and the profile editor. Every custom profile the global default or a chat override of
   the file refers to must be in the file, or the file is refused. A refusal lists every problem (up to 200) and changes nothing. A wrong passphrase and a
   damaged file get one message, "The passphrase is wrong or the file is damaged." (the codec cannot tell them apart). A
   passphrase typed for a file that is not encrypted is refused with "This file is not encrypted. Clear the passphrase
   to import it.", so a believed-protected file is not silently accepted.
2. The review page shows whether the file was encrypted (a warning when not), when it was exported and by which
   version, the settings old to new with the display formatting of the settings pages, chat override changes, the
   prompts added, changed and removed (a removed prompt reads "removed — falls back to the built-in prompt", or to the
   global prompt for a chat's), the custom profiles added, changed and removed (one line each with every coefficient; the
   settings that use a profile of the file show its name), the access policy and allowlist changes, the chats that lose every override, the
   options the file selects that this deployment cannot use (imported as they are, marked on the settings pages), a
   link to export the current state first, and what a backup does not hold.
3. The review is kept as the session's **pending import**: at most one per session (a new upload replaces it), only the
   parsed, validated snapshot and the SHA-256 fingerprint of the configuration the review was computed against, with a
   random 256-bit token, in memory, for 15 minutes. It ends on apply, cancel, expiry and when its session ends (sign-out,
   idle or absolute timeout, eviction), and the number of pending imports is bounded. The uploaded file is not kept.
4. `POST /global/backup/apply` needs `confirm=1` and the token; another session's token, a wrong one, an expired one
   or a spent one is a 404 and changes nothing. Under the settings write lock the service recomputes the fingerprint; if
   the configuration changed since the review, nothing is written and the answer is 409 with a fresh review of the same
   snapshot against what is stored now (the old token is spent and the fresh review carries a new one, so a repeated submit of the old confirmation is refused). Otherwise one transaction
   replaces the configuration (the custom profiles first, so the settings that refer to them find them; the decision
   engine's profile catalog reloads under the lock before any hook), the settings hooks fire for the global fields that
   changed, and the admin is redirected
   to `/global/settings` with the message "Configuration restored from backup.".

**Passphrase handling.** The passphrase is user input for one request: it is never logged, stored, put in an error
message or echoed into a page (the inputs render empty after a refusal), and the pending import does not keep it.
It is deliberately not registered in the secret scrubber (`internal/app/scrubbing.go`): that registry holds
configuration values, and the passphrase never enters configuration, errors or logs. Key derivation is bounded:
one Argon2id derivation (64 MiB) runs at a time process-wide, and the header's parameters are validated before any
derivation.

**Logging.** One Info line per export, per import review, per apply and per refusal, with the outcome and counts only
(encrypted or not, sizes, numbers of chats and prompts, a refusal category), never a value, a prompt, an admin ID or a
passphrase.

**Limits.** File at most 960 KiB, unpacked payload at most 4 MiB. The export refuses to produce a file the import
would refuse. A reverse proxy in front of the UI must allow request bodies of 1 MiB.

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

### Schedule

The Schedule pages (#224, #175) list and manage the reminders and the scheduled tasks (`scheduled_tasks.md`) of every
chat; they need the reminder service (`Deps.Schedule`, the narrow `ScheduleAdmin` interface) and are absent without it.
Creating and editing items stays with the model; the pages remove, pause, resume and, for tasks, run now.

- **List.** A table inside the standard scroll container: chat (a group links to its page; a topic shows as
  `topic <n>`), kind (Reminder or Task), schedule configuration, next due time (UTC, plus the item's own time zone when
  it has one), status pill (Active, Paused, Paused after failures for a task the scheduler paused, Failed for a failed
  one-shot task), the per-item counters in one line (`2 delivered, 1 silent, 1 failed, …`, zero counts left out), the
  last outcome with its time and the text of a reminder or the title of a task on one line cut to 60 characters. The
  prompt of a task is never in the list. Removed and completed items are not listed. The chat filter offers only group
  chats that have items, named from the catalog; private chats are never a filter choice and a `chat` value that is not
  an offered group is ignored. The kind filter is all kinds, reminders or tasks; the status filter is all, active,
  paused or failed. The filter bar has an Apply button. 25 items per page with the usual pager; an empty list is an
  empty state, and a filter without matches says so. Each Details link has an `aria-label` that names the kind, chat,
  schedule and due time, because the link texts of all rows are alike.
- **Private chats.** Their items show "Private chat" instead of the chat and no text or title; only the detail link tells
  them apart. The person is never named in the list.
- **Detail.** Chat, topic, kind, status, creator, schedule, time zone, next due, counters, last outcome, created and
  updated times and, for a reminder, the last delivery and the full text; for a task, the last run, the failures in a row,
  its title and its full prompt (line breaks kept). The buttons Pause (active, or a task paused after failures), Resume
  (paused), Run now (tasks) and Remove lead to the confirmation pages; a failed task has Run now (the retry) and Remove
  only. The creator is named by the catalog entry of their private chat (display name, else `@username`, else its
  title), else "Unknown user". For an item of a private chat the detail page, which an admin opens deliberately, says
  "Private chat with <display name or @username>" (just "Private chat" without a catalog name); the list never does.
- **Run now.** The confirmation page (tasks only; a reminder redirects with a message) says the task runs once outside
  its schedule with its due time kept, that the result is posted to the task's chat and topic, that a failed run posts a
  failure notice with a Retry button there, and what a success changes (a failed one-shot completes, a task paused after
  failures resumes, an admin's pause stays). The POST calls `RunNow` with the signed-in admin as actor. The call is
  synchronous but belongs to the scheduler, not to the request: the page waits up to five seconds, then answers either
  way. It reports "The task run was started" only when the scheduler accepted the run (it finished, or is still going),
  "The run could not be started" when the wait ended before that, or why the run was refused (busy, tasks disabled for the chat, the
  access policy, the history unavailable, the bot stopping or not ready); **it never shows a failure text**, the chat's
  failure notice does. The run is audited as `schedule.run` (`admin_audit_log.md`).
- **Returning to the list.** The Details link carries the list's filters and page in `back`; the detail page, the action
  links and the confirmation form pass it on, and the redirect after an action (also a no-op or a refusal) goes back to
  `/schedule` with exactly those filters. The value is parsed again and rebuilt from the list's own parameters, so it can
  only lead to a list URL of this server.
- **Actions** use the service's `AdminRemove`, `Pause` and `Resume` with the signed-in admin as actor (recorded in the
  audit log, not logged). Pausing a task the scheduler paused after failures is allowed and makes the pause the admin's
  (the marker is cleared, so a later successful run does not resume it); pausing or resuming a failed task is a no-op
  that says to run it again or remove it. The confirmation page says what happens: removal cannot be undone (and a run in
  progress finishes); pausing is an
  admin control over delivery only, not enforcement, since the creator can still remove or change the item or create a
  new one through the bot; resuming a recurring item continues with its next occurrence (missed ones are skipped) and
  resuming an overdue one-shot says it will be delivered at once. An action that changes nothing (already paused,
  already active, already removed) writes nothing and says so in a message; an item delivering at that moment gives a
  "try again" message. A one-shot task whose run is in flight is stored as done, so its detail page is a 404, but its
  remove confirmation still works (`scheduled_tasks.md`, "Removal mid-run"): it says that the task is running now, that
  this run finishes and that removing it stops the task from being reopened if the run fails, and it shows no next due
  time. A normal log line records the action and the reminder ID, never the text.

### Audit log

The audit log page (#117) is the read-only viewer of the administrative audit log (`docs/specs/admin_audit_log.md`). It
reads `audit.Service.List` through the narrow `AuditReader` interface (`Deps.AuditLog`) and is absent, with its
navigation entry, without it. Recording is separate: the web layer hands `Deps.Audit` the actions it performs itself
(statistics resets, backup exports), and the services record the rest.

- **Table.** Newest first: time (UTC), who, via (a `web`, `telegram` or `unknown` tag), action, chat, target, change
  (old value, an arrow, new value) and detail. A setting is shown by its label and its values as the settings pages show
  them (`adminconfig.DisplayValue`); an unset chat override reads "not set (inherited)". A prompt or multiline value is
  shown as stored, a fingerprint (`sha256:<12 hex>, <N> bytes, <M> lines`), never text. A setting the bot no longer
  knows keeps its stored name and values. A profile change (`profile.create`, `profile.update`, `profile.delete`; the
  "Profiles" group of the action filter) has the target "Interaction profile", never the stored `custom:` ID, and shows
  the compact summaries as old and new value. The "Stickers" group of the action filter holds the sticker actions; a
  record of a set has the target "Sticker set <name>", an edit of one sticker "Sticker <set>/<sticker>".
- **Who.** Name of the administrator's private chat in the catalog (display name, else `@username`, else title), else
  "Administrator #N" by position in `BOT__ADMIN_IDS`, else "Former administrator". No administrator ID appears anywhere in
  the HTML, in a filter value or in a link. A former administrator cannot be selected in the filter (only the configured
  ones are offered); their records stay visible in the unfiltered list.
- **Chat.** "Global" for bot-wide records. A group chat is named from the catalog and links to its page (`chat <id>` when
  the catalog does not know it, as on the Chats pages). A private chat (positive ID) is "Private chat", never named,
  numbered or linked. The chat filter offers "all", "Global" and the catalog's group chats; its value is the group chat
  ID, as in the Chats pages' URLs, and a private chat's ID is ignored.
- **Filters and paging.** The filter bar has an Apply button. A filter value that is malformed or not one of the offered
  options is ignored. Paging is keyset: the "Older" link carries `before=<id of the last record shown>` and the filters,
  so records added meanwhile do not shift a page; "Newest" leads back. An empty log, a filter without matches and the
  end of the log are each an empty state.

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
- Every non-empty chart and table has a collapsed **Data as text** block with the same numbers as plain aligned text,
  for pasting into a note or to an agent. The rows of a table and the lines of its text block come from the same cells.
- A figure with nothing counted (every count zero, and for a rate every denominator zero) shows its question and one
  line, "Nothing counted yet in this selection.", in a quiet empty-state box instead of an empty chart, a table of zeros
  and a text block; it has no Data as text, as there is nothing to paste. A rate over a nonzero denominator is a result
  even at a count of zero (`0.0% (0/4)`): its figure is drawn. The page of a selection without any observation says so
  once and shows no figures.
- A table that only repeats the numbers of its chart (the rate figures) is collapsed into a **Table** block next to
  Data as text. A table that carries more than its chart (more columns, such as Compare and Tools, the percentiles of
  a latency histogram, or rows the chart leaves out) stays visible. Tables are the shared table style inside a
  horizontal scroller; its row label column stays at the left while the table scrolls sideways (as in the overrides
  overview), and column headers wrap instead of being cut.
- Long chart labels get a wider label column, up to a cap, then wrap onto a second line, and are cut with an ellipsis
  only after that; the full label is the tooltip. A histogram's y axis has three or four round ticks with light grid
  lines.
- A slim filter bar on top of the interaction views (not a card): all chats or one group, profile, decision model, each
  select with its label above it and "Clear selection" when a selection is narrowed; the observation period start (UTC)
  and the number of resets are muted text under it. The Apply button applies the selection.
- A reset applies to one dataset (general, interaction, tools, llm) and is global within it, whatever the page's selection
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
| Tools | Which tools earn their place in the context? | One table of the registered tools that were advertised or called, with the ones never advertised and never called folded into a `<details>` below it ("N tools never used in this selection"; both parts sorted alike, and Data as text lists every tool): advertised turns, utilization, attempts, succeeded, failed, rejected, recovery, p50, p90 and flags (never advertised, advertised but unused, no longer registered; under a chat selection the first two read "in this selection", because they describe that chat only); a stacked bar of attempts; a by-model view; a detail page with error classes, error codes and the latency histogram. |
| LLM | How fast and reliable are the model requests? | Requests by kind (chat, tool turn, summary, image, router) as a stacked bar of OK, timed out, canceled and failed with a table of counts and rates, each over the kind's requests so the four outcomes add up; a latency histogram per kind with p50, p90 and p99 approximated from the bins (covering every request, timeouts and failures included, and labelled so); average prompt and completion tokens per kind over the requests that reported usage, with how many did, and the cached prompt share (over the prompt tokens of the requests that reported a cached count, "—" when none did); one table row per kind and model with outcomes, p50, p90, average tokens and the cached prompt share. Filter bar: kind and origin. Page notes: load and residency time are not reported by this backend; the MiniMax image recognizer bypasses the LLM service and is not measured; router rows carry the origin of the turn that asked; a response without choices counts as failed. |

Notes:

- The tool table shows p50 and p90, not p95, because the snapshot holds p50, p90 and p99 and no p95. The tool detail
  page also shows p99. A percentile in the open-ended last bin is printed as a lower bound (`≥`).
- Sorting the tools table is done by the server through `sort` and `dir` links (whitelisted columns), not by script, so
  it works without JavaScript.
- The LLM dataset (`llm_requests`, `llm_request_metrics.md`) has no chat dimension at all, so its filter bar has no chat select and
  the page cannot show a chat or a user. Its by-model table merges the origins per kind and model; the roll-up is
  a web-only view of the snapshot and is not part of the JSON export. Its reset is global within the dataset and
  acknowledges the reset generation with the persister like the interaction and tools resets.
- The tool dataset has no profile or decision-model dimension, so the tools views have a chat select only. Model
  attribution is not kept per chat, so the by-model view says it is unavailable under a chat selection.
- Custom interaction profiles (#163) are keyed by their ID like the built-ins, under one profile cap of 8
  (`statistics.MaxTrackedProfiles`; the built-ins share it, further profiles fold into the disclosed overflow bucket;
  a slot is held until the interaction statistics are reset, a deleted profile's included). The scope bar, the Compare rows and the Scores titles label them from the catalog by name, after the built-ins;
  a custom profile that was deleted but still has counts reads "Deleted profile (<8 hex>)" (the hex part of its ID, so
  several deleted profiles stay apart) and stays selectable. The query parser accepts any ID of the custom shape without
  checking that the profile exists, on purpose: statistics outlive profiles. The Scores markers come from the catalog
  and are the profile's current thresholds; with no catalog entry there are none.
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
- A pending backup import lives in memory: it ends with the session and when the bot restarts. A review shows chats by
  their catalog name followed by the chat ID in brackets, as `Name (ID)` (private chats too, as in the file the admin
  uploaded, as on `/chats`); one the bot has not seen is `chat <id>`.
- Administrator IDs are read at startup, so a change of `BOT__ADMIN_IDS` needs a restart.
- The UI is served at the root of its own host name; there is no sub-path mode.
- The sign-in flow has not been verified against a real Telegram token: it is built from the documented protocol and
  tested against fakes only. Not confirmed: that the user ID is carried in the `id` claim of
  the `profile` scope (the fallback to `sub` was removed on purpose, section 4), whether Telegram echoes `nonce` (it is
  checked when present and not required), whether PKCE is enforced on its side, and how redirect URLs are matched. If
  sign-in fails and the log says the token "carries no numeric user id", the claim is the first thing to check.
