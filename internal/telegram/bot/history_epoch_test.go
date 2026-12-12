package bot

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/tooluse"
)

// epochHistory records the epoch pin each ingress append and each ReadTail
// sees, and can play a backend that restarted: the selected reads fail the
// caller's pin and return the error. As with the remote client, every read and
// the summary commit answer a failed pin with its error.
type epochHistory struct {
	state.ConversationStore
	failOverview bool
	failSearch   bool

	mu         sync.Mutex
	appendPins map[int]*state.EpochPin
	tailPins   []*state.EpochPin
}

func newEpochHistory(store state.ConversationStore) *epochHistory {
	return &epochHistory{ConversationStore: store, appendPins: map[int]*state.EpochPin{}}
}

func (s *epochHistory) AppendMessage(ctx context.Context, scope state.ConversationScope, msg state.Message) (state.AppendResult, error) {
	s.mu.Lock()
	if _, seen := s.appendPins[msg.MessageID]; !seen {
		s.appendPins[msg.MessageID] = state.EpochPinFrom(ctx)
	}
	s.mu.Unlock()

	return s.ConversationStore.AppendMessage(ctx, scope, msg)
}

func (s *epochHistory) ReadTail(ctx context.Context, scope state.ConversationScope, q state.TailQuery) (state.Tail, error) {
	s.mu.Lock()
	s.tailPins = append(s.tailPins, state.EpochPinFrom(ctx))
	s.mu.Unlock()

	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return state.Tail{}, err
	}

	return s.ConversationStore.ReadTail(ctx, scope, q)
}

func (s *epochHistory) Overview(ctx context.Context, scope state.ConversationScope) (state.Overview, error) {
	if s.failOverview {
		state.EpochPinFrom(ctx).Fail(state.ErrEpochChanged)
	}
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return state.Overview{}, err
	}

	return s.ConversationStore.Overview(ctx, scope)
}

func (s *epochHistory) Search(ctx context.Context, scope state.ConversationScope, query state.HistorySearchQuery) (state.SearchResult, error) {
	if s.failSearch {
		state.EpochPinFrom(ctx).Fail(state.ErrEpochChanged)
	}
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return state.SearchResult{}, err
	}

	return s.ConversationStore.Search(ctx, scope, query)
}

func (s *epochHistory) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return state.Range{}, err
	}

	return s.ConversationStore.ReadRange(ctx, scope, afterSeq, limit)
}

func (s *epochHistory) GetMessages(ctx context.Context, scope state.ConversationScope, ids []int) ([]state.Message, error) {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return nil, err
	}

	return s.ConversationStore.GetMessages(ctx, scope, ids)
}

func (s *epochHistory) GetMessageWindow(ctx context.Context, scope state.ConversationScope, messageID, before, after int) (state.Window, error) {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return state.Window{}, err
	}

	return s.ConversationStore.GetMessageWindow(ctx, scope, messageID, before, after)
}

func (s *epochHistory) ListReplies(ctx context.Context, scope state.ConversationScope, parentID int, excludeIDs []int, limit int) ([]state.Message, bool, error) {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return nil, false, err
	}

	return s.ConversationStore.ListReplies(ctx, scope, parentID, excludeIDs, limit)
}

func (s *epochHistory) ScanBackward(ctx context.Context, scope state.ConversationScope, f state.ScanFilter, beforeSeq int64, limit int) (state.ScanPage, error) {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return state.ScanPage{}, err
	}

	return s.ConversationStore.ScanBackward(ctx, scope, f, beforeSeq, limit)
}

func (s *epochHistory) SearchURLs(ctx context.Context, scope state.ConversationScope) ([]string, error) {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return nil, err
	}

	return s.ConversationStore.SearchURLs(ctx, scope)
}

func (s *epochHistory) SetEarlierSummary(ctx context.Context, scope state.ConversationScope, commit state.SummaryCommit) error {
	if err := state.EpochPinFrom(ctx).Err(); err != nil {
		return err
	}

	return s.ConversationStore.SetEarlierSummary(ctx, scope, commit)
}

func (s *epochHistory) appendPin(messageID int) *state.EpochPin {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.appendPins[messageID]
}

func (s *epochHistory) tailPinList() []*state.EpochPin {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]*state.EpochPin(nil), s.tailPins...)
}

// pinBreakingLLM fails the turn's epoch pin while a generation is in flight:
// the history backend restarts under the model call.
type pinBreakingLLM struct {
	*turnStubLLM
}

func (m pinBreakingLLM) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	state.EpochPinFrom(ctx).Fail(state.ErrEpochChanged)

	return m.turnStubLLM.Generate(ctx, req)
}

// useToolRuntime rebuilds the tool runtime over model and store.
func (p *proactiveTestBot) useToolRuntime(model interface {
	BuildChatToolRequest(context.Context, llm.PromptScope, llm.ChatReplyContext, string, []llm.ToolDefinition, string, []llm.Message, bool) (llm.Request, error)
	Generate(context.Context, llm.Request) (llm.Response, error)
}, store state.ConversationStore,
) {
	p.bot.tools = tooluse.New(model, store, nil, nil, apiActionSender{api: p.apiBot}, nil,
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
		tooluse.Config{BotIdentity: tooluse.BotIdentity{UserID: testBotID.ID, Name: testBotID.FirstName, Username: testBotID.Username}},
	)
}

