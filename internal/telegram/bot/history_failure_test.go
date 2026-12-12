package bot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"

	tg "github.com/mymmrac/telego"
)

// failingHistory fails the selected store operations with state.ErrUnavailable
// and delegates the rest. A non-nil gate holds every read (Overview, ReadTail,
// ReadRange and the bounded lookups) until it is closed, so a test can observe
// the preview of a turn that is about to fail.
type failingHistory struct {
	state.ConversationStore
	failReads bool
	// readsBeforeFail lets that many reads through before failReads applies.
	readsBeforeFail int32
	failSetSummary  bool
	gate            chan struct{}
	reads           atomic.Int32
}

// read gates and counts one read and reports the error it must fail with.
func (s *failingHistory) read(ctx context.Context) error {
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.reads.Add(1) > s.readsBeforeFail && s.failReads {
		return state.ErrUnavailable
	}

	return nil
}

func (s *failingHistory) GetMessages(ctx context.Context, scope state.ConversationScope, ids []int) ([]state.Message, error) {
	if err := s.read(ctx); err != nil {
		return nil, err
	}

	return s.ConversationStore.GetMessages(ctx, scope, ids)
}

func (s *failingHistory) GetMessageWindow(ctx context.Context, scope state.ConversationScope, messageID, before, after int) (state.Window, error) {
	if err := s.read(ctx); err != nil {
		return state.Window{}, err
	}

	return s.ConversationStore.GetMessageWindow(ctx, scope, messageID, before, after)
}

func (s *failingHistory) ListReplies(ctx context.Context, scope state.ConversationScope, parentID int, excludeIDs []int, limit int) ([]state.Message, bool, error) {
	if err := s.read(ctx); err != nil {
		return nil, false, err
	}

	return s.ConversationStore.ListReplies(ctx, scope, parentID, excludeIDs, limit)
}

func (s *failingHistory) ScanBackward(ctx context.Context, scope state.ConversationScope, f state.ScanFilter, beforeSeq int64, limit int) (state.ScanPage, error) {
	if err := s.read(ctx); err != nil {
		return state.ScanPage{}, err
	}

	return s.ConversationStore.ScanBackward(ctx, scope, f, beforeSeq, limit)
}

func (s *failingHistory) Search(ctx context.Context, scope state.ConversationScope, query state.HistorySearchQuery) (state.SearchResult, error) {
	if err := s.read(ctx); err != nil {
		return state.SearchResult{}, err
	}

	return s.ConversationStore.Search(ctx, scope, query)
}

func (s *failingHistory) Overview(ctx context.Context, scope state.ConversationScope) (state.Overview, error) {
	if err := s.read(ctx); err != nil {
		return state.Overview{}, err
	}

	return s.ConversationStore.Overview(ctx, scope)
}

func (s *failingHistory) ReadTail(ctx context.Context, scope state.ConversationScope, q state.TailQuery) (state.Tail, error) {
	if err := s.read(ctx); err != nil {
		return state.Tail{}, err
	}

	return s.ConversationStore.ReadTail(ctx, scope, q)
}

func (s *failingHistory) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	if err := s.read(ctx); err != nil {
		return state.Range{}, err
	}

	return s.ConversationStore.ReadRange(ctx, scope, afterSeq, limit)
}

func (s *failingHistory) SetEarlierSummary(ctx context.Context, scope state.ConversationScope, commit state.SummaryCommit) error {
	if s.failSetSummary {
		return state.ErrUnavailable
	}

	return s.ConversationStore.SetEarlierSummary(ctx, scope, commit)
}

// useHistory points the bot and its reply-context builder at store.
func (p *proactiveTestBot) useHistory(store state.ConversationStore) {
	p.bot.history = store
	p.bot.replyCtx = llmcontext.NewReplyBuilder(store, p.bot.hydrateMessagesWithImageDescriptions)
}

func totalToolTurns(snapshot statistics.ToolSnapshot) uint64 {
	var turns uint64
	for _, view := range snapshot.Turns {
		turns += view.Turns
	}

	return turns
}

// A reply that cannot read history must leave nothing behind: the preview is
// removed, no error notice is sent, the model is never called and the failed
// turn does not count in the tool statistics.
func TestReplyTurnWithUnreadableHistoryStaysSilent(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	wire := newPreviewServerState()
	p.bot.api = newPreviewTestBot(t, wire).api
	p.bot.previews = newPreviewTestManager(t, p.bot)

	gate := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	p.useHistory(&failingHistory{ConversationStore: p.history, failReads: true, gate: gate})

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
		t.Fatalf("sendMessage calls = %d, want only the preview (no error notice)", got)
	}
	if wire.callCount("deleteMessage") != 1 {
		t.Fatalf("preview was not removed: deletes=%d", wire.callCount("deleteMessage"))
	}
	if wire.callCount("sendRichMessage") != 0 || wire.callCount("sendRichMessageDraft") != 0 {
		t.Fatalf("unexpected rich sends: %v", wire.requests)
	}
	if p.llm.buildCount() != 0 {
		t.Fatalf("LLM was called %d times with unreadable history", p.llm.buildCount())
	}
	if turns := totalToolTurns(p.bot.stats.ToolSnapshot(statistics.GlobalScope())); turns != 0 {
		t.Fatalf("history failure recorded %d tool turns", turns)
	}
}

