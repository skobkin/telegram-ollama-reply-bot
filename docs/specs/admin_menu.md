# Admin menu

The `/admin` panel: its layout and the conventions every screen follows. A new
setting or feature must fit these rules rather than add its own.

## 1. Goals

- Every setting has one obvious home.
- Global and per-chat settings look the same; the header names the scope.
- The current value is always visible, and so is whether a chat inherits it.
- The menu can be dismissed, so an admin can just talk to the bot.

## 2. Layout

```
🛠 Admin (dashboard)
  [recent chat] [recent chat] [recent chat]
  [💬 Chats]       [🌍 Global settings]
  [📝 Prompts]     [🔐 Access]            Prompts: the global prompts
  [📊 Statistics]  [🎟 Stickers]          Stickers: only with a catalog
  [✕ Close]

💬 Chats
  [🌍 Global]                             first row; hidden during a search
  [chat] [chat] …                         8 per page
  [‹ Prev] [● all] [○ groups] [○ private] [Next ›]
  [🔍 Search]

Settings hub (one screen for global and for a chat)
  [👤 Persona ›]         [🤖 Models ›]
  [🧠 Interactivity ›]   [💬 Replies & history ›]
  [📰 Link summaries ›]  [🛠 Tools ›]
  [📝 Prompts ›]         [⚙ System ›]        System: global only
  chat only:
  [✅ Add to allowlist | 🚫 Remove from allowlist]
  [↺ Reset settings (keep prompts)]
  [↺ Reset ALL]
```

The hub text shows the interactivity mode and interaction profile, and warns
when the scope has an interactive profile but no decision model. For a chat it
also shows the access state (four states: policy × membership) and lists the
overrides, settings and prompt templates separately.

### Sections

| Section | Global | Chat |
|---|---|---|
| 👤 Persona | character name, language, gender | same |
| 🤖 Models | generation, summarize, image recognition, image generation, System One decision | generation, System One decision |
| 🧠 Interactivity | interactivity mode, interaction profile, System One decision model, decision history, decision timeout, decision request size | interactivity mode, interaction profile, System One decision model |
| 💬 Replies & history | show reply previews, preview mode, processing timeout, history window, summarize after | preview mode |
| 📰 Link summaries | auto summary, minimum article length, repost cooldown, links per message | auto summary |
| 🛠 Tools ▸ ⚙ General | tool-call rounds, keep tool history, sticker cooldown | keep tool history |
| 🛠 Tools ▸ 🔍 Web | web search, search providers, URL fetching, fetch timeout, fetch size limit, fetch redirects, fetch user agent, extractors | web search, URL fetching |
| 🛠 Tools ▸ 🖼 Images | image recognition, image recognizer, image generation, generation cooldown, generation timeout, parallel generations | image recognition, image generation |
| ⚙ System | log level | not shown |
| 📝 Prompts | chat, summarize, image recognition, decision instructions | same |

🛠 Tools is a sub-hub of three sections. The Images section starts with a
status line naming the recognizer in use, its connection and model, or why
recognition is off (MiniMax without a usable key); it also warns while the
processing timeout is too short for image generation. The runtime settings
(numbers, durations, sizes, ordered lists, the log level) are described in
`docs/specs/runtime_settings.md`.

Hiding rules are render-time only; stored values are never changed:

- image recognition model: hidden when the active recognizer takes no model;
- image generation (setting and model): hidden without a generation backend;
- web search and search providers: hidden without a search provider key;
- chat preview mode and chat keep tool history: hidden while reply previews are
  globally off.

The System One decision model appears in both Models and Interactivity and
opens the same editor.

The sections table, the hiding rules, the unavailable-option reasons, the
section status lines and value formatting live in `internal/adminconfig`
(`Sections`, `Deployment`, `DisplayValue`), not in the Telegram layer, and the
web admin UI (`web_admin.md`) reads the same ones. A new setting is therefore one `FieldSpec`
plus one section entry, and it appears in both UIs. Only the callback codes
stay in `internal/adminui`. `Deployment` is built once in `app.Run` from the
environment (no search key, no generation backend, unusable recognizers, the
recognizer endpoint) and handed to every UI.

### Section screens

