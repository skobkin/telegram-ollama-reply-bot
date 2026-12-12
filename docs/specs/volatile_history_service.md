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
| `HISTORYD__AUTH_TOKEN` | Required, with a minimum length; registered in the daemon's secret scrubber |
| `STATE__*` limits | Same meaning as in the bot; the daemon has larger defaults for `STATE__HISTORY_MAX_BYTES` and `STATE__MAX_BYTES` |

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
`docs/external_history.md`.