// The failure is content-free in logs: the error class and the identifiers
// only, never the message text of the turn.
func TestReplyTurnHistoryFailureLogsNoContent(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	logs := &safeBuffer{}
	p.bot.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p.useHistory(&failingHistory{ConversationStore: p.history, failReads: true})

	const secret = "needle-in-the-question"
	msg := *pipelineGroupUpdate(21, secret).Message
	effects := p.bot.runConversationTurn(context.Background(), msg, state.Message{Text: msg.Text}, adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, turnOptions{trigger: llmcontext.TriggerMention, typingFallback: true})

	if effects.Failure != turnFailureHistory {
		t.Fatalf("failure = %v, want turnFailureHistory", effects.Failure)
	}
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("history failure was not logged as an error:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), secret) {
		t.Fatalf("log leaks message text:\n%s", logs.String())
	}
	if requests := p.apiRequests(); len(requests) != 0 {
		for _, method := range requests {
			if method == "sendMessage" || strings.HasPrefix(method, "sendRich") {
				t.Fatalf("unexpected send %q after a history failure: %v", method, requests)
			}
		}
	}
}

// A failed history read behind a proactive turn is just as silent, and the
// turn reports the same classification for the execution ledger.
func TestProactiveTurnWithUnreadableHistoryIsSilent(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	p.useHistory(&failingHistory{ConversationStore: p.history, failReads: true})

	msg := *pipelineGroupUpdate(21, "chatter").Message
	effects := p.bot.runProactiveReply(context.Background(), msg, state.Message{Text: msg.Text}, adminconfig.ResolvedChatConfig{Runtime: adminconfig.DefaultRuntimeSettings()}, nil)

	if effects.Failure != turnFailureHistory || effects.TextConfirmed {
		t.Fatalf("effects = %+v, want a history failure without text", effects)
	}
	if execFailureOf(effects.Failure) == statistics.ExecFailureNone {
		t.Fatal("history failure must count as a failed turn in the execution ledger")
	}
	if p.llm.buildCount() != 0 || p.deliveredCount() != 0 {
		t.Fatalf("builds=%d delivered=%d, want none", p.llm.buildCount(), p.deliveredCount())
	}
}

// The decision engine must not reach the model when the history it needs is
// unreadable: the store error comes back, wrapped as ErrHistoryUnavailable.
func TestProactiveDecisionWithUnreadableHistoryReturnsError(t *testing.T) {
	t.Parallel()

	p := newProactiveTestBot(t, nil)
	p.useHistory(&failingHistory{ConversationStore: p.history, failReads: true})

	if _, err := (botDecisionHistory{builder: p.bot.replyCtx}).DecisionHistory(t.Context(), state.ConversationScope{ChatID: -100999}); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("DecisionHistory error = %v, want ErrUnavailable", err)
	}

	client := &fakeDecisionClient{answers: decisionAnswers(0.05, 0.0, 1.0)}
	engine, err := interactivity.NewEngine(interactivity.EngineDeps{
		Client:           client,
		Models:           snapshotModels{resolved: adminconfig.ResolvedChatConfig{ChatModel: "generation", SystemOneModel: "decision"}},
		Persona:          &fakePersonaSource{},
		History:          botDecisionHistory{builder: p.bot.replyCtx},
		InputBudgetBytes: 96 * 1024,
	}, p.bot.logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	decision, err := engine.Decide(t.Context(), interactivity.DecisionInput{
		ChatID:   -100999,
		TargetID: 12,
		HydrateTarget: func(context.Context) (state.Message, error) {
			return state.Message{MessageID: 12, ChatID: -100999, Text: "x"}, nil
		},
		Profile: adminconfig.ProfileTalkLow,
	})
	if !errors.Is(err, interactivity.ErrHistoryUnavailable) || !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("Decide error = %v, want ErrHistoryUnavailable wrapping ErrUnavailable", err)
	}
	if decision.Action != interactivity.ActionIgnore {
		t.Fatalf("action = %s, want ignore", decision.Action)
	}
	if client.calls() != 0 || p.llm.buildCount() != 0 {
		t.Fatalf("model calls: decision=%d generation=%d, want none", client.calls(), p.llm.buildCount())
	}
}

// summarizerHarness builds a bot whose history needs summarizing: limit 2,
// threshold 1, five retained messages.
func summarizerHarness(t *testing.T, store state.ConversationStore, logs io.Writer) (*Bot, *countingSummarizer, tg.Message) {
	t.Helper()

	summarizer := &countingSummarizer{}
	testBot := &Bot{
		ctx:     context.Background(),
		logger:  slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		history: store,
		stats:   statistics.NewCollector(statistics.Config{}),
		llm:     summarizer,
	}

	scope := state.ConversationScope{ChatID: 100500}
	for i := 0; i < 5; i++ {
		mustAppend(t, store, scope, state.Message{Text: "filler", FromID: 1, MessageID: 20 + i})
	}

	return testBot, summarizer, tg.Message{MessageID: 25, Chat: tg.Chat{ID: 100500, Type: tg.ChatTypePrivate}}
}

