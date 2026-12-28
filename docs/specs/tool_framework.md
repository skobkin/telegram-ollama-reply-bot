# Tool representation and runtime (#176)

Native tool definitions own descriptions and argument schemas. Generated policy
contains the general tool guidance and tool names grouped by advisory invocation
category; it does not authorize calls or classify user intent.

Each generation iteration resolves private presentations from registered definitions,
the operation's captured model configuration, existing run restrictions and local
availability state. Registry definitions and schema buffers remain unchanged.
The captured configuration also carries the per-chat web search permission
(`TurnConfig.WebSearchEnabled`, #151): `search_web`'s `Resolve` hook fails closed
on it, so a disabled chat neither advertises nor dispatches the tool, and the
value stays fixed for the whole run.

The URL fetch policy (`TurnConfig.URLFetchPolicy`, #213) is captured the same way;
an unset value means `known_only`. `fetch_url_content`'s `Resolve` hook hides the
tool under `off` and describes the restriction under `known_only`, and the handler
enforces it (`internal/tooluse/fetch_policy.go`): a URL must appear in a message not
written by the bot (history, the triggering message, what either replies to) or
among the conversation's remembered tool-returned URLs: those of `search_web`, the
feed URLs `find_feeds` returns and the item links `read_feed` returns (#225; one
per-conversation set of at most 256 canonical URLs, memory only). Both sides are
compared in one canonical form, which is also what gets requested. A refusal is a
non-retryable `url_not_permitted` tool error. Do not add a trusted source whose
text the model, a fetched page or an MCP server can write; the feed tools are the
one deliberate exception (owner decision, #225): they return the exact URLs a
feed or page advertised, never anything the model composed. The trust that
creates is transitive and the owner accepted it: a user-posted page lets
`find_feeds` trust the feeds it advertises on any host, and `read_feed` trusts up
to 30 publisher-chosen links per call. Injected text in a feed can therefore steer
which of those links the model opens, and the publisher can observe which one was
fetched, a low-bandwidth selection channel bounded by the tool-loop limit. It
cannot cause a fetch of a URL the feed did not itself supply. Operators who
cannot accept that use `off` (or accept `unrestricted` knowingly); no further
option exists.

`read_feed` and `find_feeds` (#225) are registered by `AttachFeedFetcher` and share
the fetch tool's `Resolve` behavior (hidden under `off`, described under
`known_only`) and its `permittedFetchURL` check. They use the shared SSRF-hardened
fetcher with the run's fetch limits; the fetcher takes the accepted content kind
per call (`Fetch` HTML only, `FetchFeed` feed documents only and returned
untranscoded (`internal/content/feed` applies the HTTP charset to a document that
declares none; a declaration in the document wins), `FetchPageOrFeed` for discovery), so the article path stays
HTML-only. Parsing is `github.com/mmcdole/gofeed` behind `internal/content/feed`.
`read_feed` drops whole trailing items to fit its result budget.

Dispatch requires membership in that iteration's advertised set and a fresh local
availability check. Earlier calls in a sequential batch may make later calls
unavailable. External availability refreshes happen before generation, not during
ordinary argument validation.

The loop retains its iteration limit, sequential calls, events and authoritative
returned records. Terminal say_nothing stops pending calls and generation;
ordinary side effects remain non-terminal. Restricted React exposes only its
allowed tool and completes on a confirmed reaction.

Runs carry a `Proactive` flag set from the trigger the bot derived from Telegram
metadata (never from model output). Tools use it for limits that must not get in
the way of an explicit request, such as the proactive-only sticker cooldown.

Scheduled task runs (#175, `scheduled_tasks.md`) use the same loop with a message-free target and a fixed tool
allowlist (`AllowedTools`): the registry minus the tools flagged `ScheduleChanging` (they create, change or remove
scheduled items; `add_scheduled_task` and the reminder tools carry the flag). The allowlist is never nil, since a nil
allowlist means the full registry. The run's requester identity is 0, so no tool runs with the authority of the task's
creator, and errors are silent (the scheduler reports a failed run). `add_scheduled_task` uses a `Resolve` hook, so the
tool is neither advertised nor dispatchable in a chat with tasks disabled or on a proactive turn; the same hook keeps
`add_schedule_item` and `update_schedule_item` off proactive turns.

## Model-facing argument schema

The schema sent to the model is an adjusted copy of the registered one
(`internal/tooluse/model_schema.go`), for built-in and MCP tools alike. For a
root object with non-empty `properties`, `additionalProperties` that is absent or
`false` becomes `true` and root `anyOf`/`oneOf` are removed, after the fields that
only their alternatives declare are added to `properties` as optional ones; a schema-valued
`additionalProperties`, property order and tools without properties are left as
they are. The registry definition is never changed.

This works around llama.cpp: its Gemma 4 tool grammar accepts argument keys only
in alphabetical order, so a model writing `operation` first could not add
`hours` afterwards ([#35022](https://github.com/ggml-org/llama.cpp/issues/35022),
fix pending in PR 35198), and builds before b13043 drop `properties` that sit
beside a root `anyOf`/`oneOf`. The adjustment can be removed once fixed builds
are the norm. Until then the grammar does not block invented argument names:
handlers that decode strictly still reject them, the others ignore them, and MCP
servers validate their own input. The tools that change the schedule decode
strictly, so a mistaken name cannot report success while keeping the old
schedule. State conditional requirements in the tool description and in argument
errors, not only in the schema.

Limits of the adjustment:

- Only the root is adjusted, so nested objects can still hit the ordering
  problem. Built-in nested schemas must handle it themselves, as
  `decision_assess` does for its `questions` items; MCP ones are sent as they are.
- The open object helps ordering only in the Gemma 4 grammar. Other llama.cpp
  grammars keep declared names in order.
- Removing a root `anyOf`/`oneOf` also removes the requirements stated there, and
  fields its alternatives declare through a `$ref` or a deeper `anyOf`/`oneOf`, so
  for MCP tools the model no longer sees them.

When a call fails with class `invalid_arguments`, the `tool call failed` warning
also carries `argument_names` (sorted, only names declared in the root
`properties` of the tool's schema, matched without case and logged as declared) and `unknown_argument_count`. Argument values
and undeclared names are model-written text and are never logged.

## Errors, results and authoritative execution

Model-facing errors use `code`, `class`, `message`, `retryable`, optional
`recovery_hint` and `retry_after_seconds`. Invalid local arguments permit corrected
model calls. A rate limit requires waiting; cancellation and ambiguous side effects
must not trigger immediate replay. There is no automatic tool retry mechanism.
Raw external error text is not forwarded to logs or model-facing failures.

Returned records include handler execution, error classification/retryability and
side-effect certainty (`none`, `not_applied`, `confirmed`, `unknown`). They remain
authoritative independently of event delivery and are the input of the aggregate
tool statistics (`docs/specs/tool_statistics.md`); records themselves are never
persisted.

Statistics-facing record metadata (#178):

- `Rejection` distinguishes calls rejected before handler execution:
  `not_registered` (the model-chosen name matches no registered tool),
  `not_advertised` (registered, but not in that iteration's advertised set) and
  `unavailable` (advertised, but the fresh availability check failed). The
  model-facing result and the events stay identical (`tool_unavailable`). The raw
  name of a `not_registered` call is never an aggregation key.
- `ResultPreparation` (`complete`, `reduced`, `failed`) classifies how the
  model-facing result message was *prepared*. It does not claim delivery: terminal
  completion, cancellation, restricted completion or loop exhaustion can end the
  run before any later generation request carries the message. Status and side
  effects stay authoritative and independent of it. The classification is
  returned by the serializer from the path it actually took (not inferred from
  the produced JSON): `reduced` covers normalization shortening an error message
  or hint, budget reduction (also of an already truncated result) and an error
  contract kept while optional data was dropped; `failed` is the generic delivery
  failure replacing an irreducible or unserializable result. The wire format is
  unchanged.
- `Result.AdvertisedTools` is the sorted union of names advertised in generation
  requests that were actually submitted (an iteration whose request preparation
  failed contributes nothing); each name counts once per run.
- `Runtime.ToolNames()` is the registered catalog in registration order. It is
  static after startup.
- `empty` is a successful status (`execution.StatusEmpty`): the tool ran and
  validly found nothing.
- Calls skipped after an accepted terminal completion or a context-done batch
  abort produce no record.

Final JSON budgets count escaped serialized characters. Reduction shortens text
and omits complete collection items with explicit `truncated` and bounded
`reductions` metadata. Identity fields, numeric values and indivisible semantic
units are never rewritten. An irreducible/unserializable result produces an
explicit delivery error carrying the original `execution_status`, without changing
the authoritative call status or confirmed effects. The minimum budget is 512;
explicit smaller MCP deployment budgets fail boot validation.
