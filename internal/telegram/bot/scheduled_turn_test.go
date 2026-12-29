package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/tooluse"

	tg "github.com/mymmrac/telego"
)

const (
	// scheduledChatID is a forum supergroup and scheduledTopicID a topic of it.
	scheduledChatID  = int64(-1009001)
	scheduledTopicID = 77
	// scheduledAdminID is a bot admin (the bot's AdminIDs holds it) who created
	// the tasks under test; it must never reach the model or a tool.
	scheduledAdminID = int64(4242)
	// scheduledPrompt is the stored prompt: it must never reach a log or the
	// history.
	scheduledPrompt = "Tell the chat the SECRET-PROMPT-91 joke of the day."
)

var scheduledOccurrence = time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)

func scheduledTask() reminders.Reminder {
	return reminders.Reminder{
		ID:            "task_1",
		Scope:         state.ConversationScope{ChatID: scheduledChatID, TopicID: scheduledTopicID},
		Kind:          reminders.KindTask,
		CreatorUserID: scheduledAdminID,
		Title:         "Joke of the day",
		Text:          "Joke of the day",
		Prompt:        scheduledPrompt,
		State:         reminders.StateActive,
		CreatedAt:     time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		LastRunAt:     time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC),
	}
}

// scheduledTestBot is a bot for scheduled runs: tasks are enabled, the chat
// catalog names the forum and the creator, the tool runtime has the schedule
// tools registered, and the logs are captured.
type scheduledTestBot struct {
	*proactiveTestBot
	logs *synchronizedBuffer
}

