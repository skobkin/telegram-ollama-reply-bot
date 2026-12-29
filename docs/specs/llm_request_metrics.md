# LLM request metrics (#194)

## 1. Scope

Content-free metrics about the requests the bot sends to a language model, split by request kind: latency, prompt and completion tokens, timeouts, failures and the share of the prompt the backend served from its cache (#260). The statistics extend the shared `internal/statistics` collector as one more persistent dataset (`llm_requests`). This document covers the dataset and its instrumentation points (section 6); the web views are specified with their own changes. Tool usage and interaction statistics are separate datasets (`tool_statistics.md`, `interaction_statistics.md`).

## 2. Persistence decision

The dataset is **persistent, aggregates only**, like the interaction and tool datasets. It holds counters, latency histogram bins, token sums (including cached prompt tokens), the observation-period start and the reset count per key. It never holds prompts, model output, message text, error text, chat or user identifiers, request IDs or per-request timestamps. Model names are deployment configuration and are kept, bounded as below. One whole-row snapshot lives in `statistics_snapshots` under the dataset name `llm_requests` (format version 2) and is restored on start. Version 2 added the prompt cache sums; a version 1 row restores with zero sums and is saved as version 2, and a version 1 payload that holds non-zero cache sums is malformed. An older build leaves a version 2 row untouched. There is no migration: the table is shared and the name is accepted by registering the dataset with the persister. An unreadable row is quarantined as `llm_requests.unreadable`; a row of a newer format version is left untouched and never written (downgrade protection); both follow `interaction_statistics.md` section 6.

## 3. Keys and observations

A row is keyed by `(kind, origin, model)`.

- **Kinds:** `chat` (first generation request of a turn), `tool_turn` (later requests after tool results), `summary`, `image`, `router` (System One decisions).
- **Origins:** `explicit`, `proactive`, `scheduled` (a scheduled task run), `none`. The known sets are the `llmKinds` and `llmOrigins` lists in `internal/statistics/llm.go`; adding a value means adding it there. The persisted payload carries kind and origin as strings, so a payload written by a build that knows more values (for example an origin added by a later build) still restores, is rendered after the known values and survives the next save.
- **Outcomes:** `ok`, `timeout` (deadline exceeded), `canceled`, `failed` (any other error).
- **Per row:** outcome counts, a latency histogram (the shared latency bins, 100 ms to 120 s, open-ended top bin; every outcome is binned) and prompt/completion token sums with the number of requests that reported usage. Averages divide by that number, never by all requests, and are `null` when none reported usage.
- **Prompt cache (#260):** per row, the cached prompt tokens, the prompt tokens of the requests that reported a cached count and the number of those requests. A backend that reports no count (`usage.prompt_tokens_details` absent) is different from one that reports 0. One limit: a `prompt_tokens_details` object without `cached_tokens` (for example one with only audio or image counts) is recorded as a reported 0, because the client library cannot tell the two apart, so such a backend shows 0% instead of "—". A count is used only together with usage and is clamped to 0..prompt tokens. `cached_prompt_share` is the cached tokens over the prompt tokens of the reporting requests only, never over all prompt tokens, and is `null` when there is nothing to divide by.
- **Models:** at most `MaxTrackedModels` (8) tracked names; further models and identifiers over 128 bytes (never truncated) fold into one tagged overflow bucket, disclosed in snapshots and exports.

Observations with an unknown kind, origin or outcome are dropped; `ObserveLLM` returns whether the observation was recorded, so every instrumentation point is tested against a real collector. An empty model name is recorded under the placeholder `(unknown model)`: it uses a model slot like any name, but is never recorded under an unselectable empty key. There are no model load-time metrics: the only backend adapter does not report them.

## 4. Snapshots, export and reset

`LLMSnapshot(filter)` returns an immutable view (totals, roll-ups by kind, origin and model, and the rows) for an optional kind, origin and model filter; a model filter never matches the overflow bucket. `LLMJSON` renders the versioned export `tg-llm-bot/llm-request-statistics` (version 2: version 1 plus `cached_prompt_tokens`, `cache_reported_prompt_tokens`, `cache_reporting_requests` and `cached_prompt_share` in every `tokens` block) with the observation-period start and the reset count. `ResetLLM` starts a new generation and clears the dataset; it is global within the dataset and independent of every other dataset. The `(generation, revision)` rules of the persister apply unchanged, so a delayed pre-reset write is rejected by the store.

## 5. Restore validation and bounds

Restore validates the payload before installing anything and leaves the dataset untouched on failure: dictionary caps and model references, label shape (lower-case letters, digits, underscores, 32 bytes), at most 16 distinct kinds and 16 distinct origins (counted over the payload together with this build's known sets, so a payload this build wrote itself always restores), no duplicate rows, histogram bin count, latency total equal to the request count, usage requests not above requests, no tokens without usage, requests that reported a cached count not above the usage requests, cached tokens not above the prompt tokens of those requests and these not above all prompt tokens, and no cache sums without such a request. The worst-case payload is derived from the real constants and asserted against the write limit in `internal/statistics/bounds_test.go`.

## 6. Instrumentation points

Every observation is content-free: kind, origin, model name, duration, outcome class and token counts, never a message, response or error text.

- **`llm.Service.Generate`** times the backend call and reports through `Service.SetObserver` (an interface that `*statistics.Collector` satisfies; nil observes nothing). The outcome comes from the error: `context.DeadlineExceeded` is `timeout`, `context.Canceled` is `canceled`, any other error is `failed`. Tokens are read from the response when it reports any usage, the cached prompt count only then and only if the backend sent `prompt_tokens_details`. The turn totals of the tool loop do not sum cached tokens. The kind derives from `Request.Feature` and, for chat, `Request.Iteration` (0 is `chat`, later is `tool_turn`); the origin is `Request.Origin` (the zero value means `none`). Requests that never reach the backend (no model selected, unsupported capability) are not observed. The main service and a dedicated image-endpoint service both report.
- **Tool loop** (`internal/tooluse`): each request carries its loop iteration and the origin `explicit`, `proactive` or `scheduled` from the turn mode.
- **Summaries** (`Summarize`, `SummarizeSilent`) are `summary` with origin `none`: they are housekeeping without a conversational trigger, whoever asked.
- **Image recognition** through the OpenAI-compatible recognizer is `image` with origin `none`. Recognizers that do not go through `llm.Service` (the MiniMax VLM recognizer) are not measured, and the page must say so.
- **System One decisions** are wrapped in `internal/app` (`observedSystemOne`): kind `router`, the decision model's name, no tokens. The interaction engine's decisions are `proactive`; a decision tool carries its turn's origin on the context (`llm.ContextWithOrigin`). Requests the client rejects before sending anything (`ErrNotConfigured`, `ErrInvalidRequest`) are not observed.

A later origin (`scheduled`) is added to the origin list in `internal/statistics/llm.go` and to `llm.Origin`.

## 7. Web page

The web admin shows the dataset at `/statistics/llm` ("How fast and reliable are the model requests?", `web_admin.md` section 9), with a JSON download at `/statistics/export/llm.json` and a confirmed reset at `/statistics/reset/llm`. The reset acknowledges the generation `ResetLLM` returns with the persister, like the other datasets. The page prints every rate with its denominator ("—" for none), shows canceled requests next to the other outcomes so the shares add up, says that latency covers every outcome, and notes what is not measured (load and residency time, the MiniMax recognizer). The kind-by-model table uses `LLMSnapshot.ByKindModel`, a roll-up over the origins that is served to the web views only and kept out of the export. The tokens table and the models table have a "Cached prompt" column: the cached share with both numbers, "—" when no request reported a count, with its denominator in the table note.
