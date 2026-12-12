# Volatile history service: `historyd` (#150)

**Status:** Accepted
**Related:** [storage contract](history_storage_contract.md),
[bot integration](history_service_integration.md)

## 1. Shape

- One binary and one image. The binary requires a subcommand, `bot` or `historyd`; without one it
  prints usage and exits non-zero. The image has `ENTRYPOINT ["/app/app"]` and `CMD ["bot"]`.
- `historyd` serves the shared memory engine over ConnectRPC. It holds data in RAM only.
- Restarting the daemon intentionally loses everything.

## 2. Configuration

`historyd` has its own loader and needs no Telegram or LLM settings.

| Variable | Rule |
|---|---|
| `HISTORYD__LISTEN_ADDR` | Required; there is no default bind |
| `HISTORYD__AUTH_TOKEN` | Required: at least 32 bytes of visible ASCII (no spaces); registered in the daemon's secret scrubber |
| `STATE__*` limits | Same meaning as in the bot; the daemon has larger defaults for `STATE__HISTORY_MAX_BYTES` (384 MiB) and `STATE__MAX_BYTES` (512 MiB). Every limit must be positive |
| `LOG__LEVEL` | Daemon log level (`debug`, `info`, `warn`, `error`; default `info`). The bot no longer reads it: its level is the `log_level` runtime setting |

The daemon reads only `HISTORYD__*`, `STATE__*` and `LOG__*`.

## 3. Protocol

