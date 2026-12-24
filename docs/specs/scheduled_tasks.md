# Scheduled tasks (#175)

Status: implemented. A scheduled task is the second kind of scheduled item next to the reminder. A reminder sends static
text when it is due; a task stores a prompt written by the model and, when it is due, starts a full model turn in the
chat and topic where it was created, with the retained history, the current persona and the usual tools, as if someone
had just asked the bot. Typical uses: a morning news digest, a daily chat summary, "anything new on X?" that stays
silent when there is nothing, a weekly poll or quiz, a countdown.

Tasks are off by default (`scheduled_tasks_enabled`) and are managed through the model (`add_scheduled_task`,
`list_chat_schedule`, `remove_schedule_item`) and, for administrators, through the web schedule page
(`web_admin.md`, "Schedule").

## 1. Data model and persistence

- Same table (`reminders`), ID space (`rem_…`) and scheduler as reminders; a `kind` column (`reminder` or `task`)
  separates them, and every row that existed before is a reminder. Schema v24 only adds columns (see
  `UPGRADE.md`): `kind`, `title`, `prompt`, `last_run_at`, `consecutive_failures`, `paused_by_failures`, the five
  counters and `last_outcome`/`last_outcome_at`, plus the four runtime settings (section 7).
- **The title lives in the legacy `text` column; the prompt has its own `prompt` column.** A task row always has
  `is_active = 0`, whatever its state, so a binary without task support (which loads `WHERE is_active = 1`) never loads a
  task and never posts its prompt as a message.
- States: `active`, `paused`, `done` (removed or completed) and `failed` (a one-shot whose run failed, kept so it can be
  retried, listed and removed). Loaders read the `state` column, so a paused or failed task survives a restart. `schedulable`
  (the single predicate of the scheduler) is "active and not in flight".
- **Persistence decision.** The stored task prompt is durable, model-written text, persisted like the text of a
  reminder: it is operator-visible data (the web schedule page shows it in full on the detail page and never in the
  list of a private chat), it is not chat history, and it is part of the persistent scheduled-item tables, not of the
  ephemeral conversational state. It is not part of the configuration backup. Conversation history, summaries and
  image descriptions stay volatile exactly as before: a run reads the retained in-memory history and writes only the
  bot's own message into it. The prompt is never recorded in history, never logged at normal log levels and never sent to
  Sentry; logs carry `task_id`, `chat_id`, `topic_id` and the outcome. Counters and outcomes hold no text.

## 2. Creating tasks

`add_scheduled_task(title, prompt, schedule_type, …)` takes the schedule fields of `add_schedule_item`. The title is at
most 80 characters (whitespace runs collapse to one space; control and Unicode format characters are dropped; a title
that is empty afterwards is refused), the prompt at most 4000. The tool is explicit-request-only and side-effecting, is
not offered on proactive turns, and is neither advertised nor callable in a chat with tasks disabled (its `Resolve`
hook runs before advertisement and again before dispatch). The description tells the model that the run has no access
to the current conversation and the prompt must be a complete, self-contained instruction.

- The requester needs a personal identity (anonymous and channel senders cannot own a task). The creator or a bot admin
  can remove it (`CanManage`, as for reminders). Both kinds are bound to the chat and the topic.
- `scheduled_tasks_max_per_chat` caps the tasks of a chat. **Active and paused tasks count; failed and finished ones do
  not.** Pausing therefore cannot bypass the cap, and lowering the cap never removes a task. A rejection is a safe
  validation hint to the model.
- `update_schedule_item` can change a task's schedule (its state is kept), not its title or prompt: to change those,
  remove the task and create a new one. A paused task can still be updated and removed. **A new schedule on a failed
  one-shot brings it back:** the task becomes `active` again (its `is_active` mirror stays 0, as for every task), due at
  the new time, and runs then like any one-shot. Its counters are statistics and stay, and its failure streak ends
  with its next successful run. A task that is in flight (see removal mid-run) cannot be updated.

## 3. Scheduling and dispatch

The scheduler dispatches by kind. Reminders are unchanged. A due task goes through the gates below, its occurrence is
advanced, and the run starts in its own goroutine, so a slow task never delays a reminder due at the same time. A
per-task in-flight guard lets one run of a task at a time.

- **Occurrences.** The schedule types and the missed-occurrence rule are the reminders' own: after downtime only the
  latest missed occurrence runs (no catch-up storm). A one-shot task always runs, however late. **The occurrence is
  consumed at dispatch**: each occurrence is started at most once, and a one-shot task becomes `done` when it is
  dispatched (it is reopened if its run fails, see section 5).
