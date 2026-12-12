# Named custom interaction profiles (#163)

## 1. Scope

Besides the five immutable built-in profiles (`interactive_participation.md`), an administrator can keep any number of
**named custom profiles** and tune reaction and reply behavior without editing prompts or source code. A custom profile is
the same validated coefficient set as a built-in one (enabled actions, thresholds, weights, intrusion penalty, suitability
minimums, intrusion veto); the policy evaluator is unchanged and there is no new inference backend.

The first design was a single "Custom" profile edited in a Telegram Widget (with an inline-keyboard fallback). It is
withdrawn: custom profiles are named, any number, and edited **in the web admin**. The Telegram menu only *assigns* them.
The calibration tester (a preview against the model) is a separate issue (#245).

## 2. Storage and identity

Custom profiles are durable, operator-managed configuration, like prompt templates: SQLite table `interaction_profiles`
(schema v23), written only through `adminconfig.Service` under the settings write lock. They hold no chat data.

- ID: `custom:` and eight lowercase hex digits from `crypto/rand`, assigned at creation and not reused by the editor (a backup import can bring back an ID that was deleted since, together with its settings). The settings
  refer to a profile by this ID in the columns that already hold a built-in profile (`global_settings.default_interaction_profile`,
  `chat_settings.interaction_profile`); inheritance, override and clear work as for built-ins.
- Name: 1 to 40 characters, trimmed, no control characters, unique case-insensitively among custom profiles, and not
  equal (case-insensitively) to a built-in profile's display name or ID.
- Coefficients: finite, within [0,1], relevance and contribution weight summing to 1, reaction threshold not above the
  reply threshold while reactions are allowed (the rules of `interactivity.ValidateProfile`; a test keeps them in step).
  The editor shows the relevance weight only and derives the contribution weight as 1 minus it; both are stored.
- Revision: 1 at creation, +1 per committed update. `UpdateProfile(profile, expectedRevision)` refuses a stale revision
  (`ErrProfileStale`); a save that changes nothing writes nothing.
- A profile with both actions off is **inert**: the engine treats it as disabled, and it counts as non-interactive
  everywhere, privacy-mode warnings included. It is a legal state, not an error.

## 3. Operations

All writes are `adminconfig.Service` methods that run under the same lock as settings writes, so a reference cannot
appear between an existence check and a delete.

- **Create** copies a built-in or custom profile under a new name (built-ins are never mutated).
- **Update** saves name, action flags and coefficients with the expected revision.
- **Delete** is refused while the global default or any chat override uses the profile (`ErrProfileReferenced` lists
  "global default" and/or the chats); the editor shows the same list.
- **Assigning** a custom ID (global default or chat override) checks under the lock that the profile exists
  (`ErrProfileNotFound` otherwise); the web forms report it per field.
- After every committed change the decision engine's catalog (`interactivity.Catalog`) reloads **inside the lock** through
  the `OnProfilesChanged` hook; a failed reload is retried once, logged and reported, and never undoes the change.
- At runtime an unknown profile ID resolves to Ignore through the engine's existing unknown-profile branch; no proactive
  decision is made with a profile the catalog cannot resolve.
- Audit (`admin_audit_log.md`): `profile.create`, `profile.update`, `profile.delete`, each with a compact
  `name; react on, reply off; thresholds 0.35/0.45` summary of the new and/or old state. A backup import is one
  `backup.import` event.

## 4. Web admin

`/global/profiles` (Settings ▸ Profiles, `web_admin.md` §8 "Profiles"): the list of built-in and custom profiles, a copy
form per row, and for each profile where it is used; `/global/profiles/{id}` is the editor (numeric inputs and a band bar
showing the Ignore, React and Reply score regions) of a custom profile or a read-only view of a built-in one;
`/global/profiles/{id}/delete` confirms a deletion. The settings forms offer custom profiles next to the built-ins. The
editor works without JavaScript; the script adds draggable threshold handles to the band bar and keeps the derived
contribution weight in step, and the number inputs stay the source of truth.

## 5. Telegram menu

The profile picker of the global and per-chat editor lists the built-in profiles, then the custom profiles by name (at
most 24 buttons; the editor says how many more the web admin holds). The callback carries a **short index into the picker's
snapshot**, never the `custom:` ID: the press re-resolves the index to an ID and checks it against the current catalog.
A profile deleted since the picker was drawn (or deleted between the check and the write) answers "This profile no longer
exists" and redraws the picker. The existing confirmation for an interactive global default applies unchanged; a profile
made inert between the confirmation and "Yes" is applied (an inert default is harmless). The statistics profile filter of
the Telegram menu cycles through the built-in profiles only; the JSON exports and reports label custom profiles from the
catalog. There is no Telegram editor for coefficients.

## 6. Statistics

The interaction dataset is keyed by profile ID, so custom IDs flow through unchanged under the profile cap:
statistics track up to **8 profiles individually** (`MaxTrackedProfiles`), built-ins included, and the counts of any
later profile go to the explicit overflow bucket. A slot is held until the interaction statistics are reset, also by a
profile that was deleted meanwhile; a reset frees them all. With several custom profiles in use an administrator can
therefore see "overflow" counts: reset the statistics to start a fresh observation period. The
web views label profiles from the catalog; a custom profile the catalog no longer knows reads "Deleted profile (<8 hex>)"
on the statistics pages (the settings screens read "Deleted profile"). Statistics outlive profiles on purpose: the query
parser accepts any ID of the custom shape without an existence check, so a deleted profile's history stays selectable.
The Scores view marks a profile's *current* thresholds (historical thresholds are not reconstructible).

## 7. Backup

The settings backup carries every custom profile (ID, name, actions, coefficients; no revision or author) in
`custom_profiles` (schema 1; `web_admin.md` "Backup"). An import must contain every custom profile that the global
default and the chat overrides in the file refer to, validates the profiles like the editor does, replaces the profile
table **first** inside the replace transaction, and reloads the engine's catalog before the settings hooks fire. A file
made before custom profiles existed has an empty list and still imports (the profile set becomes empty).

## 8. Acceptance tests

- Create, update (stale revision, no-op save), delete (refused while referenced, with the list), name rules and
  coefficient validation; assignment of a missing profile refused; catalog reload after each write and after an import.
- Inert profile in the privacy-mode warning and in the global-default confirmation; unknown ID decides Ignore.
- Telegram picker: order, index callbacks within the callback limit, stale pick, stale confirmation, inert-after-confirm.
- Web editor: copy, save, validation messages keep the input, stale save shows the current values, built-ins read-only.
- Statistics: custom and deleted profiles in the scope bar, compare rows and score titles; overflow past the cap.
- Backup: round trip with profiles assigned globally and to a chat, a missing referenced profile refused, an empty-list
  (pre-profiles) file imports, profile adds/changes/removals in the review, failure rolls the profiles back, one audit
  event with the profile count.
