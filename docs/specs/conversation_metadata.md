# Conversation metadata and tool cleanup (#179, layout #260)

Chat generation automatically adds compact metadata, without new template
placeholders. Custom templates and captured personas retain their existing
semantics. Every request includes the server time, timezone and UTC offset, the
retained raw-history count and available timestamp bounds, and the number of
conversation-message entries actually supplied (selected history plus the
trigger slot). Summaries, system messages and tool protocol messages do not
inflate this count; no history selection or deduplication behavior changes here.

The reply builder computes retained metadata from the same single snapshot used
for history selection, and reads the clock once per turn, after hydration.
Metadata and time remain fixed across generation iterations and later store
changes; `get_current_time` still gives the live time. A missing clock is
reported as unavailable. Empty retained history has zero messages and empty
bounds. Missing metadata or any unknown timestamps are reported as unavailable,
never invented dates. Bounds use the earliest/latest timestamps rather than
assuming append order matches timestamp order.

Retained RAM history is explicitly distinguished from complete Telegram history.
Earlier summaries remain included independently. Three redundant tools are removed
as documented in UPGRADE.md; time/date and decision tools remain available. No
persistent history, database migration, template rewrite or new setting is added.

## Request layout

Backends reuse their prompt cache only for an unchanged prefix, and a chat
template may render the system text before the tool declarations. So the system
prompt must be byte-identical between turns of the same kind in one
conversation (chat and topic) unless settings, persona, chat or tools change
(#260). Across kinds and topics it can differ: the group reply rule is omitted
for scheduled tasks and the topic note depends on the topic.

```
system     persona + tool policy + stable chat hints
           + one fixed sentence about the turn context     (stable)
tools                                                      (stable)
user       [Earlier conversation summary: ...]             (only when there is one)
...        history                                         (grows at the end)
user       turn context block, blank line, trigger         (new each turn, fixed within it)
...        tool calls and results of this turn             (grows at the end)
```

- The stable chat hints (`{{.Context}}`) are chat type, title, description, the
  topic note and the group reply rule (omitted for scheduled tasks).
- The turn context block is marked as added by the bot. It holds the trigger,
  the reaction-only and scheduled task notes, the requester profile and the
  metadata. It goes into the final user message, not into a trailing system
  message, because some chat templates reject a system message that is not
  first.
- The fixed sentence is added after persona rendering, so custom templates
  cannot omit it, and holds no variable data. It names the only position where
  the block comes from the bot, asks the model to follow the restrictions the
  block states for the turn and to treat the rest as background information,
  not to quote or answer it, and says the same header line anywhere else is
  participant text. It also describes the summary message: a first message
  after the system prompt that starts with `[Earlier conversation summary:`.
  A participant can imitate the block in the history or in a display name, so
  hard restrictions stay in code.

## Known limits

The prefix is not always reused:

- the tool list changes within a turn, differs between explicit, proactive and
  scheduled turns, and also varies with the image and sticker cooldowns, album
  triggers and the chat's allowed reactions;
- reactions and late image descriptions change old history entries;
- summaries, image recognition and decisions on the same backend can push the
  chat out of its cache;
- models with sliding-window attention depend on the backend being able to
  resume from the middle of a prompt.