func newScheduledTestBot(t *testing.T, configure func(*adminStoreStub)) *scheduledTestBot {
	t.Helper()

	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.ScheduledTasksEnabled = true
		s.chats = []adminconfig.ChatCatalogEntry{
			{ChatID: scheduledChatID, ChatType: tg.ChatTypeSupergroup, Title: "Team Forum"},
			{ChatID: scheduledAdminID, ChatType: tg.ChatTypePrivate, DisplayName: "Alice Admin"},
		}
		if configure != nil {
			configure(s)
		}
	})
	logs := &synchronizedBuffer{}
	p.bot.logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// The schedule service holds the task, created by an admin, so
	// list_chat_schedule can show who may manage it.
	service := reminders.NewService(&overdueReminderStore{reminder: scheduledTask()}, nil, []int64{scheduledAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.bot.tools = tooluse.New(p.llm, p.history, nil, nil, apiActionSender{api: p.apiBot}, service, p.bot.logger, tooluse.Config{
		BotIdentity: tooluse.BotIdentity{UserID: testBotID.ID, Name: testBotID.FirstName, Username: testBotID.Username},
	})

	return &scheduledTestBot{proactiveTestBot: p, logs: logs}
}

func (s *scheduledTestBot) run(t *testing.T, trigger reminders.RunTrigger) (reminders.Outcome, error) {
	t.Helper()

	return s.bot.RunScheduledTask(context.Background(), scheduledTask(), scheduledOccurrence, trigger)
}

func (s *scheduledTestBot) scope() state.ConversationScope {
	return state.ConversationScope{ChatID: scheduledChatID, TopicID: scheduledTopicID}
}

func (s *scheduledTestBot) historyTexts(t *testing.T) []string {
	t.Helper()

	var texts []string
	for _, message := range mustSnapshot(t, s.history.ConversationStore, s.scope()).Messages {
		texts = append(texts, message.Text)
	}

	return texts
}

// requestBodies decodes the captured Bot API requests of one method.
func (s *scheduledTestBot) requestBodies(t *testing.T, method string) []map[string]any {
	t.Helper()

	s.api.mu.Lock()
	defer s.api.mu.Unlock()

	var bodies []map[string]any
	for _, request := range s.api.requests {
		if request.Method != method {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(request.Body), &body); err != nil {
			t.Fatalf("decode %s: %v", method, err)
		}
		bodies = append(bodies, body)
	}

	return bodies
}

func (s *scheduledTestBot) generatedMessages() []llm.Message {
	s.llm.mu.Lock()
	defer s.llm.mu.Unlock()

	return slices.Clone(s.llm.lastMessages)
}

func pollCall() llm.ToolCall {
	return llm.ToolCall{ID: "poll", Name: "send_poll", Arguments: []byte(`{"question":"Which joke?","options":["One","Two"]}`)}
}

// Every output of a scheduled run lands in the task's forum topic and replies
// to nothing: the poll a tool sends and the final message alike. The final
// message starts with the task prefix and is recorded in the topic's history
// as the bot's message, while the prompt is recorded nowhere.
func TestScheduledRunPostsToTheTopicWithoutReplyAndRecordsOnlyTheBotMessage(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{
		toolCallResponse(pollCall()),
		{Message: llm.TextMessage(llm.RoleAssistant, "Here is the joke.")},
	}

	outcome, err := s.run(t, reminders.RunTriggerSchedule)
	if err != nil || outcome != reminders.OutcomeDelivered {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}

	polls := s.requestBodies(t, "sendPoll")
	if len(polls) != 1 || polls[0]["message_thread_id"] != float64(scheduledTopicID) {
		t.Fatalf("the poll must go to the topic: %+v", polls)
	}
	if _, replied := polls[0]["reply_parameters"]; replied {
		t.Fatalf("a poll of a scheduled run replies to nothing: %+v", polls[0])
	}

	rich := s.requestBodies(t, "sendRichMessage")
	if len(rich) != 1 {
		t.Fatalf("want one final message, got %d", len(rich))
	}
	if rich[0]["message_thread_id"] != float64(scheduledTopicID) || rich[0]["chat_id"] != float64(scheduledChatID) {
		t.Fatalf("the final message must go to the topic of the chat: %+v", rich[0])
	}
	if _, replied := rich[0]["reply_parameters"]; replied {
		t.Fatalf("a scheduled post replies to nothing: %+v", rich[0])
	}
	if got := s.lastDeliveredText(); got != "🕛 Here is the joke." {
		t.Fatalf("delivered text = %q", got)
	}

	// Recorded as a bot message of the topic's history, with the prefix; the
	// prompt is not a message anywhere.
	var botTexts []string
	for _, message := range mustSnapshot(t, s.history.ConversationStore, s.scope()).Messages {
		if message.IsMe {
			botTexts = append(botTexts, message.Text)
		}
		if strings.Contains(message.Text, "SECRET-PROMPT-91") {
			t.Fatalf("the prompt was recorded in history: %+v", message)
		}
	}
	if !slices.Contains(botTexts, "🕛 Here is the joke.") {
		t.Fatalf("the post must be recorded as a bot message, got %v", botTexts)
	}
	if other := mustSnapshot(t, s.history.ConversationStore, state.ConversationScope{ChatID: scheduledChatID}).Messages; len(other) != 0 {
		t.Fatalf("nothing may be recorded outside the task's topic: %+v", other)
	}
}

// A preview of a scheduled run is placed in the topic and replies to nothing:
// the run has no triggering message (TriggerMessageID 0).
func TestScheduledRunPreviewIsPlacedInTheTopicWithoutReply(t *testing.T) {
	s := newScheduledTestBot(t, func(st *adminStoreStub) { st.ShowReplyPreviews = true })
	wire := newPreviewServerState()
	s.bot.api = newPreviewTestBot(t, wire).api
	s.bot.previews = newPreviewTestManager(t, s.bot)

	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	defer release()
	s.llm.gate = gate

	type result struct {
		outcome reminders.Outcome
		err     error
	}
	done := make(chan result, 1)
	go func() {
		outcome, err := s.run(t, reminders.RunTriggerSchedule)
		done <- result{outcome, err}
	}()

	waitForCondition(t, 2*time.Second, "the preview", func() bool { return wire.callCount("sendMessage") == 1 })
	preview := wire.calls("sendMessage")[0]
	if preview["message_thread_id"] != float64(scheduledTopicID) || preview["chat_id"] != float64(scheduledChatID) {
		t.Fatalf("the preview must be placed in the topic: %+v", preview)
	}
	if _, replied := preview["reply_parameters"]; replied {
		t.Fatalf("the preview of a scheduled run replies to nothing: %+v", preview)
	}

	release()
	select {
	case got := <-done:
		if got.err != nil || got.outcome != reminders.OutcomeDelivered {
			t.Fatalf("outcome = %q, err = %v", got.outcome, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not finish")
	}

	finals := wire.calls("sendRichMessage")
	if len(finals) != 1 || finals[0]["message_thread_id"] != float64(scheduledTopicID) {
		t.Fatalf("the final message must go to the topic: %+v", finals)
	}
	if _, replied := finals[0]["reply_parameters"]; replied {
		t.Fatalf("the final message replies to nothing: %+v", finals[0])
	}
	if wire.callCount("deleteMessage") != 1 {
		t.Fatalf("the preview must be removed after delivery, deletes = %d", wire.callCount("deleteMessage"))
	}
}

// A model that chooses to say nothing ends the run silently: no message, no
// history entry, and the scheduler's outcome is silent.
func TestScheduledRunSayNothingIsSilent(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{toolCallResponse(llm.ToolCall{ID: "quiet", Name: "say_nothing", Arguments: []byte(`{}`)})}

	outcome, err := s.run(t, reminders.RunTriggerSchedule)
	if err != nil || outcome != reminders.OutcomeSilent {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	if got := s.deliveredCount(); got != 0 {
		t.Fatalf("a silent run must post nothing, delivered %d", got)
	}
	if texts := s.historyTexts(t); len(texts) != 0 {
		t.Fatalf("a silent run records nothing: %v", texts)
	}
}

// A tool that posts without text (a poll) still counts as a delivered run.
func TestScheduledRunWithOnlyAToolPostIsDelivered(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{
		toolCallResponse(pollCall()),
		toolCallResponse(llm.ToolCall{ID: "quiet", Name: "say_nothing", Arguments: []byte(`{}`)}),
	}

	outcome, err := s.run(t, reminders.RunTriggerSchedule)
	if err != nil || outcome != reminders.OutcomeDelivered {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	if s.api.callCount("sendPoll") != 1 || s.deliveredCount() != 0 {
		t.Fatalf("want one poll and no text, requests: %v", s.apiRequests())
	}
}

// The tool allowlist is the registry minus every schedule-changing tool; the
// read-only schedule list, poll, quiz, dice and say_nothing stay.
func TestScheduledRunToolsExcludeScheduleChangingTools(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	denied := s.bot.tools.ScheduleChangingToolNames()
	for _, name := range []string{"add_scheduled_task", "add_schedule_item", "update_schedule_item", "remove_schedule_item"} {
		if !slices.Contains(denied, name) {
			t.Fatalf("fixture: %s is not schedule-changing: %v", name, denied)
		}
	}

	allowed := s.bot.scheduledAllowedTools()
	for _, name := range denied {
		if slices.Contains(allowed, name) {
			t.Errorf("%s must not be allowed", name)
		}
	}
	if allowed == nil {
		t.Fatal("a nil allowlist would mean the full registry")
	}

	if _, err := s.run(t, reminders.RunTriggerSchedule); err != nil {
		t.Fatal(err)
	}
	s.llm.mu.Lock()
	advertised := slices.Clone(s.llm.lastTools)
	s.llm.mu.Unlock()

	for _, name := range denied {
		if slices.Contains(advertised, name) {
			t.Errorf("%s is advertised to a scheduled run (tasks are enabled in this chat): %v", name, advertised)
		}
	}
	for _, name := range []string{"list_chat_schedule", "send_poll", "send_quiz", "send_dice", "say_nothing"} {
		if !slices.Contains(advertised, name) {
			t.Errorf("%s must stay available: %v", name, advertised)
		}
	}
}

// The run has no requester: even for a task an admin created, a tool sees
// identity 0 and no authority (the creator may not manage it from the run).
func TestScheduledRunToolsSeeNoRequesterIdentity(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{
		toolCallResponse(llm.ToolCall{ID: "list", Name: "list_chat_schedule", Arguments: []byte(`{}`)}),
		toolCallResponse(llm.ToolCall{ID: "quiet", Name: "say_nothing", Arguments: []byte(`{}`)}),
	}

	if _, err := s.run(t, reminders.RunTriggerSchedule); err != nil {
		t.Fatal(err)
	}

	var listing string
	for _, message := range s.generatedMessages() {
		if message.Role == llm.RoleTool {
			for _, part := range message.Parts {
				listing += part.Text
			}
		}
	}
	if !strings.Contains(listing, `"can_manage":false`) || strings.Contains(listing, `"can_manage":true`) {
		t.Fatalf("a scheduled run must not be able to manage the admin's task; tool result: %s", listing)
	}
}

// The model is told who made the task by name, never by ID, and the prompt is
// framed as the task's instruction, not as a user message.
func TestScheduledRunFramesThePromptAndNamesTheCreator(t *testing.T) {
	for _, tc := range []struct {
		name        string
		trigger     reminders.RunTrigger
		wantRun     string
		withCatalog bool
	}{
		{"scheduled", reminders.RunTriggerSchedule, "Scheduled for 2026-12-14T08:00:00Z", true},
		{"manual", reminders.RunTriggerManual, "Started manually at 2026-12-14T08:00:00Z", true},
		{"creator unknown", reminders.RunTriggerSchedule, "Scheduled for 2026-12-14T08:00:00Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScheduledTestBot(t, func(st *adminStoreStub) {
				if !tc.withCatalog {
					st.chats = nil
				}
			})

			if _, err := s.run(t, tc.trigger); err != nil {
				t.Fatal(err)
			}

			s.llm.mu.Lock()
			final, hint, turnHint := s.llm.lastUser, s.llm.lastHint, s.llm.lastTurnHint
			s.llm.mu.Unlock()
			var block string
			for _, part := range final.Parts {
				block += part.Text
			}

			creator := "a chat member"
			if tc.withCatalog {
				creator = "Alice Admin"
			}
			for _, want := range []string{
				"Created by: " + creator + "\n",
				"Created at: 2026-12-01T09:00:00Z",
				tc.wantRun,
				"Previous run: 2026-12-13T08:00:00Z",
				"Instruction:\n" + scheduledPrompt,
			} {
				if !strings.Contains(block, want) {
					t.Errorf("instruction block lacks %q:\n%s", want, block)
				}
			}
			if strings.Contains(block+hint+turnHint, "4242") {
				t.Errorf("the creator's ID reached the model:\n%s\n%s\n%s", block, hint, turnHint)
			}
			if !strings.Contains(turnHint, "Trigger: scheduled.") || !strings.Contains(hint, `Chat type: "supergroup"`) {
				t.Errorf("hint = %s, turn hint = %s", hint, turnHint)
			}
			if title := `Chat title: "Team Forum"`; strings.Contains(hint, title) != tc.withCatalog {
				t.Errorf("chat title in hint, want present = %v: %s", tc.withCatalog, hint)
			}
		})
	}
}

// The requests of a scheduled run carry the scheduled origin in the LLM
// metrics, and its tool turn is recorded in the scheduled tool mode.
func TestScheduledRunIsAttributedToTheScheduledOriginAndToolMode(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{
		toolCallResponse(llm.ToolCall{ID: "time", Name: "get_current_time", Arguments: []byte(`{}`)}),
		{Message: llm.TextMessage(llm.RoleAssistant, "done")},
	}

	if _, err := s.run(t, reminders.RunTriggerSchedule); err != nil {
		t.Fatal(err)
	}

	s.llm.mu.Lock()
	origins := slices.Clone(s.llm.origins)
	s.llm.mu.Unlock()
	if len(origins) != 2 || origins[0] != llm.OriginScheduled || origins[1] != llm.OriginScheduled {
		t.Fatalf("origins = %v", origins)
	}

	var modes statistics.ToolModes
	for _, row := range s.bot.stats.ToolSnapshot(statistics.GlobalScope()).Tools {
		if row.Tool != nil && *row.Tool == "get_current_time" {
			modes = row.Modes
		}
	}
	if modes.Scheduled.Attempts != 1 || modes.Explicit.Attempts != 0 || modes.Proactive.Attempts != 0 {
		t.Fatalf("modes = %+v", modes)
	}
}

// The prompt never reaches a log, at any level, on the success path and on
// the failure paths; the error handed to the scheduler is content-free.
func TestScheduledRunNeverLogsThePromptOrCarriesItInTheError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		prepare     func(*scheduledTestBot)
		wantOutcome reminders.Outcome
	}{
		{"delivered", func(s *scheduledTestBot) {
			s.llm.responses = []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "ok")}}
		}, reminders.OutcomeDelivered},
		{"generation error", func(s *scheduledTestBot) {
			s.llm.err = errors.New("backend refused")
		}, reminders.OutcomeFailed},
		{"request build error", func(s *scheduledTestBot) {
			s.llm.buildErr = errors.New("template broke")
		}, reminders.OutcomeFailed},
		{"deadline", func(s *scheduledTestBot) {
			s.llm.err = context.DeadlineExceeded
		}, reminders.OutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScheduledTestBot(t, nil)
			tc.prepare(s)

			outcome, err := s.run(t, reminders.RunTriggerSchedule)
			if outcome != tc.wantOutcome {
				t.Fatalf("outcome = %q, err = %v", outcome, err)
			}
			if err != nil && strings.Contains(err.Error(), "SECRET-PROMPT") {
				t.Fatalf("the error carries prompt text: %v", err)
			}
			if strings.Contains(s.logs.String(), "SECRET-PROMPT") {
				t.Fatalf("the prompt was logged:\n%s", s.logs.String())
			}
			if tc.wantOutcome == reminders.OutcomeFailed {
				if err == nil || !errors.Is(err, errScheduledRunFailed) {
					t.Fatalf("a failed run needs a content-free error, got %v", err)
				}
				// A failed run tells the chat nothing itself: the scheduler
				// posts the notice, with no error text.
				if got := s.deliveredCount(); got != 0 {
					t.Fatalf("a failed run must post nothing, delivered %d", got)
				}
			}
		})
	}
}

