# System One runtime model selection (extension to #128)

## 1. Scope

Extend, do not replace, the existing #128 runtime model selection design. The normal LLM used for text generation and the System One model used for semantic decisions are separate capabilities, settings, endpoints and clients. Reuse the existing admin settings architecture and storage contracts. Default behavior with no System One configuration is unchanged.

## 2. Configuration and resolution

- System One endpoint/base URL (explicit contract for `/v1/systemone`), credentials and infrastructure controls remain deployment configuration (ENV or existing secret mechanism), not user-editable DB settings. Do not infer this endpoint from model names. Without a dedicated endpoint the main LLM connector, URL and token together, serves decisions (#217): it already receives the conversation for generation, and no decision request is sent until an administrator selects a decision model.
- The default System One model ID is a persisted global runtime setting. Per-chat settings can inherit or override it. Expose an explicit unset/disabled state if supported by the existing settings model; distinguish that from inheritance. Existing generation model settings keep their semantics.
- Use the existing model catalog / selector mechanism where applicable; a configured list or validated explicit ID must work even if backend discovery is unavailable or does not distinguish decision models. Do not assume every `/v1/models` entry is System One capable. The picker leaves out entries whose advertised capabilities say they do not answer decisions; entries that advertise nothing stay listed. Do not send real conversation content for model discovery or probe requests.
- At operation start resolve an immutable effective configuration (chat, model, timeout, policy and settings revision where needed). A model switch takes effect for subsequent operations, does not rewrite in-flight requests, and does not persist secrets.
- Use the same client/provider for interaction engine and explicit decision tools; no requirement for an extra service. The backend can be llama-swap with llama.cpp or another compatible provider. No fallback to another backend after a failed request; the main-connector default above is fixed at startup.
- A configured model is not an opt-in to unsolicited activity. Global interaction preset defaults to `Non-Interactive`; no existing chat changes behavior on migration. Decision tool availability is independent from interactivity.

## 3. Client boundary

Define an application-owned small interface accepting typed choice/noul/score requests and returning validated typed answers. Actual wire names/types must match the target `/v1/systemone` contract, not illustrative examples from planning. Prefer an existing maintained native Go SDK if its local endpoint, cancellation, timeout, response validation, and multi-question support are compatible. Otherwise use a minimal `net/http` adapter. Keep SDK wire types out of business logic. Use caller context, bounded request time and response size; avoid retries that can exceed the time budget. Reject missing, malformed, non-finite or out-of-range answers. Never log HTTP bodies or raw backend error bodies.

### Score answers

A `score` answer is an ordinal question over `N` levels (2–10). Backends and models read their distribution differently: LiquidAI's LFM3 D1 models report the median level by default, while older models and other backends may report the expected level. All are legitimate, so the client does not depend on the readout and never parses responses by model name.

- The wire `score` stays required, numeric, finite and inside `[0, N-1]`. Its value is not otherwise used.
- The probability distribution is validated strictly and completely (exactly the keys `0`…`N-1`, every value finite in `[0,1]`, sum within `1e-3` of 1).
- The application computes its own score from the validated distribution, in ascending level order: `sum(i * p[i]) / sum(p[i])`. The division compensates for the permitted sum-rounding error; without it a distribution summing slightly above 1 could produce a score above `N-1`. The reported probabilities themselves are kept unchanged.
- This score is ordinal, in `[0, N-1]`. Normalizing to `[0,1]` is the consumer's decision (participation relevance divides by 3; `decision_assess` does not normalize).
- `confidence` is optional metadata. Absence and zero are both valid, and no decision uses its value: it is neither a threshold nor a multiplier nor a calibrated probability. When present it must still be finite and in `[0,1]`, otherwise the response is rejected as malformed.
- The response's top-level `model` field may differ from the requested ID (llama.cpp can report a GGUF path). The requested ID stays authoritative for settings and statistics.

## 4. Admin UI and persistence

Add a separate System One selector in global model settings and in per-chat model settings, showing inherited/effective values. Reuse existing auth and callback protections. Changes persist and apply without process restart. Add migration/config docs and default values; existing installations continue to work without the new settings.

### Recommended model

The System One picker lists a recognized D1 2B first and marks it with ⭐. Recognized IDs are the `d1-2b` alias and LiquidAI's `d1-2B` repository name, optionally with `-GGUF`, a quantization and `.gguf` suffix; other publishers' names, Omni variants and partial matches are not recognized. Every recognized quantization is marked, although only Q8_0 was tested. The reasons and limits of the recommendation are in `interactive_participation.md` §4.

The recommendation is presentation only. It stores model IDs exactly as discovered, selects and persists nothing, does not change an existing global choice, a per-chat override or inheritance, does not change what "unset" means, and activates neither decision tools nor proactive participation. Manual ID entry stays available, and the other model pickers are unaffected.

## 5. Tests

- Global, inherited, overridden, disabled/unconfigured cases; switching generation model does not switch decision model or vice versa.
- Restart persists model settings but not chat history or decision content; no startup failure solely due to an optional missing decision backend.
- Transport tests with a fake HTTP server: typed batches, timeout, cancellation, invalid response and backend errors, no payload logging.
- Runtime model switch during request: stable snapshot and no cross-chat leakage.
- Smoke test against a locally configured System One backend using synthetic data, optional in CI; never require a running real model for unit tests.