func searchHistoryCall() llm.Response {
	return llm.Response{Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
		{ID: "search", Name: "search_history", Arguments: json.RawMessage(`{"keywords":["x"]}`)},
	}}}
}

func interactiveConfig(s *adminStoreStub) {
	s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
	s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
	s.SystemOneModel = "decision-model"
}

// A history backend that restarts during the tool loop drops the turn as
// unreadable history does: the preview is removed, nothing is sent, and the
// tool loop still counts in the tool statistics.
func TestTurnWithRestartedHistoryInToolLoopIsDropped(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	wire := newPreviewServerState()
	p.bot.api = newPreviewTestBot(t, wire).api
	p.bot.previews = newPreviewTestManager(t, p.bot)

	history := newEpochHistory(p.history)
	history.failSearch = true
	gate := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	p.llm.gate = gate
	p.llm.responses = []llm.Response{searchHistoryCall(), {Message: llm.TextMessage(llm.RoleAssistant, "answer from another history")}}
	p.useToolRuntime(p.llm, history)

	msg := *pipelineGroupUpdate(21, "question").Message
	done := make(chan turnEffects, 1)
	go func() {
		done <- p.bot.runConversationTurn(context.Background(), msg, state.Message{Text: msg.Text}, adminconfig.ResolvedChatConfig{PreviewMode: adminconfig.PreviewModeTools, Runtime: adminconfig.DefaultRuntimeSettings()}, turnOptions{trigger: llmcontext.TriggerMention, withPreview: true, typingFallback: true})
	}()
	waitForCondition(t, 2*time.Second, "preview", func() bool { return wire.callCount("sendMessage") == 1 })
	close(gate)

	var effects turnEffects
	select {
	case effects = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish")
	}

	if effects.Failure != turnFailureHistory {
		t.Fatalf("failure = %v, want turnFailureHistory", effects.Failure)
	}
	if got := wire.callCount("sendMessage"); got != 1 {
		t.Fatalf("sendMessage calls = %d, want only the preview", got)
	}
	if wire.callCount("deleteMessage") != 1 {
		t.Fatalf("preview was not removed: deletes=%d", wire.callCount("deleteMessage"))
	}
	if wire.callCount("sendRichMessage") != 0 {
		t.Fatalf("unexpected rich sends: %v", wire.requests)
	}
	if p.llm.buildCount() != 1 {
		t.Fatalf("builds = %d, want no generation after the restart", p.llm.buildCount())
	}
	if turns := totalToolTurns(p.bot.stats.ToolSnapshot(statistics.GlobalScope())); turns != 1 {
		t.Fatalf("tool turns = %d, want the tool loop recorded once", turns)
	}
}

// Side effects applied before the restart are real: the dropped turn still
// reports them.
func TestTurnWithRestartedHistoryKeepsAppliedSideEffects(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	history := newEpochHistory(p.history)
	history.failSearch = true
	msg := *pipelineGroupUpdate(21, "question").Message
	user := state.Message{MessageID: msg.MessageID, ChatID: msg.Chat.ID, FromID: 21, Text: msg.Text}
	mustAppend(t, p.history, scopeFromMessage(msg), user)
	calls := searchHistoryCall()
	calls.Message.ToolCalls = append([]llm.ToolCall{
		{ID: "reaction", Name: "set_reaction", Arguments: json.RawMessage(`{"emoji":"🎉"}`)},
	}, calls.Message.ToolCalls...)
	p.llm.responses = []llm.Response{calls}
	p.useToolRuntime(p.llm, history)

	effects := p.bot.runConversationTurn(context.Background(), msg, user, adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, turnOptions{trigger: llmcontext.TriggerMention, errorPolicy: explicitErrors, typingFallback: true})

	if want := (turnEffects{ReactionConfirmed: true, Failure: turnFailureHistory}); effects != want {
		t.Fatalf("effects = %+v, want %+v", effects, want)
	}
	if p.api.callCount("setMessageReaction") != 1 || p.deliveredCount() != 0 {
		t.Fatalf("want the reaction and nothing sent: %v", p.apiRequests())
	}
}

// The restart wins over a generation error, on the explicit and the proactive
// path alike: nothing is sent, and the generation error stays in the log.
func TestTurnWithRestartedHistoryAndGenerationErrorSendsNoNotice(t *testing.T) {
	t.Parallel()

	for name, opts := range map[string]turnOptions{
		"explicit":  {trigger: llmcontext.TriggerMention, errorPolicy: explicitErrors, typingFallback: true},
		"proactive": {trigger: llmcontext.TriggerProactive, errorPolicy: silentErrors, withPreview: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newProactiveTestBot(t, nil)
			logs := &safeBuffer{}
			p.bot.logger = slog.New(slog.NewTextHandler(logs, nil))
			p.llm.err = errors.New("backend down")
			p.useToolRuntime(pinBreakingLLM{p.llm}, p.history)

			msg := *pipelineGroupUpdate(21, "question").Message
			effects := p.bot.runConversationTurn(context.Background(), msg, state.Message{Text: msg.Text}, adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, opts)

			if effects.Failure != turnFailureHistory {
				t.Fatalf("failure = %v, want turnFailureHistory", effects.Failure)
			}
			if got := p.deliveredCount(); got != 0 {
				t.Fatalf("delivered %d messages, want no error notice: %v", got, p.apiRequests())
			}
			if !strings.Contains(logs.String(), `generation_error="backend down"`) {
				t.Fatalf("the generation error is not logged:\n%s", logs.String())
			}
		})
	}
}

