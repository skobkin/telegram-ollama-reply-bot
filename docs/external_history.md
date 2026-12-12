# External history daemon (`historyd`)

This guide is for operators who run the bot with `STATE__BACKEND=remote`. The design is in the
specs: [volatile history service](specs/volatile_history_service.md),
[bot integration and outage behaviour](specs/history_service_integration.md) and
[admin alerts](specs/admin_alerts.md).

## What it is and when to use it

By default (`STATE__BACKEND=memory`) the bot keeps conversation history and image descriptions in
its own memory, and a bot restart or update loses them. This needs no setup.

`historyd` is an optional second process that holds the same data in RAM, outside the bot. The bot
can then restart or be updated without losing history. Neither side writes history to disk.

It costs:

- a second container to run, size and update with care;
- the pause on outage: while the daemon cannot be reached, the bot reads no Telegram updates at all
  (see [What happens during an outage](#what-happens-during-an-outage));
- a daemon restart, for any reason, loses all history and image descriptions.

Use it when bot restarts are frequent (updates, configuration changes) and the history matters
across them. Otherwise keep `memory`.

## How it fits

- One image, two subcommands: `bot` (the image default) and `historyd`. Run the daemon from the
  same image with the command `historyd`.
- The bot talks to the daemon over ConnectRPC on plain HTTP, with a bearer token shared by both
  sides.
- There is no fallback: in remote mode the bot never keeps history locally. When the daemon is gone,
  the bot pauses.
- One daemon serves one bot. Never point two bots at the same daemon: conversations are keyed by
  chat and topic ID only, and the daemon does not know which bot calls it, so the two histories
  would mix and messages would go unanswered as repeats. Run one daemon per bot.
- Protocol rule: the bot and the daemon must speak the same protocol version; there is no
  compatibility between versions. An incompatible pair (or a wrong token) found at startup makes the
  bot exit with an error, without an admin message. A mismatch found while the bot runs, for
  example after the daemon was replaced, pauses the bot and raises the `historyd.incompatible`
  alert.

## Configuration

### Daemon

The daemon reads only `HISTORYD__*`, `STATE__*` and `LOG__*`. It needs no Telegram or LLM settings.

| Variable | Default | Rule |
|---|---|---|
| `HISTORYD__LISTEN_ADDR` | none | Required, `host:port`. An empty host (`:8091`) listens on all interfaces |
| `HISTORYD__AUTH_TOKEN` | none | Required: at least 32 characters of visible ASCII, no spaces |
| `STATE__MAX_BYTES` | `536870912` (512 MiB) | Total state budget |
| `STATE__HISTORY_MAX_BYTES` | `402653184` (384 MiB) | History budget |
| `STATE__IMAGE_CACHE_MAX_BYTES` | `67108864` (64 MiB) | Image description cache budget |
| `STATE__HISTORY_STREAMS_MAX` | `1024` | Conversations (chat or topic) kept |
| `STATE__IMAGE_CACHE_TTL` | `24h` | Lifetime of a cached image description (Go duration) |
| `LOG__LEVEL` | `info` | Daemon log level: `debug`, `info`, `warn` or `error`. The bot sets its own level in the admin menu (⚙ System ▸ Log level) |

Every `STATE__*` value must be positive, or the daemon refuses to start. The daemon's total and
history budgets are larger than the bot's own defaults; the other three match them.

Generate the token with:

```shell
openssl rand -hex 32
```

A hex token also avoids Compose's `$` interpolation.

### Bot

| Variable | Default | Rule |
|---|---|---|
| `STATE__BACKEND` | `memory` | Set to `remote` |
| `STATE__REMOTE__URL` | none | Daemon base URL, `http` or `https`, for example `http://historyd:8091`. No credentials, query or fragment; a path prefix is allowed |
| `STATE__REMOTE__AUTH_TOKEN` | none | The daemon's `HISTORYD__AUTH_TOKEN` |
| `STATE__REMOTE__TIMEOUT` | `5s` | Time budget of one daemon operation, retries included |

The daemon ends every request at 30 s whatever the bot allows, so a `STATE__REMOTE__TIMEOUT` above
30 s does not let a slow request finish. A larger value also lengthens the bot's shutdown (see
[Restarts, updates and shutdown](#restarts-updates-and-shutdown)).

The five `STATE__*` limits above apply in the daemon. Set on the bot in remote mode, they are
ignored, and the bot logs this WARN at startup:

```text
history limits are ignored with the remote backend, set them on the daemon
```

### Administrators

Outage alerts go as direct messages to `BOT__ADMIN_IDS`. Each administrator must have opened a
private chat with the bot and pressed Start, or Telegram refuses the message: the bot logs
`alert recipient refused` and tries again every 10 minutes. With no administrators the alerts go
only to the logs and Sentry, and the bot says so at startup:

```text
no administrators configured: history service alerts go only to logs and Sentry
```

## Deployment

The image and Compose stack are the usual ones; see the example stack in
[docker-stacks](https://git.skobk.in/skobkin/docker-stacks/src/branch/master/telegram-llm-bot). No
Compose file ships with this repository. The snippets below are **fragments**: they show only the
keys this guide is about and must be merged into your own Compose file. This guide assumes Docker
Compose on one host; under Swarm, for example, `mem_limit` and `memswap_limit` do not apply and a
failing healthcheck restarts the task.

### Daemon service

- **Image**: its own pinned tag (or digest), never `latest` and never a tag you change when you
  update the bot. A shared tag recreates the daemon on every bot update and wipes history.
- **Command**: `command: ["historyd"]`.
- **Network**: only one network, declared `internal: true`. No `ports:`.
- **Read-only root**: `read_only: true`.
- **`/data`**: the image declares `VOLUME /data`, which would create an anonymous volume. The daemon
  does not use it: mount a small `tmpfs` there instead, as in the fragment.
- **Privileges**: `cap_drop: [ALL]`, `security_opt: [no-new-privileges:true]` and
  `user: "65534:65534"` (nobody); the daemon needs no files and no capabilities, and was verified to
  start this way.
- **Memory**: `mem_limit` with an equal `memswap_limit`, so the container gets no swap. Do not
  rely on `mem_swappiness`: Docker ignores it on cgroup v2 hosts. Without the equal limit, host-wide
  swap is still in play. See [Sizing](#sizing) for the value.
- **Restart**: `restart: unless-stopped`.
- **Token**: `${HISTORYD_AUTH_TOKEN:?}`, read from an `.env` file next to the Compose file, with
  tight permissions (`chmod 600 .env`). Compose then refuses to start when the variable is missing.

### Bot service

- The three remote variables, with the same token variable as the daemon.
- The daemon's internal network added to the bot's normal network, which keeps its access to
  Telegram and the LLM backends.
- `stop_grace_period: 30s` (see [Shutdown](#shutdown)).
- No hardening keys: they have not been verified for the bot, which writes its SQLite database under
  `/data`.

### Fragment

```yaml
# Fragment: only the keys this guide is about. Merge it into your own Compose file.
services:
  historyd:
    image: skobkin/telegram-llm-bot:0.35.0  # pinned; not changed when the bot is updated
    command: ["historyd"]
    environment:
      HISTORYD__LISTEN_ADDR: ":8091"
      HISTORYD__AUTH_TOKEN: ${HISTORYD_AUTH_TOKEN:?}
    networks: [history]
    read_only: true
    tmpfs:
      - /data:size=64k,mode=0700
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    user: "65534:65534"
    mem_limit: 1700m
    memswap_limit: 1700m
    restart: unless-stopped

  bot:
    image: skobkin/telegram-llm-bot:0.35.0  # updated on its own
    environment:
      STATE__BACKEND: remote
      STATE__REMOTE__URL: http://historyd:8091
      STATE__REMOTE__AUTH_TOKEN: ${HISTORYD_AUTH_TOKEN:?}
    networks: [default, history]
    stop_grace_period: 30s

networks:
  history:
    internal: true
```

`.env` next to the Compose file:

```shell
HISTORYD_AUTH_TOKEN=<token>
```

`docker compose config` prints the interpolated token: do not paste its output anywhere.

### Start order

No `depends_on` is needed: a bot that starts before the daemon starts paused and resumes once the
daemon answers. Leaving it out also keeps `docker compose up -d bot` from touching the daemon; with
`depends_on`, that command also recreates a daemon whose image or configuration changed. Never use
`condition: service_healthy` (see [Container health](#container-health)).

### Host networking

With `network_mode: host`, an empty listen host (`HISTORYD__LISTEN_ADDR=:8091`) listens on every
interface of the host. Use a private network as above; if host networking cannot be avoided, bind
to `127.0.0.1:8091`.

## Security

- The transport is plain HTTP (HTTP/1.1 and h2c). The bearer token and the history cross the
  network in clear text, so only the bot may reach the daemon.
- The daemon has no connection cap: a client that reaches the port can open as many connections as
  it likes. Keep the network bot-only (an `internal: true` network with the two services and
  nothing else), and never let a second bot use it: one daemon per bot.
- With plain `http://` the bot ignores the proxy environment variables, so history never crosses an
  HTTP proxy in clear text. With `https://` it follows them. It never follows redirects.
- A daemon on another machine needs a reverse proxy in front of it that terminates TLS, and an
  `https://` URL on the bot. Neither the bot nor the daemon speaks TLS. The proxy must:
  - pass requests up to 4 MiB and responses up to 16 MiB;
  - allow a request to run for 30 s, the daemon's own ceiling;
  - answer directly, without redirects (the bot does not follow them);
  - restrict access by source address: the published port has only the bearer token in front of it.

  This setup has not been tested end to end by the project.
- The token is scrubbed from logs and Sentry events by both processes. Rotating it means changing
  both sides, and changing it on the daemon restarts the daemon, so it resets history.
- The data must not reach disk: no swap (`mem_limit` equal to `memswap_limit`), no core dumps (the
  daemon disables them itself at startup and makes itself non-dumpable), no volumes, and a read-only
  root filesystem.

## Sizing

Measurements from development, not guarantees: the idle daemon uses about 75-80 MiB of RSS, and RSS
grows to about 2.5-3 times the history bytes the daemon accounts for (1.08 GB RSS at 386 MB of
accounted history).

Rule for the container memory limit:

```text
mem_limit ≈ 3 × STATE__MAX_BYTES + 100 MiB
```

With the default `STATE__MAX_BYTES` (512 MiB) that is 3 × 512 + 100 = 1636 MiB, about 1.6 GiB; the
fragment rounds it up to `1700m`. Recompute it when you change `STATE__MAX_BYTES`.

- Reaching the budget trims history (the oldest messages of a conversation, or whole
  conversations); the daemon does not grow past it.
- A limit set too low turns into an OOM kill, which is a daemon restart: a full reset. Err high.
- With the [health check](#container-health), add 50 MiB: each check runs a second process (about
  40 MiB at its peak) inside the same limit. The fragment's `1700m` covers it with the defaults.
- The bot's history settings keep its reads small: one read asks for at most *History window* +
  2 × *Summarize after* messages (💬 Replies & history in the admin menu). A window of 0 reads the
  whole history (see [Known limitations](#known-limitations)).

## What happens during an outage

### The pause

While the daemon cannot be reached or rejects the bot, the bot is paused: it reads no Telegram
updates. Everything waits, including `/stats` and admin commands. Reminders set by users are still
delivered on time and recorded once the daemon is back.

### Alerts

| Key | When the first message is sent |
|---|---|
| `historyd.unavailable` | After a 2-minute grace. A paused start whose daemon answers within the grace sends nothing |
| `historyd.incompatible` | At once |
| `historyd.epoch_changed` | At once, one message per daemon restart; further restarts within 10 minutes are combined into one later message with a count |

- An open incident is reminded 6 hours after it started, then every 24 hours. The messages warn
  that Telegram drops updates older than 24 hours, and an extra reminder comes at 20 hours.
- "Resolved" is sent after the condition has been clear for 2 minutes.
- When Telegram itself cannot be reached either, the alerts cannot be delivered; only Sentry learns
  of it (`admin alert reached no administrator: <key>`).

### Recovery

Telegram keeps undelivered updates for 24 hours. After recovery the bot catches up in order, one
update at a time, each recorded before the next (waiting at most 30 s for each). Messages older
than the global admin setting `Skip replies to messages older than` (default 10 minutes) are
recorded but not answered.

Commands older than that setting are not run either: `/stats`, `/reset` and admin commands (and
replies to admin prompts) are dropped without being recorded, and user commands (`/start`, `/help`,
`/summarize`) are recorded but ignored. Repeat them after recovery.

Bot messages sent while the daemon went away, and incoming messages already being handled (these
get no reply), wait in an in-RAM outbox (at most 1000 entries and 4 MiB) and are stored in order
before the bot resumes. An entry that fails 5 times while the daemon is available, or that the
daemon rejects, is dropped and counted lost.

### What is lost

- Outbox overflow: the oldest entries are dropped.
- A history write without a Telegram message ID that may have reached the daemon is not repeated
  (it may already be stored).
- A reaction update that arrives as the daemon goes away is held for 15 seconds, then lost.
- Updates older than 24 hours, if the outage lasts that long.

While the bot is `incompatible` it only checks whether the daemon accepts it again, so a daemon that
then goes away is not noticed: the "rejects the bot" alert stays until the daemon accepts the bot,
and only then does an outage show as `unavailable`.

## Restarts, updates and shutdown

### What keeps history

| Event | History |
|---|---|
| Bot restart or update | Kept |
| Daemon restart, update, any configuration change (token, limits, log level) or any change to its Compose service definition | Lost; a running bot reports it with `historyd.epoch_changed` and a Sentry message |
| Whole-stack restart (`docker compose down`/`restart`), host reboot, or a Docker engine restart or upgrade (unattended upgrades included) unless `live-restore` is on | Lost, and nothing reports it: the restarted bot has no earlier daemon to compare with |

### Updating

- Keep separate image tags for the bot and the daemon, and update the bot with
  `docker compose up -d bot`. Plain `docker compose up -d` recreates every service whose image or
  configuration changed, the daemon included.
- Exclude the daemon from automatic updaters (Watchtower and the like).
- Protocol: check the new version's protocol before updating the bot. Start the new image's
  daemon once and read the `protocol` field of its `historyd started` line:

  ```shell
  docker run -d --name historyd-protocol-check --network none \
    -e HISTORYD__LISTEN_ADDR=127.0.0.1:8091 -e HISTORYD__AUTH_TOKEN="$(openssl rand -hex 32)" \
    skobkin/telegram-llm-bot:<new-version> historyd
  sleep 2
  docker logs historyd-protocol-check
  docker rm -fv historyd-protocol-check
  ```

  Compare it with the running daemon's `historyd started` line. With the same protocol, update the
  bot alone. With a different one, both must be updated, which resets history; a new bot against
  the old daemon exits at startup.

### Shutdown

Set `stop_grace_period: 30s` on the bot in remote mode. Docker's default 10 s can be too short.

At shutdown the bot cancels every update handler at once; it does not wait for the *Processing
timeout* setting, which plays no part in the shutdown. A cancelled handler can still finish
work that must not be lost, side by side with the others:

| Work | Time budget |
|---|---|
| Recording a message Telegram already confirmed | `2 × STATE__REMOTE__TIMEOUT + 1 s`, at least 5 s (11 s by default) |
| Writing an image description to the cache | 5 s |
| Deleting a live preview message | 3 s |

The bot waits for the handlers for at most `2 × STATE__REMOTE__TIMEOUT + 5 s`, and never less than
10 s (15 s by default), which covers the longest of these. A handler still running then is left
behind (logged as `update handlers still running after the shutdown deadline`, with a count), and
the bot goes on with the remaining steps, one after the other:

| Step | Time budget |
|---|---|
| Final statistics flush to SQLite | 5 s |
| Final outbox flush to the daemon | 3 s |
| Sending alerts still due (such as a pending "Resolved") | 3 s |
| Sentry flush | 2 s |

The worst case with the defaults is 15 + 5 + 3 + 3 + 2 = 28 s, so 30 s leaves a margin. For another
timeout use `2 × STATE__REMOTE__TIMEOUT + 18 s`, rounded up to the next 10 s (40 s at
`STATE__REMOTE__TIMEOUT=10s`). With a healthy daemon the shutdown is normally much shorter; the
worst case comes from a daemon that is already stopped, as with `docker compose down`.

Closing MCP sessions (when MCP is enabled) is not counted. A kill at the end of the grace costs the
last statistics flush, outbox entries not yet stored (bot messages missing from history after the
restart), a pending "Resolved" message and unsent Sentry events. It does not corrupt history or the
database.

The daemon stops within 5 s, so Docker's default 10 s is enough for it.

With the `memory` backend the handler wait is 10 s and the same steps (without the outbox) add up to
at most 20 s, so Docker's default 10 s can already cut the final statistics flush there too.

## Monitoring

### `/stats`

`/stats` and the admin UI Statistics screen show a `history` and an `alerts` block; the fields are
listed in [the integration spec, §8](specs/history_service_integration.md#8-stats). Worth watching:

- `history.backend`: `remote` once the bot uses the daemon;
- `history.availability.state`: `available`, `unavailable` or `incompatible`;
- `history.daemon.epoch_changes`: daemon restarts seen by this bot process;
- `history.outbox.lost` and `history.outbox.dropped`: writes that never reached the daemon;
- `history.gate.closures`: how often the bot paused;
- `history.conversations.trimmed_messages` and `history.conversations.stream_evictions`: history
  removed to stay within the daemon's budget or conversation limit (see [Sizing](#sizing));
- `alerts.undelivered`: alerts that reached no administrator.

While the bot is paused, `/stats` waits like every other command, and after a pause longer than
the stale-message age it is dropped as old (see [Recovery](#recovery)): send it again. The web
admin UI's Status page (README, "Web admin UI") shows the same two blocks and does not wait for
Telegram updates, so it keeps answering during a pause.

### Log lines

Logs are JSON; the text below is the `msg` field. Alert on these ERROR lines:

| Line | Meaning |
|---|---|
| `history service unavailable, the bot is paused` | The daemon cannot be reached |
| `history service rejects the bot, the bot is paused` | Token or protocol rejected while running |
| `historyd connection failed` | The daemon rejected the bot at startup; the bot exits |
| `alert undelivered` | An alert reached no administrator |

Context lines:

| Line | Level | Meaning |
|---|---|---|
| `historyd connected` | INFO | Startup reached the daemon (with `daemon_version`): the deployment works |
| `history service available again` | INFO | The pause ended |
| `history service unreachable, starting paused` | WARN | The daemon was not reachable at startup |
| `historyd hello failed, retrying` | WARN | First startup attempt failed |
| `historyd restarted` | WARN | The daemon restarted; history was reset |
| `historyd availability changed` | WARN, INFO on recovery | The monitor's view of every change |
| `historyd calls failed` | WARN | Failed daemon calls in the last minute |
| `history outbox dropped its oldest entries` | WARN | Outbox overflow |
| `history append without a message ID lost: the daemon may have stored it` | WARN | See [What is lost](#what-is-lost) |
| `history outbox dropped an entry the store never took` | ERROR | An entry failed 5 times |
| `history outbox dropped an entry the store rejected` | ERROR | The daemon refused an entry |
| `history outbox dropped an entry without a message ID: the daemon may have stored it` | WARN | See [What is lost](#what-is-lost) |
| `history outbox dropped an entry without a message ID: the daemon restarted and rejected it` | WARN | The daemon restarted while the entry waited |
| `history outbox closed` | INFO, WARN if anything was lost | Final outbox flush at shutdown |
| `history outbox closed with entries left` | WARN | Entries lost at shutdown |
| `history service paused during shutdown` | INFO | The daemon went away after the shutdown signal |

Every outbox loss line starts with `history outbox dropped` or `history outbox closed` (the
latter only at WARN), or is the `history append without a message ID lost` line above, so matching
those prefixes catches future variants too.

Noise to expect:

- Each change is logged twice: the monitor's `historyd availability changed` and the app's line.
- A paused start logs `historyd hello failed, retrying`, `history service unreachable, starting
  paused`, then that pair.
- The monitor's WARN also appears on a normal stack stop, when the daemon stops together with the
  bot; the app then logs `history service paused during shutdown` at INFO and raises nothing. Do not
  alert on the monitor's WARN.

### Daemon log

The daemon logs JSON too. Lines worth knowing:

| Line | Level | Meaning |
|---|---|---|
| `historyd started` | INFO | Start, with `protocol`, `version` and the limits in effect |
| `historyd stopped` / `historyd stopped with an error` | INFO / ERROR | Clean or failed stop |
| `historyd requests rejected` | WARN | At most once a minute, rejections counted per reason (`UNAUTHENTICATED` for a wrong token, `PROTOCOL_MISMATCH` for a version mismatch) |
| `historyd rpc panicked` | ERROR | A request panicked; it was answered with an internal error |
| `evicting conversation stream` | WARN | A whole conversation was dropped to stay within the budget or the conversation limit |

### Sentry

With `SENTRY__DSN` set, the bot sends one Sentry message per edge: `historyd unavailable`,
`historyd rejects the bot`, `historyd restarted: conversation history was reset`; plus `admin alert
still open: <key>` at each reminder and `admin alert reached no administrator: <key>`. Pauses after
the shutdown signal send nothing.

### Startup rejection

A bot the daemon rejects at startup (token, protocol, or any other non-transient error) exits with
the ERROR line `historyd connection failed` and a Sentry exception, but sends no admin message. With
a restart policy it then crash-loops. Watch the container's restart count
(`docker inspect --format '{{.RestartCount}}' <container>`) and that ERROR line.

This holds only when the daemon answers the bot's two startup attempts. When the daemon comes up
later, which is common without `depends_on`, the bot starts paused instead, and its first contact
finds the rejection: the bot stays paused as `incompatible` and the administrators get the
`historyd.incompatible` alert.

### Container health

A paused bot keeps running, so container status alone does not show a pause. With
`HTTP__LISTEN_ADDR` set, the bot's `GET /healthz` answers `paused` (status 200) while it is paused, and
`app health bot` exits 0 for it: the bot's health check (README, "Health check") stays healthy,
because restarting the bot does not end a history outage. Watch the alerts and the logs for pauses.

For the daemon, `app health historyd` runs inside its own container. It reads the daemon's
`HISTORYD__LISTEN_ADDR` and `HISTORYD__AUTH_TOKEN`, so the check command carries no token, and calls
`Hello` and then `Health` over loopback (an empty, `0.0.0.0` or `[::]` host is dialed as loopback).
It prints one word and exits 0 only for `ok`; otherwise it prints `unreachable` (no answer within
3 s, or not answering as the daemon), `rejected` (the token was refused), `incompatible` (another
protocol version) or `error`, and exits 1. A configuration it cannot load prints nothing on stdout
and a `health check failed: …` line on stderr, also with exit 1. A successful check is not logged by
the daemon and does not touch history; a rejected one shows in the daemon's `historyd requests
rejected` warning, at most once a minute. Each check runs a second process inside the daemon's
memory limit (see [Sizing](#sizing)). Adding the check to a
running daemon recreates the daemon on the next `up -d`, which resets history: add it before the
first start or with the next planned daemon update.

```yaml
# Fragment: add to the historyd service.
services:
  historyd:
    healthcheck:
      test: ["CMD", "/app/app", "health", "historyd"]
      interval: 30s
      timeout: 5s
      retries: 3
```

**Never wire it to anything that restarts the daemon** (autoheal, orchestrator liveness checks): a
daemon restart is a full reset. Do not make the bot wait on it with `depends_on: condition:
service_healthy` either: the bot does not need it, as it starts paused, and with `depends_on`
Compose recreates a changed daemon when you bring up the bot (see [Start order](#start-order)).

## Known limitations

- After a week without updates Telegram may restart `update_id`. A long-lived daemon can then reject
  reaction updates for a retained message until that message leaves history.
- Alert state is in memory: after a bot restart, conditions that still hold are raised again, and an
  incident still open at shutdown is not followed up unless it is raised again.
- `/stats` waits behind the pause like every command, and is dropped as old once the pause outlasts
  the stale-message age: during an outage, learn the state from the alerts and the logs.
- There is no high availability or replication, by design: the daemon is one process with one
  copy of the data.
- A *History window* of 0 (💬 Replies & history) sends a chat's whole history with every reply.
  Through the daemon a read over 16 MiB fails, and that chat then gets no replies (logged as
  `cannot read history for turn`); such a history is far beyond any model's context anyway.
