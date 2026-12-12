# Non-text messages in retained history (#187)

Retained conversation history used to hold only text. Polls, quizzes, dice, charts and stickers the bot sent
through tools, delivered reminders, and non-text messages from users (stickers, voice notes, documents, ...)
were missing or stored as empty entries, so the model could neither read nor refer to them.

## Persistence decision

**Nothing here is durable.** Descriptions live in the same in-memory history as every other message and follow
its retention, eviction, reset and summarization rules. No new table, file or snapshot is introduced, and no
binary content or Telegram file identifier is retained for these entries.

## Representation

`state.Message.Attachment` (`Kind` + `Label`) is a bounded, single-line, text-only description. Photos keep their
dedicated `HasImage`/`ImageMeta` representation. One renderer, `Attachment.Placeholder()`, produces
`[Poll: "Dinner?" — Pizza / Sushi]`, and every consumer uses it: prompt context, summarization transcripts, the
proactive decision history, the history search index, `search_history`, `get_message_thread_context` and
`get_message_context`. Tool results additionally expose `attachment_kind` (and `search_history` exposes `is_me`).

The one exception is the bot's own assistant turns in the prompt, rendered by `Attachment.SentNarration()` as an
action: `(sent a sticker via send_sticker: 😀 cat waving)`. A bracketed placeholder there reads as something the model
itself wrote, and models copy the format of their own earlier turns, typing `[Sticker: …]` as text instead of calling
the tool.

Labels are built by `internal/telegram/msgdesc` and are privacy-conservative: contacts and locations are
described only as `[Contact]` / `[Location]` (no phone numbers, names or coordinates); quiz answers and
explanations are never part of a label; charts are described from their spec (`bar: Votes`), never from pixels;
generated images (`generated_image`, #189) are described by the caption the bot sent, else a short prompt excerpt
(≤ 80 characters), and narrated as `(sent a generated image via generate_image: …)`.

## Recording

`Bot.RecordBotMessage` is the single path for bot-authored entries. It stamps authorship and scope, defaults the
timestamp, appends to history and replays reactions that arrived during the send window. Text replies,
tool sends and delivered reminders all use it.

- Tools: `Runtime.recordSent` is called right after a **confirmed** send (a send error, a nil message or a
  non-positive message ID records nothing). The entry carries Telegram's message ID and timestamp, the call's
  chat/topic scope and bot authorship; its text is empty.
- No reply relationship is stored: these sends carry no reply parameters.
- Recording does not depend on execution events or tool history, so a send is recorded exactly once.
- Charts, generated images and stickers carry no image metadata, so the vision model is never asked to describe the
  bot's own output.
- Scheduled tasks (#175, `scheduled_tasks.md`): the final text of a run is posted to the task's chat and topic as an
  ordinary non-reply message that starts with `🕛 ` and is recorded as a bot message like any other reply (after a
  confirmed send, in the topic scope of the task). The task's prompt is never recorded. The failure notice
  (`🕛 Scheduled task "…" failed.`) is a status message and is not recorded.
- Reminders: `reminders.Service` records the delivered `🔔 …` text after a confirmed send only. The
  scheduler starts, and may deliver an overdue reminder, before `Bot.Run` is called, so app wiring passes the
  identity verified at startup (`Bot.SetIdentity`, guarded by a lock) before attaching the recorder: the entry always
  carries the bot's real name and username.

## Incoming and quoted messages

User messages are labelled in `tgUserMessageToMessageData`. A reply to a bot poll, sticker or chart resolves to
the stored entry, or — when none is stored (restart, eviction) — to the described fallback instead of being
dropped for lacking text. The fallback for a chart is just `[Chart]`: its spec cannot be recovered from the photo,
and its image data is dropped so the vision model is never asked to describe the bot's own output. Users'
reactions to recorded bot media are stored like reactions on text replies.
