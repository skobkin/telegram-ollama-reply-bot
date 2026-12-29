# Repository Guidelines

## Project Structure

- Entrypoint: `cmd/bot`
- Runtime wiring: `internal/app`
- Config loading and defaults: `internal/config`
- Telegram handlers, history, and request flow: `internal/telegram/bot`
- LLM requests, prompt rendering, and model checks: `internal/llm`
- Article extraction: `internal/content/extractor`
- Shared support code: `internal/support/...`

## Working Rules

- This is a containerized Go server app.
- Do not write runtime data into the project directory.
- Prefer simple changes over speculative abstractions.
- Use `context.Context` on IO boundaries.
- When a feature grows large enough to hurt readability or context usage, split it into focused files instead of growing a single large file.

## Configuration Boundary

- Runtime-tunable settings — model selections, interaction profiles, prompts, per-chat overrides, and the spend and behavior limits admins tune (timeouts, history and tool-loop limits, cooldowns, search provider and extractor order, fetch limits, the log level) — live in SQLite via `internal/adminconfig` (FieldSpec system, `RuntimeSettings`) and are managed from the admin UI; they are operation snapshots, not deployment configuration. See `docs/specs/runtime_settings.md`.
- Deployment configuration — endpoints, credentials, infrastructure, memory and storage budgets, hard toggles — stays in ENV via `internal/config`. Endpoint URLs and credentials must never move into the database; when adding a backend connection, follow the ENV-section pattern (validation at boot, secrets excluded from logs).
- Retiring an environment variable means importing its value in a migration (with a comment naming where each hard-coded default comes from) and removing it from `Config`; the startup warning (`config.UnreadEnvVars`) then reports it to operators who still set it.
- Do not add new runtime settings as environment variables, and do not add new endpoints or credentials as database fields; pick the side that matches the kind of value (#139).

## Privacy And State

- Treat chat history, summaries, image metadata, caches, and similar runtime state as ephemeral unless the task explicitly introduces durable storage.
- Preserve the boundary between ephemeral conversational state and persistent operator-managed data.
- Do not introduce new durable storage for chat/user data without making the persistence decision explicit in code, tests, and docs.
- The administrative audit log (`internal/audit`, SQLite table `admin_audit_log`) is persistent operator data, not conversational state: it stores who (an administrator's ID, never displayed), when, the interface, the action, the scope and shortened old/new values of administrative changes, kept for the `audit_retention_days` setting (default 180, 0 = forever). It never stores prompt text (a fingerprint with the size instead), chat history, message text or secrets, and a failed audit write never undoes the change (see `docs/specs/admin_audit_log.md`).
- The sticker catalog (`internal/stickers`, SQLite tables `sticker_sets`/`sticker_entries`) is persistent operator-managed data, not conversational state: only administrators change it, and the model can only search it and send its active entries, named by semantic ID, mood or emoji (see `docs/specs/sticker_catalog.md`).
- Scheduled items (`internal/reminders`, SQLite table `reminders`) are durable, operator-visible data: reminder text and, for scheduled tasks (#175), the title and the model-written prompt are stored in SQLite like reminder text, shown in full only on the web schedule page's detail view, never recorded in history and never logged at normal log levels. Chat history and what a task run reads stay volatile (see `docs/specs/scheduled_tasks.md`).
- Conversation history and the image description cache live behind one storage contract with two backends, in-process memory and the `historyd` daemon. Both stay volatile, `internal/state/memory` is the only implementation of storage behaviour, and nothing may answer from partial history (see `docs/specs/history_storage_contract.md`, `volatile_history_service.md` and `history_service_integration.md`).
- Named custom interaction profiles (SQLite table `interaction_profiles`, schema v23) are persistent operator-managed configuration, not conversational state: they hold no chat data, are written only through `adminconfig.Service` and travel in the settings backup (see `docs/specs/custom_interaction_profiles.md`).
- Admin emergency alerts must keep working when only Telegram is reachable (see `docs/specs/admin_alerts.md`).

## Logging And Safety

- Use structured logging with actionable fields.
- Keep normal log levels free of full prompts, raw chat history dumps, admin data, secrets, tokens, and large article or image payloads.
- DEBUG logging may include extra investigation detail when needed, but keep it narrowly scoped and do not leave broad sensitive dumps enabled by default.
- Register every new secret-bearing configuration value (API tokens, keys, credential header values, URL-embedded passwords) in `newSecretScrubber` (`internal/app/scrubbing.go`) so Sentry events, log records, and HTTP-client error chains stay secret-free. The scrubber is the content-based backstop for the shape-based layers (`safeerr`, `urlredact`); a secret missing from that registry can surface verbatim in error messages, logs, and Sentry issue titles.
- The `historyd` daemon has its own registry: it registers `HISTORYD__AUTH_TOKEN` in its own scrubber (`internal/historyd/run.go`), as the bot's registry lives in `internal/app/scrubbing.go`; a new daemon secret goes there.

## Testing And Completion

- New functionality should be designed for thorough testing and should come with proper coverage.
- When modifying existing functionality, add as much useful coverage as practical without large refactors.
- Small refactors are acceptable when they materially improve testability, readability, or regression protection.
- Avoid large refactors whose main outcome is a higher coverage number without meaningful engineering benefit.
- When introducing backward-incompatible changes, update `UPGRADE.md` with concise instructions for migrating to the new version.
- Before finishing normal tasks, format changed Go files, run `golangci-lint run ./cmd/bot/... ./internal/...`, and run `go test ./...`.
- For larger tasks, also build the binary into `/tmp`, not the project directory.
- Validate Docker only when the task changes Docker or build configuration.
- If `PLAN.md` exists and is relevant to the task, update it before finishing.

## Commits

- Use Conventional Commits consistent with the existing history.