// The timeout is the scheduled_task_timeout setting; 0 falls back to
// processing_timeout.
func TestScheduledRunTimeoutFollowsTheSetting(t *testing.T) {
	for _, tc := range []struct {
		name       string
		scheduled  time.Duration
		processing time.Duration
		want       time.Duration
	}{
		{"own timeout", 90 * time.Second, 30 * time.Second, 90 * time.Second},
		{"zero falls back to the processing timeout", 0, 45 * time.Second, 45 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newScheduledTestBot(t, func(st *adminStoreStub) {
				st.Runtime = runtimeWith(func(r *adminconfig.RuntimeSettings) {
					r.ScheduledTaskTimeout = tc.scheduled
					r.ProcessingTimeout = tc.processing
				})
			})

			started := time.Now()
			if _, err := s.run(t, reminders.RunTriggerSchedule); err != nil {
				t.Fatal(err)
			}

			s.llm.mu.Lock()
			deadline := s.llm.deadlines[0]
			s.llm.mu.Unlock()
			if got := deadline.Sub(started); got < tc.want-5*time.Second || got > tc.want+5*time.Second {
				t.Fatalf("the model call's deadline is %s ahead, want about %s", got, tc.want)
			}
		})
	}
}

// A run that hits its deadline fails with a timeout class and says nothing in
// the chat.
func TestScheduledRunTimeoutFailsSilentlyInTheChat(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.err = context.DeadlineExceeded

	outcome, err := s.run(t, reminders.RunTriggerSchedule)
	if outcome != reminders.OutcomeFailed || err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	if got := s.deliveredCount() + s.api.callCount("sendMessage"); got != 0 {
		t.Fatalf("a timed out run must post nothing, requests: %v", s.apiRequests())
	}
}