func TestSummarizerStopsOnReadError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		readsBeforeFail int32
	}{
		{name: "first read", readsBeforeFail: 0},
		{name: "read before the slice", readsBeforeFail: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			logs := &safeBuffer{}
			base := newMemoryConversationStore()
			store := &failingHistory{ConversationStore: base, failReads: true, readsBeforeFail: tc.readsBeforeFail}
			testBot, summarizer, message := summarizerHarness(t, base, logs)
			testBot.history = store

			testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

			if len(summarizer.inputs) != 0 {
				t.Fatalf("summarizer ran %d times on unreadable history", len(summarizer.inputs))
			}
			if snapshot := mustSnapshot(t, base, state.ConversationScope{ChatID: 100500}); snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
				t.Fatalf("summary committed despite the read error: %+v", snapshot)
			}
			if !strings.Contains(logs.String(), "level=WARN") {
				t.Fatalf("read error not logged as a warning:\n%s", logs.String())
			}
		})
	}
}

// A commit that cannot reach the store ends the pass: no retry and no
// follow-up chunks against a store that just failed.
func TestSummarizerStopsPassOnCommitError(t *testing.T) {
	t.Parallel()

	logs := &safeBuffer{}
	base := newMemoryConversationStore()
	testBot, summarizer, message := summarizerHarness(t, base, logs)
	// Enough backlog for several chunks: limit 2, threshold 1.
	scope := state.ConversationScope{ChatID: 100500}
	for i := 0; i < 6; i++ {
		mustAppend(t, base, scope, state.Message{Text: "more", FromID: 1, MessageID: 40 + i})
	}
	testBot.history = &failingHistory{ConversationStore: base, failSetSummary: true}

	testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

	if len(summarizer.inputs) != 1 {
		t.Fatalf("summarizer ran %d times, want the pass to stop after the first failed commit", len(summarizer.inputs))
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("commit error not logged as a warning:\n%s", logs.String())
	}
}

// A stale commit and a canceled context are routine outcomes, not defects:
// they stay at debug level.
func TestSummarizerRoutineOutcomesStayAtDebug(t *testing.T) {
	t.Parallel()

	t.Run("canceled context", func(t *testing.T) {
		t.Parallel()

		logs := &safeBuffer{}
		base := newMemoryConversationStore()
		testBot, summarizer, message := summarizerHarness(t, base, logs)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		testBot.maybeSummarizeHistory(ctx, message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

		if len(summarizer.inputs) != 0 {
			t.Fatalf("summarizer ran on a canceled context")
		}
		if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
			t.Fatalf("cancellation logged above debug:\n%s", logs.String())
		}
	})

	t.Run("stale commit", func(t *testing.T) {
		t.Parallel()

		logs := &safeBuffer{}
		base := newMemoryConversationStore()
		testBot, _, message := summarizerHarness(t, base, logs)
		staleStore := &staleSummaryHistory{ConversationStore: base}
		testBot.history = staleStore

		testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

		if !staleStore.called.Load() {
			t.Fatal("commit was never attempted")
		}
		if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
			t.Fatalf("stale commit logged above debug:\n%s", logs.String())
		}
	})
}

type staleSummaryHistory struct {
	state.ConversationStore
	called atomic.Bool
}

func (s *staleSummaryHistory) SetEarlierSummary(context.Context, state.ConversationScope, state.SummaryCommit) error {
	s.called.Store(true)

	return state.ErrStale
}

// blankSummarizer answers with whitespace only.
type blankSummarizer struct {
	calls int
}

func (s *blankSummarizer) Summarize(context.Context, llm.PromptScope, string, string) (string, *llm.TokenUsage, error) {
	s.calls++

	return " \n\t", &llm.TokenUsage{}, nil
}

func (s *blankSummarizer) SummarizeSilent(ctx context.Context, scope llm.PromptScope, text string, instructions string) (string, *llm.TokenUsage, error) {
	return s.Summarize(ctx, scope, text, instructions)
}

// A blank summary is not committed: it would hide the folded messages behind
// nothing. The pass stops and the history stays unsummarized.
func TestSummarizerDoesNotCommitABlankSummary(t *testing.T) {
	t.Parallel()

	logs := &safeBuffer{}
	store := newMemoryConversationStore()
	testBot, _, message := summarizerHarness(t, store, logs)
	summarizer := &blankSummarizer{}
	testBot.llm = summarizer

	testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

	if summarizer.calls != 1 {
		t.Fatalf("summarizer calls = %d, want 1: a blank summary ends the pass", summarizer.calls)
	}
	if snapshot := mustSnapshot(t, store, state.ConversationScope{ChatID: 100500}); snapshot.EarlierSummary != "" || snapshot.SummarizedThrough != 0 {
		t.Fatalf("a blank summary was committed: %q through %d", snapshot.EarlierSummary, snapshot.SummarizedThrough)
	}
	if !strings.Contains(logs.String(), "empty summary") {
		t.Fatalf("a blank summary must be logged:\n%s", logs.String())
	}
}