One button per setting, one per row: `Language: English ›`. In a chat the
button also says where the value comes from: `Language: English · global ›` or
`· override ›`. Labels are never cut; only long values are.

### Field editor

```
✎ Language — 💬 <chat>        (or — 🌍 Global)
Effective: English (inherited from global)
[● Use global (English)]      chat only
[○ …] one option per row      enums and on/off
[📋 Backend models]           model fields with discovery
[✏️ Enter value…]             text; model fields say "Enter model ID…"
[↺ Reset to default (…)]      global clearable fields with a stored value
```

- In a chat, "Use global" is the first option and carries the `●/○` mark like
  the others, so an override equal to the global value is still visible as an
  override.
- A selected global model can be cleared: `✕ Clear` for the generation,
  summarize and image recognition models (an unset summarize or image
  recognition model uses the generation model; no generation model means no
  replies), `↺ Reset to default (none)` for image generation and
  `↺ Reset to default (unconfigured)` for System One.
- The dashboard warns while no generation model is selected and while debug
  logging is on.
- Choosing an interactive profile as the global default asks for confirmation
  and shows how many chats inherit it.
- The interaction profile editor lists the built-in profiles, then the named
  custom profiles (#163, created and edited in the web admin; see
  `custom_interaction_profiles.md`) by name, up to 24 buttons with a note when
  more exist. A button carries a short index into the list drawn on screen,
  never the profile ID; a profile deleted since the list was drawn answers
  "This profile no longer exists" and redraws it. The coefficients are not
  editable here. The statistics profile filter still cycles the built-in
  profiles only.

### Prompts

Decision instructions are listed with the prompt templates and use the same
view, download, replace and upload actions. They remain a settings field (not a
prompt template): 4000 bytes at most, no template syntax, no built-in body.
Reset buttons: `↺ Reset to built-in` (global templates), `↺ Reset to default
(none)` (global instructions), `↺ Use global prompt` (chat scope).

### Chat resets

Both are confirmed, and the confirmation lists what will be removed.

- **Reset settings (keep prompts):** every setting override except decision
  instructions. Prompt templates stay.
- **Reset ALL:** every setting override including decision instructions, and
  every chat prompt template. Settings are removed first; if removing a
  template then fails, the menu says which part was done.

Access (allowlist membership) is not an override and is never touched.

## 3. Conventions

- **Footer** on every screen below the dashboard, as the last row:
  `[‹ Back] [⌂ Home] [✕ Close]`. The confirmation screen has
  `[Confirm] [Cancel]` and `[✕ Close]` only.
- **Home** clears the back history. Back from the dashboard goes nowhere.
- **Pagination:** `‹ Prev` / `Next ›`; the page number is in the text, never a
  button.
- **Selection** is marked `●/○` everywhere.
- **Notices:** `✅` done, `⚠️` problem, `ℹ️` information.
- **Values** are shown by one formatter: enum labels, `On`/`Off`, `—` for
  unset. Raw storage values are never shown.
- `➕ Add chat` lives in Access only.
- Spelling: "built-in".

## 4. Audit trail

Every change the menu makes to the stored configuration is recorded in the administrative audit log (#117): settings
and chat overrides, prompts, access policy and allowlist, statistics resets and chat override resets. The records come from
the services, not from the menu, so they match what the web UI records for the same change, and they carry the source
`telegram`. A write that leaves the stored value unchanged records nothing. The menu has no audit screen and its texts
are unchanged: the log is read in the web admin UI (`docs/specs/admin_audit_log.md`). Sticker catalog edits (import,
enable, disable, removal) are recorded too.

## 5. Close

`✕ Close` ends the session, deletes the menu message and any waiting input
prompt, and removes a chat-picker keyboard. The menu is then not re-created
after new messages. `/admin` opens a new one.

- Close works regardless of the button's sequence number, and on a menu whose
  session has expired it still deletes that message.
- If Telegram refuses the deletion (old messages), the message is replaced with
  "Menu closed." without buttons.
- Close must not be undone by a concurrent re-render or re-creation.

## 6. Out of scope

Telegram Widgets (#163) are not used by the menu: they have no text input and
tight size limits. Bot-level settings are tracked in #219.