// With no chat model the run fails (the scheduler counts it) instead of
// posting a hint to the chat.
func TestScheduledRunWithoutChatModelFailsSilently(t *testing.T) {
	s := newScheduledTestBot(t, func(st *adminStoreStub) { st.ChatModel = "" })
	s.llm.buildErr = llm.ErrModelNotConfigured

	outcome, err := s.run(t, reminders.RunTriggerSchedule)
	if outcome != reminders.OutcomeFailed || !errors.Is(err, errScheduledRunFailed) {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	if got := s.apiRequests(); len(got) != 0 {
		t.Fatalf("nothing may be sent, requests: %v", got)
	}
}

// A run in flight counts with the running handlers in the shutdown report.
func TestScheduledRunCountsAsRunningWhileInFlight(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	defer release()
	s.llm.gate = gate

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.run(t, reminders.RunTriggerSchedule)
	}()

	waitForCondition(t, 2*time.Second, "the run to call the model", func() bool { return s.llm.buildCount() == 1 })
	if got := s.bot.runningHandlers.Load(); got != 1 {
		t.Fatalf("running = %d while a scheduled run is in flight", got)
	}

	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not finish")
	}
	if got := s.bot.runningHandlers.Load(); got != 0 {
		t.Fatalf("running = %d after the run", got)
	}
}