// A proactive turn whose history restarted under a successful generation
// sends and records nothing.
func TestProactiveTurnWithRestartedHistoryIsSilent(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	logs := &safeBuffer{}
	p.bot.logger = slog.New(slog.NewTextHandler(logs, nil))
	p.llm.responses = []llm.Response{{Message: llm.TextMessage(llm.RoleAssistant, "answer from another history")}}
	p.useToolRuntime(pinBreakingLLM{p.llm}, p.history)

	msg := *pipelineGroupUpdate(21, "chatter").Message
	effects := p.bot.runProactiveReply(context.Background(), msg, state.Message{Text: msg.Text}, adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, nil)

	if want := (turnEffects{Failure: turnFailureHistory}); effects != want {
		t.Fatalf("effects = %+v, want %+v", effects, want)
	}
	if got := p.apiRequests(); len(got) != 0 {
		t.Fatalf("a dropped proactive turn called Telegram: %v", got)
	}
	if tail := mustSnapshot(t, p.history.ConversationStore, scopeFromMessage(msg)); len(tail.Messages) != 0 {
		t.Fatalf("the dropped reply was recorded: %+v", tail.Messages)
	}
	if strings.Contains(logs.String(), "generation_error") {
		t.Fatalf("a generation error is logged where there was none:\n%s", logs.String())
	}
}

// A restart seen by the summarizer's Overview fails the pin: the next read,
// the reply context's, is refused, so the turn ends as unreadable history
// before the tool loop starts.
func TestTurnWithRestartedHistoryDuringSummarizationIsDropped(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	history := newEpochHistory(p.history)
	history.failOverview = true
	p.useHistory(history)

	msg := *pipelineGroupUpdate(21, "question").Message
	effects := p.bot.runConversationTurn(context.Background(), msg, state.Message{Text: msg.Text}, adminconfig.ResolvedChatConfig{Runtime: historyRuntime(2, 1)}, turnOptions{trigger: llmcontext.TriggerMention, errorPolicy: explicitErrors, typingFallback: true})

	if effects.Failure != turnFailureHistory {
		t.Fatalf("failure = %v, want turnFailureHistory", effects.Failure)
	}
	if got := p.deliveredCount(); got != 0 {
		t.Fatalf("delivered %d messages, want none: %v", got, p.apiRequests())
	}
	if p.llm.buildCount() != 0 {
		t.Fatalf("builds = %d, want none", p.llm.buildCount())
	}
	if got := len(history.tailPinList()); got != 1 {
		t.Fatalf("tail reads = %d, want the reply context's", got)
	}
	if turns := totalToolTurns(p.bot.stats.ToolSnapshot(statistics.GlobalScope())); turns != 0 {
		t.Fatalf("tool turns = %d, want none: the tool loop never started", turns)
	}
}

// The ingress append and the turn's history reads share one pin, on the
// explicit path.
func TestExplicitTurnSharesTheIngressEpochPin(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, interactiveConfig)
	history := newEpochHistory(p.history)
	p.useHistory(history)

	update := proactiveMentionUpdate()
	p.deliver(t, update)
	waitFor(t, func() bool { return p.deliveredCount() == 1 })

	requireSharedPin(t, history, update.Message.MessageID)
}

// The same holds on the proactive path, whose turn runs on a task context.
func TestProactiveTurnSharesTheIngressEpochPin(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, interactiveConfig)
	history := newEpochHistory(p.history)
	p.useHistory(history)
	engine := p.wireFakeEngine(t)
	engine.script = func(context.Context, interactivity.DecisionInput) (interactivity.ActionDecision, error) {
		return interactivity.ActionDecision{Action: interactivity.ActionReply, Reason: interactivity.ReasonReply}, nil
	}

	update := proactiveGroupUpdate("chatter")
	p.deliver(t, update)
	waitFor(t, func() bool { return p.deliveredCount() == 1 })

	requireSharedPin(t, history, update.Message.MessageID)
}

func requireSharedPin(t *testing.T, history *epochHistory, messageID int) {
	t.Helper()

	ingress := history.appendPin(messageID)
	if ingress == nil {
		t.Fatal("the ingress append carried no epoch pin")
	}
	tails := history.tailPinList()
	if len(tails) == 0 {
		t.Fatal("the turn read no history tail")
	}
	for i, pin := range tails {
		if pin != ingress {
			t.Fatalf("ReadTail %d saw pin %p, want the ingress pin %p", i, pin, ingress)
		}
	}
}