- Protobuf package `historyd.v1` with `HistoryService`, `ImageCacheService` and `SystemService`.
  Future data kinds (#199, #200) become new services.
- `SystemService.Hello` returns the protocol version, build version, epoch (instance ID) and uptime.
  `Health` is the liveness check. Both require authentication.
- Every request carries `x-historyd-protocol` and `x-historyd-epoch`. The epoch is empty only on
  `Hello`. A mismatch is a `FailedPrecondition` error with a typed detail, which the client maps to
  `ErrIncompatible` or `ErrEpochChanged`.
- No compatibility between protocol versions. A golden test over the descriptor forces a version
  bump whenever the `.proto` changes.
- Generated code is committed and excluded from lint and format. `buf` runs through a pinned
  `go run` from `go generate` and is not a module dependency.

## 4. Transport and security

- Plain HTTP only (HTTP/1.1 and h2c). TLS, when needed, is terminated by a reverse proxy.
- Bearer token, compared in constant time over SHA-256 digests.
- Server-side deadlines and request size limits.
- Error messages never contain text, queries or summaries: they reach bot logs and Sentry.
- Logs carry scope IDs, counts and durations only.
- At startup the daemon disables core dumps and makes itself non-dumpable.

## 5. Deployment requirements

No published port, no data volume (the image declares `VOLUME /data`; `historyd` does not use it),
read-only filesystem, no swap, and a network only the bot can reach. The operator guide is
[`docs/external_history.md`](../external_history.md).

`app health historyd` is the container health check: it reads the daemon's own listen address and
token, calls `Hello` and then `Health` over loopback, prints one state word (`ok`, `unreachable`,
`rejected`, `incompatible`, `error`) and exits 0 only for `ok`; a configuration it cannot load is
reported on stderr instead, with exit 1. It hardens itself like the daemon
and never prints the token. Nothing may restart the daemon on a failed check: a restart is a full
reset.

## Appendix: Limits and error details

### Limits and timeouts

| Limit | Value | On breach |
|---|---|---|
| Request message (`MaxRequestBytes`) | 4 MiB | `ResourceExhausted` |
| Response message (`MaxResponseBytes`) | 16 MiB | `ResourceExhausted` / `RESPONSE_TOO_LARGE` |
| Request context (`RequestTimeout`) | 30 s ceiling; a shorter client deadline stays shorter | `DeadlineExceeded` |
| `ReadHeaderTimeout` / `ReadTimeout` | 10 s / 30 s | connection cut |
| `WriteTimeout` / `IdleTimeout` | 60 s / 120 s | connection cut |
| `MaxHeaderBytes` | 64 KiB | HTTP 431 |
| Graceful shutdown | 5 s, then the remaining connections are closed | |

An over-limit response is an error, never a truncated read: the daemon does not decide which part of
a history the bot may lose. The bot therefore keeps its own context limits set in remote mode, so its
reads stay well below the response limit.

### Gate order

Every request passes one HTTP middleware that wraps the whole mux, before the body is read or
decoded. Unknown paths pass it too, so they answer `Unauthenticated` without a token (no path
probing).

1. `Authorization` must be exactly one header `Bearer <token>`: case-sensitive scheme, one space.
   The token is compared in constant time over SHA-256 digests. Failure: `Unauthenticated`.
2. `x-historyd-protocol` must be present once and equal the protocol version. Failure:
   `FailedPrecondition` / `PROTOCOL_MISMATCH`.
3. `x-historyd-epoch` must be present once and equal the daemon epoch, except on
   `SystemService/Hello`. A missing, empty or different epoch is `FailedPrecondition` /
   `EPOCH_CHANGED`.
4. A declared `Content-Length` over the request limit is `ResourceExhausted` / `REQUEST_TOO_LARGE`.
5. The request context gets the 30 s ceiling; then the Connect handler decodes the message.

The daemon sends `x-historyd-protocol` and `x-historyd-epoch` response headers only to a caller that
passed step 1: on success and on the protocol, epoch and size errors (so a client can adopt the new
epoch), never on `Unauthenticated`.

Gate failures are logged at DEBUG with the reason and the RPC name (`unknown` for other paths),
plus at most one WARN line per minute counting the rejections per reason. No header value is logged.

### Reasons and codes

Every error the daemon itself produces carries a `historyd.v1.ErrorDetail` with a reason and a
constant message.

| Reason | Code | Cause |
|---|---|---|
| `UNAUTHENTICATED` | `Unauthenticated` | Missing or wrong bearer token |
| `PROTOCOL_MISMATCH` | `FailedPrecondition` | Missing or different protocol header; `ErrIncompatible` |
| `EPOCH_CHANGED` | `FailedPrecondition` | Missing, empty or different epoch; `ErrEpochChanged` |
| `REQUEST_TOO_LARGE` | `ResourceExhausted` | Declared request size over 4 MiB |
| `RESPONSE_TOO_LARGE` | `ResourceExhausted` | Response message over 16 MiB |
| `STALE` | `Aborted` | `ErrStale` |
| `INVALID` | `InvalidArgument` | `ErrInvalid` or a rejected request field |
| `NOT_FOUND` | `NotFound` | `ErrNotFound` |
| `UNAVAILABLE` | `Unavailable` | `ErrUnavailable` |
| `INTERNAL` | `Internal` | Any other error, or a recovered panic (the panic value is neither logged nor sent) |
| none | `DeadlineExceeded` / `Canceled` | Context errors keep their meaning |

Errors raised by Connect itself carry no detail and carry Connect's own text: a malformed body,
and the size limits Connect enforces (a request without a declared length, or a compressed one,
that decodes past 4 MiB; the send limit behind the response check). For the size limits the code
`ResourceExhausted` is the contract; the reason detail may be missing. The text of a malformed-body
error is not guaranteed content-free: Connect's JSON codec (protojson) can quote the offending
token of a JSON request. The bot's client sends binary protobuf only, so it never receives such an
error; no historyd handler echoes request fields.

### Client-side mapping

The bot's client turns an error into a storage sentinel with constant text; the server's message is
dropped. The error of `Hello` also names the Connect code and, on a transport failure, the cause, so
that the operator can tell why the bot cannot start.

| Received | Sentinel |
|---|---|
| `STALE` | `ErrStale` |
| `NOT_FOUND` | `ErrNotFound` |
| `INVALID`, `REQUEST_TOO_LARGE`, `RESPONSE_TOO_LARGE` | `ErrInvalid` |
| `UNAVAILABLE`, `INTERNAL`, an unknown reason | `ErrUnavailable` |
| `UNAUTHENTICATED`, `PROTOCOL_MISMATCH` | `ErrIncompatible` |
| `EPOCH_CHANGED` | `ErrEpochChanged` |
| No detail: `Unauthenticated` | `ErrIncompatible` |
| No detail: `ResourceExhausted`, or `InvalidArgument` sent by the server | `ErrInvalid` |
| No detail: anything else (a proxy answering for a stopped daemon, a transport failure) | `ErrUnavailable` |
| `DeadlineExceeded` / `Canceled` | The context error if the caller caused it, else `ErrUnavailable` |

A `Hello` answered with another protocol version, and an unknown status value in a response, are
`ErrIncompatible` too.