func TestScheduledOutcomeMapsTurnEffects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		effects turnEffects
		want    reminders.Outcome
		failed  bool
	}{
		{"text", turnEffects{TextConfirmed: true}, reminders.OutcomeDelivered, false},
		{"side effect only", turnEffects{OtherSideEffectsConfirmed: true}, reminders.OutcomeDelivered, false},
		{"reaction only is not a post", turnEffects{ReactionConfirmed: true}, reminders.OutcomeSilent, false},
		{"nothing", turnEffects{}, reminders.OutcomeSilent, false},
		{"timeout", turnEffects{Failure: turnFailureTimeout}, reminders.OutcomeFailed, true},
		{"generation", turnEffects{Failure: turnFailureGeneration, TextConfirmed: true}, reminders.OutcomeFailed, true},
		{"delivery", turnEffects{Failure: turnFailureDelivery}, reminders.OutcomeFailed, true},
		{"history", turnEffects{Failure: turnFailureHistory}, reminders.OutcomeFailed, true},
		{"cancelled", turnEffects{Failure: turnFailureCancelled}, reminders.OutcomeFailed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, err := scheduledOutcome(tc.effects)
			if outcome != tc.want || (err != nil) != tc.failed {
				t.Fatalf("outcome = %q, err = %v", outcome, err)
			}
		})
	}
}