- **Gates, in order.** No runner attached yet or conversation history paused: the dispatch is **deferred** (re-checked
  after 30 seconds), the occurrence is neither advanced nor counted (nothing answers from partial history, and a
  history outage is not the task's failure). The access policy denies the chat: the occurrence is skipped and counted
  (`skipped_access`), a one-shot is consumed as a reminder would be. Tasks disabled for the chat: a recurring task skips
  the occurrence (counted once as `skipped_disabled`) and continues; **a one-shot is kept pending** and re-checked every
  15 minutes (counted once per occurrence), so disabling tasks never loses it.
- **Shutdown.** Runs are part of the shutdown accounting (`countRunningHandlers`): shutdown waits for in-flight runs
  (bounded by the drain window). The runner's context ends with the scheduler. A run interrupted by shutdown records no
  outcome and no failure. **An interrupted one-shot is reopened and runs again after the restart; in rare cases this
  can repeat a post that was already sent. An interrupted recurring occurrence is lost** (the next one runs on
  schedule).
- **Removal mid-run.** Removing a task while it runs does not cancel the run: the current run finishes (and may still
  post once) and the task does not run again. A one-shot is already `done` while its run is in flight (the occurrence
  is consumed at dispatch), and removing it then still succeeds, for its creator through `remove_schedule_item` and
  for an administrator on the web page: the scheduler remembers the removal in memory, under the write lock, and the
  run's settling honours it, so a failed or interrupted run does **not** reopen the task and a failure posts no notice
  with a Retry button. A manual run (`RunNow`) of a task that is in flight answers "already running" for a one-shot
  too.
- **A hard crash loses a one-shot.** A one-shot is `done` from the moment it is dispatched, so a crash (the process
  killed, not a clean shutdown, which reopens an interrupted one-shot) in the middle of its run loses the task: it
  neither runs again nor shows up as failed.
- **Run backstop.** A run whose runner ignores its own timeout is ended after the largest
  `scheduled_task_timeout` (30 minutes) plus a 5-minute margin, so shutdown cannot wait for it forever.

## 4. The run

`Bot.RunScheduledTask` runs the prompt through the shared conversation turn pipeline with a message-free target (chat
and topic from the task, no triggering message, replies to nothing).

- **Configuration** is resolved when the run fires (current model, persona, previews, tools settings, fetch policy,
  language). The run is bounded by `scheduled_task_timeout` (0 = `processing_timeout`).
- **Prompt framing.** The model gets a scheduled-task instruction block (the creator's name, when the task was created,
  the occurrence time, the previous run time, and whether the run is manual), not a user message. The history is the
  chat's retained history of the task's topic scope.
- **Tools.** An explicit allowlist: the full registry minus every tool that creates, changes or removes scheduled
  items (a task cannot schedule more work). Poll, quiz and dice stay allowed; web search and image generation follow the
  chat's settings as on any turn. **The requester identity is 0**, not the creator: a task an admin created never runs
  with admin authority. Errors are silent (the scheduler tells the chat about a failure, section 5).
- **Output.** The final text is posted to the task's chat and topic as an ordinary message that starts with `🕛 `,
  not as a reply, and is recorded in the retained history as a bot message (`outgoing_message_history.md`). The prompt
  is not recorded. Tool sends (polls, charts, stickers), previews and sticker cooldowns work as on a normal turn,
  placed in the task's topic. `say_nothing` ends the run without a message.
- **Outcome.** `delivered` when text was posted or a side effect was applied (a poll, a sticker), `silent` when the
  model chose to say nothing, `failed` on an error, a timeout or a failure to deliver. **A history failure in the middle
  of a run counts as `failed`** (it fails closed and posts nothing; deferring a half-done run could repeat side effects).
- **Metrics.** LLM requests carry the origin `scheduled` (`llm_request_metrics.md`) and tool statistics the mode
  `scheduled` (`tool_statistics.md`). Interaction (System One) statistics are not touched: no decision is made.

## 5. Failures, retry and auto-pause

A failed run (whoever started it: the schedule, a Retry or an admin's run-now) is recorded (`failed`, counters,
`consecutive_failures`) and reported to the chat by the scheduler's failure notifier: `🕛 Scheduled task "<title>"
failed.` plus `Next run: <time in the task's zone>.` for a recurring task, or that the task is paused. The notice never
carries error text and is posted to the task's chat and topic with an inline **Retry** button (`sched:retry:<id>:<stamp>`).
The notice is a status message, not conversation: it is not recorded in history.

- **Retry** runs the task once, outside the schedule (`RetryFailed`, otherwise the same as `RunNow`): the next due time
  is unchanged, the same in-flight guard applies. The stamp is checked again together with the claim of the run, so of two
  presses of one button only one runs; the other gets the busy or the stale toast. A refused claim does not use up the
  button. If storing a run's outcome fails, the old failure stays the last outcome, so its button can start the task
  again. Everyone sees the button, but the handler first applies the chat access policy (a chat the bot may not work
  in gets an empty answer and nothing else, as the bot stays silent there; callbacks pass the message access gate), then
  checks that the press comes from the task's own chat, that the task is still failed for **that** failure (the stamp
  `<unix seconds>.<failed count>`: the store keeps seconds, so the counter keeps two failures of one second apart; a
  replayed or older button is stale) and that the user is the creator or an admin (`CanManage`; anyone else gets the
  toast "Only the task's creator or an admin can retry it."). The button is removed before the run starts. A refusal that
  may pass (history paused, tasks disabled, the bot stopping) puts it back, also when the refusal arrives after the
  two-second window in which the press is answered. Every toast is free of error text.
