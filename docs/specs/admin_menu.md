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
  [🧠 Interactivity ›]   [💬 Replies & summaries ›]
  [🛠 Tools ›]           [📝 Prompts ›]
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
| 🧠 Interactivity | interactivity mode, interaction profile, System One decision model | same |
| 💬 Replies & summaries | auto summary, show reply previews, preview mode | auto summary, preview mode |
| 🛠 Tools | keep tool history, web search, image generation | same |
| 📝 Prompts | chat, summarize, image recognition, decision instructions | same |

Hiding rules are render-time only; stored values are never changed:

- image recognition model: hidden when the active recognizer takes no model;
- image generation (setting and model): hidden without a generation backend;
- web search: hidden without a search backend;
- chat preview mode and chat keep tool history: hidden while reply previews are
  globally off.

The System One decision model appears in both Models and Interactivity and
opens the same editor.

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
- The reset button names the default: the environment route model, `none`
  (image generation) or `unconfigured` (System One).
- Choosing an interactive profile as the global default asks for confirmation
  and shows how many chats inherit it.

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

## 4. Close

`✕ Close` ends the session, deletes the menu message and any waiting input
prompt, and removes a chat-picker keyboard. The menu is then not re-created
after new messages. `/admin` opens a new one.

- Close works regardless of the button's sequence number, and on a menu whose
  session has expired it still deletes that message.
- If Telegram refuses the deletion (old messages), the message is replaced with
  "Menu closed." without buttons.
- Close must not be undone by a concurrent re-render or re-creation.

## 5. Out of scope

Telegram Widgets (#163) are not used by the menu: they have no text input and
tight size limits. Bot-level settings are tracked in #219.