// A schedule-changing tool is not advertised to a scheduled run, and calling
// it by name anyway is rejected at dispatch as unavailable: the task cannot
// schedule more work, and nothing was changed.
func TestScheduledRunRejectsAScheduleChangingToolCalledByName(t *testing.T) {
	for _, name := range []string{"add_scheduled_task", "add_schedule_item", "update_schedule_item", "remove_schedule_item"} {
		t.Run(name, func(t *testing.T) {
			s := newScheduledTestBot(t, nil)
			s.llm.responses = []llm.Response{
				toolCallResponse(llm.ToolCall{ID: "sneak", Name: name, Arguments: []byte(`{"reminder_id":"task_1"}`)}),
				toolCallResponse(llm.ToolCall{ID: "quiet", Name: "say_nothing", Arguments: []byte(`{}`)}),
			}

			if _, err := s.run(t, reminders.RunTriggerSchedule); err != nil {
				t.Fatal(err)
			}

			var results string
			for _, message := range s.generatedMessages() {
				if message.Role == llm.RoleTool {
					for _, part := range message.Parts {
						results += part.Text
					}
				}
			}
			if !strings.Contains(results, "tool_unavailable") {
				t.Fatalf("the call must be rejected as unavailable, tool results: %s", results)
			}
		})
	}
}