- **A failed retry posts a new notice** with a fresh button, through the same notifier.
- **A failed one-shot** is stored as `failed` (not counted toward the cap, listed as failed, removable); its notice has
  no "Next run". A successful retry completes it.
- **Auto-pause.** After `scheduled_tasks_pause_after_failures` consecutive failures (0 = never) the task is paused
  and marked `paused_by_failures`; the notice says so. A successful run of such a task (a retry or run-now) resumes it,
  its next run the first occurrence in the future. An admin's own pause is never undone by a run, and an admin can pause
  an auto-paused task from the web page, which takes the pause over (clears the marker).
- **Counters** per item, for both kinds: `delivered`, `silent`, `failed`, `skipped_access`, `skipped_disabled`, plus
  `last_run_at`, `last_outcome`, `last_outcome_at` and `consecutive_failures`. `list_chat_schedule` and the web schedule
  page show them. They are not aggregated into other statistics.

## 6. Administration and audit

- The web schedule page lists both kinds (kind filter, a failed status, "Paused after failures"), shows the title in the
  list (masked for private chats) and the full prompt on the detail page, and offers **Run now** (`RunNow` with the
  signed-in administrator; GET confirmation, POST with `confirm=1`). The page says only that the run started or why it
  was refused; it never shows a failure text (the chat gets the notice). Pause, resume and remove work as for reminders;
  a failed task has no pause or resume, only run-now (retry) and remove.
- **Audit.** A bot administrator's run-now and Retry press record `schedule.run` (scope chat, target the item ID, no
  text) through the reminders service's audit recorder, with the actor and the interface (`web` for the page,
  `telegram` for the button). **A creator's Retry is not audited**: the creator pressing Retry on their own task is the
  owner acting on it, like removing it through the model, which is not audited either;
  pause, resume and remove record `schedule.pause`, `schedule.resume` and `schedule.remove` (`admin_audit_log.md`).
  Refused runs record nothing; runs started by the schedule are not administrative actions and record nothing.

## 7. Settings

Runtime settings in SQLite, managed from both UIs (`runtime_settings.md`, "Tools > Scheduled tasks"):
`scheduled_tasks_enabled` (global default off, per-chat override), `scheduled_tasks_max_per_chat` (default 5),
`scheduled_tasks_pause_after_failures` (default 3, 0 never) and `scheduled_task_timeout` (default 0 = the processing
timeout). They are resolved when a run starts or an outcome is recorded. Turning tasks off hides the creation tool;
existing tasks are kept and skipped (section 3).

## 8. Known limitations

- A task remembers nothing between runs except the chat history and `last_run_at`. A daily summary sees only the
  retained **in-memory** history, which is bounded and lost on restart.
- The shortest schedule is daily (the schedule types are the reminders').
- **Fetch policy.** With the default `known_only` URL fetch policy the model may open only a URL from a source it did not
  write. **A URL that occurs only in the task prompt is not such a source**, so a task cannot fetch it by name; it
  works with a URL the model finds by web search or in a feed (`find_feeds`/`read_feed`), or with a chat member's link
  in the history. This is deliberate (the prompt is model-written text) and a limitation for "fetch this exact page
  every morning": use the `unrestricted` fetch policy, or have the model search for the page.
- Unreleased intermediate builds at schema v21 to v23 (not 0.35.0) read items by `state`, not `is_active`, so on a
  database that has tasks they would post a task's title as a reminder, never its prompt. A development database already
  migrated to v24 before the `paused_by_failures` column was added must be recreated (v24 was edited in place while
  unreleased). See `UPGRADE.md`.
- Tool statistics keep payload version 1 with the scheduled mode appended; an older build quarantines the tool dataset
  after scheduled runs were recorded (`UPGRADE.md`, downgrade).