// A run whose context is cancelled (the shutdown) fails as cancelled, posts
// nothing, and is logged quietly: not at ERROR.
func TestScheduledRunCancelledContextFailsQuietlyWithNothingPosted(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.err = context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	outcome, err := s.bot.RunScheduledTask(ctx, scheduledTask(), scheduledOccurrence, reminders.RunTriggerSchedule)
	if outcome != reminders.OutcomeFailed || err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	if got := s.apiRequests(); len(got) != 0 {
		t.Fatalf("nothing may be sent, requests: %v", got)
	}
	if texts := s.historyTexts(t); len(texts) != 0 {
		t.Fatalf("nothing may be recorded: %v", texts)
	}
	logs := s.logs.String()
	if strings.Contains(logs, `"level":"ERROR"`) || !strings.Contains(logs, "unsolicited turn cancelled") {
		t.Fatalf("a cancelled run must be logged quietly, not at ERROR:\n%s", logs)
	}
}

// The task prefix goes on the first line, except in front of a block marker
// (heading, list, quote, code fence), where gluing it on would turn the block
// into plain text: there it is a line of its own.
func TestPrefixReplyKeepsBlockMarkdownIntact(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		want  string
	}{
		{"plain", "Here is the joke.", "🕛 Here is the joke."},
		{"emphasis", "**Bold** start", "🕛 **Bold** start"},
		{"number in prose", "2026 was a year", "🕛 2026 was a year"},
		{"dash in prose", "-5 degrees today", "🕛 -5 degrees today"},
		{"heading", "# News\nbody", "🕛\n\n# News\nbody"},
		{"bullet", "- one\n- two", "🕛\n\n- one\n- two"},
		{"star bullet", "* one", "🕛\n\n* one"},
		{"ordered", "1. one\n2. two", "🕛\n\n1. one\n2. two"},
		{"quote", "> wise words", "🕛\n\n> wise words"},
		{"fence", "```go\nx := 1\n```", "🕛\n\n```go\nx := 1\n```"},
		{"table", "| a | b |\n|---|---|", "🕛\n\n| a | b |\n|---|---|"},
		{"rule", "---\nafter", "🕛\n\n---\nafter"},
		{"indented code", "    code", "🕛\n\n    code"},
		{"block marker only on a later line", "Intro\n# News", "🕛 Intro\n# News"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := prefixReply(scheduledReplyPrefix, tc.reply); got != tc.want {
				t.Fatalf("prefixReply(%q) = %q, want %q", tc.reply, got, tc.want)
			}
		})
	}
	if got := prefixReply("", "# News"); got != "# News" {
		t.Fatalf("no prefix leaves the text alone, got %q", got)
	}
}

// End to end: a reply that opens with a heading is delivered and recorded with
// the prefix on its own line.
func TestScheduledRunDeliversABlockReplyWithThePrefixOnItsOwnLine(t *testing.T) {
	s := newScheduledTestBot(t, nil)
	s.llm.responses = []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "# Morning news\n- one")}}

	if outcome, err := s.run(t, reminders.RunTriggerSchedule); err != nil || outcome != reminders.OutcomeDelivered {
		t.Fatalf("outcome = %q, err = %v", outcome, err)
	}
	const want = "🕛\n\n# Morning news\n- one"
	if got := s.lastDeliveredText(); got != want {
		t.Fatalf("delivered text = %q, want %q", got, want)
	}
	if texts := s.historyTexts(t); !slices.Contains(texts, want) {
		t.Fatalf("history must record what was delivered, got %q", texts)
	}
}
