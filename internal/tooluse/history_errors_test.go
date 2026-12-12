package tooluse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/search"
	"telegram-ollama-reply-bot/internal/execution"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"

	tg "github.com/mymmrac/telego"
)

// unreadableHistory fails every read with a storage error.
type unreadableHistory struct {
	state.ConversationStore
}

func (unreadableHistory) Overview(context.Context, state.ConversationScope) (state.Overview, error) {
	return state.Overview{}, state.ErrUnavailable
}

func (unreadableHistory) GetMessages(context.Context, state.ConversationScope, []int) ([]state.Message, error) {
	return nil, state.ErrUnavailable
}

func (unreadableHistory) GetMessageWindow(context.Context, state.ConversationScope, int, int, int) (state.Window, error) {
	return state.Window{}, state.ErrUnavailable
}

func (unreadableHistory) ListReplies(context.Context, state.ConversationScope, int, []int, int) ([]state.Message, bool, error) {
	return nil, false, state.ErrUnavailable
}

func (unreadableHistory) ScanBackward(context.Context, state.ConversationScope, state.ScanFilter, int64, int) (state.ScanPage, error) {
	return state.ScanPage{}, state.ErrUnavailable
}

func (unreadableHistory) Search(context.Context, state.ConversationScope, state.HistorySearchQuery) (state.SearchResult, error) {
	return state.SearchResult{}, state.ErrUnavailable
}

func (unreadableHistory) SearchURLs(context.Context, state.ConversationScope) ([]string, error) {
	return nil, state.ErrUnavailable
}

// The confirmed send is already on Telegram: a canceled turn context must not
// drop its history entry.
func TestRecordSentAppendsWithCanceledTurnContext(t *testing.T) {
	t.Parallel()

	runtime, history := newRecordingRuntime(t, &stubActionSender{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	runtime.recordSent(ctx, recordingCall(), &tg.Message{MessageID: 55, Date: sentDate}, &state.Attachment{Kind: state.AttachmentPoll, Label: "Dinner?"})

	if got := onlyRecorded(t, history); got.MessageID != 55 {
		t.Fatalf("recorded %+v, want message 55", got)
	}
}

func TestKnownURLReturnsHistoryError(t *testing.T) {
	t.Parallel()

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	history := unreadableHistory{ConversationStore: memory.New(memory.Config{}, discard).Conversations()}
	runtime := New(&stubLLM{}, history, &recordingExtractor{}, nil, &stubActionSender{}, nil, discard, Config{})
	const url = "https://example.com/a"

	known, err := runtime.knownURL(t.Context(), CallContext{Scope: state.ConversationScope{ChatID: 1}}, url)
	if !errors.Is(err, state.ErrUnavailable) || known {
		t.Fatalf("knownURL = %v, %v; want false with ErrUnavailable", known, err)
	}

	// The triggering message needs no history, so it still counts.
	known, err = runtime.knownURL(t.Context(), CallContext{Requester: state.Message{Text: url}}, url)
	if err != nil || !known {
		t.Fatalf("knownURL for the requester message = %v, %v; want true", known, err)
	}
}

// Under known_only the policy cannot be evaluated against unreadable history,
// so the fetch is refused with the retryable history_unavailable code and no
// request leaves the process.
func TestFetchRefusedWhenHistoryUnreadable(t *testing.T) {
	t.Parallel()

	f := newFetchFixture(nil)
	f.runtime.history = unreadableHistory{ConversationStore: f.history}

	err := f.fetch(CallContext{Scope: state.ConversationScope{ChatID: 1}}, adminconfig.URLFetchKnownOnly, "https://example.com/a")
	if !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("fetch error = %v, want ErrUnavailable in the chain", err)
	}
	requireHistoryUnavailable(t, ClassifyError(err, false))
	if len(f.extractor.urls) != 0 {
		t.Fatalf("fetch with unreadable history still requested %q", f.extractor.urls)
	}
}

func requireHistoryUnavailable(t *testing.T, toolErr *ToolError) {
	t.Helper()

	if toolErr.Code != "history_unavailable" || toolErr.Class != ErrorUnavailable || !toolErr.Retryable {
		t.Fatalf("tool error = %+v, want a retryable history_unavailable", toolErr)
	}
}

// Only an unreachable backend is worth a retry. A restarted daemon or an
// incompatible one means the turn must stop (fail closed), so the model is
// neither invited to retry nor to continue without the history.
func TestHistoryStoreErrorRetryability(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err       error
		retryable bool
	}{
		{state.ErrUnavailable, true},
		{state.ErrEpochChanged, false},
		{state.ErrIncompatible, false},
	} {
		got := ClassifyError(fmt.Errorf("read history: %w", tc.err), false)
		if got.Code != "history_unavailable" || got.Class != ErrorUnavailable || got.Retryable != tc.retryable {
			t.Fatalf("ClassifyError(%v) = %+v, want history_unavailable with retryable %t", tc.err, got, tc.retryable)
		}
		if !tc.retryable && (strings.Contains(got.RecoveryHint, "retry") || strings.Contains(got.RecoveryHint, "Try again") || strings.Contains(got.RecoveryHint, "without the history")) {
			t.Fatalf("ClassifyError(%v) hint %q invites a retry or a turn without history", tc.err, got.RecoveryHint)
		}
	}
}

// invalidSearch refuses every search, as the remote backend refuses an
// over-long keyword.
type invalidSearch struct {
	state.ConversationStore
}

func (invalidSearch) Search(context.Context, state.ConversationScope, state.HistorySearchQuery) (state.SearchResult, error) {
	return state.SearchResult{}, fmt.Errorf("historyd: %w", state.ErrInvalid)
}

// A request the history store refuses is the model's to correct.
func TestRefusedHistorySearchIsInvalidArguments(t *testing.T) {
	t.Parallel()

	history := invalidSearch{ConversationStore: memory.New(memory.Config{}, testLogger()).Conversations()}
	runtime := New(&stubLLM{}, history, &stubExtractor{}, nil, &stubActionSender{}, nil, testLogger(), Config{})

	wire := wireTextFor(t, runtime, ChatRequest{Scope: state.ConversationScope{ChatID: 7}},
		llm.ToolCall{ID: "c", Name: "search_history", Arguments: json.RawMessage(`{"keywords":["lunch"]}`)})

	var decoded struct {
		Error *ToolError `json:"error"`
	}
	if err := json.Unmarshal([]byte(wire), &decoded); err != nil || decoded.Error == nil {
		t.Fatalf("result = %s, %v; want an error", wire, err)
	}
	if got := decoded.Error; got.Code != "invalid_arguments" || got.Class != ErrorArguments || !got.Retryable || got.RecoveryHint == "" {
		t.Fatalf("tool error = %+v, want retryable invalid_arguments with a hint", got)
	}
}

// A done context is not a storage failure: it keeps its own classification.
func TestCanceledHistoryReadIsNotHistoryUnavailable(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("read history snapshot: %w", context.Canceled)
	if got := ClassifyError(err, false); got.Code != "cancelled" {
		t.Fatalf("code = %q, want cancelled", got.Code)
	}
}

func TestHistoryToolsReportUnavailableHistory(t *testing.T) {
	t.Parallel()

	scope := state.ConversationScope{ChatID: 7}
	for _, tc := range []struct{ tool, args string }{
		{"search_history", `{"keywords":["lunch"]}`},
		{"get_message_context", `{"message_id":5}`},
		{"get_message_thread_context", `{}`},
		{"list_recent_links", `{}`},
		{"list_recent_images", `{}`},
		{"analyze_image", `{"message_id":5,"prompt":"read it"}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			history := unreadableHistory{ConversationStore: memory.New(memory.Config{}, testLogger()).Conversations()}
			runtime := New(&stubLLM{}, history, &stubExtractor{}, nil, &stubActionSender{}, nil, testLogger(), Config{})
			analyzer := &stubAnalyzer{analysis: "never used"}
			runtime.AttachImageAnalyzer(analyzer)

			req := ChatRequest{Scope: scope, RequestMessage: state.Message{ChatID: 7, MessageID: 99, FromID: 1, Text: "hello"}, TurnConfig: llm.TurnConfig{ImageRecognitionEnabled: true}}
			wire := wireTextFor(t, runtime, req, llm.ToolCall{ID: "c", Name: tc.tool, Arguments: json.RawMessage(tc.args)})

			var decoded struct {
				Status string     `json:"status"`
				Error  *ToolError `json:"error"`
			}
			if err := json.Unmarshal([]byte(wire), &decoded); err != nil {
				t.Fatalf("wire result does not decode: %v\n%s", err, wire)
			}
			if decoded.Status != "error" || decoded.Error == nil {
				t.Fatalf("result = %s, want an error", wire)
			}
			requireHistoryUnavailable(t, decoded.Error)
			if analyzer.calls != 0 {
				t.Fatalf("analyzer ran %d times without readable history", analyzer.calls)
			}
		})
	}
}

// failingRemember loses remembered search URLs.
type failingRemember struct {
	state.ConversationStore
}

func (failingRemember) RememberSearchURLs(context.Context, state.ConversationScope, []string) error {
	return state.ErrUnavailable
}

func TestSearchResultStillReturnedWhenRememberingURLsFails(t *testing.T) {
	t.Parallel()

	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	history := failingRemember{ConversationStore: memory.New(memory.Config{}, logger).Conversations()}
	runtime := New(&stubLLM{}, history, &stubExtractor{}, search.Static(fixedSearcher{urls: []string{"https://go.dev/doc"}}), &stubActionSender{}, nil, logger, Config{})

	result, err := runtime.searchWeb(t.Context(), CallContext{Scope: state.ConversationScope{ChatID: 7}, run: &runState{runtime: adminconfig.DefaultRuntimeSettings()}}, json.RawMessage(`{"query":"go docs"}`))
	if err != nil || result.Status != "ok" {
		t.Fatalf("search = %+v, %v; want the result despite the lost URLs", result, err)
	}
	if got, ok := result.Data.(search.Result); !ok || len(got.Results) != 1 {
		t.Fatalf("search data = %#v, want the provider result", result.Data)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("lost search URLs were not logged:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "go docs") || strings.Contains(logs.String(), "go.dev") {
		t.Fatalf("log carries the query or URLs:\n%s", logs.String())
	}
}

// failingBotReaction fails the local record of a confirmed bot reaction.
type failingBotReaction struct {
	state.ConversationStore
}

func (failingBotReaction) SetBotReaction(context.Context, state.ConversationScope, int, state.Reaction) (state.ReactionResult, error) {
	return state.ReactionResult{}, state.ErrUnavailable
}

func TestSetReactionSucceedsWhenRecordFails(t *testing.T) {
	t.Parallel()

	// The warning goes to the call's logger (it carries the tool call
	// identity) and to the runtime's logger only without one.
	for _, withCallLogger := range []bool{true, false} {
		t.Run(fmt.Sprintf("call logger=%t", withCallLogger), func(t *testing.T) {
			t.Parallel()

			callLogs, runtimeLogs := &bytes.Buffer{}, &bytes.Buffer{}
			base := memory.New(memory.Config{}, testLogger()).Conversations()
			scope := state.ConversationScope{ChatID: 100}
			mustAppend(t, base, scope, state.Message{Text: "a joke", FromID: 11, MessageID: 42, Name: "alice"})

			runtime := newSetReactionRuntime(t, failingBotReaction{ConversationStore: base}, &stubActionSender{})
			runtime.logger = slog.New(slog.NewTextHandler(runtimeLogs, nil))
			recorder := &recordingDispatcher{}
			runtime.config.Dispatcher = recorder

			callCtx := reactionCallCtx(scope, state.Message{FromID: 11, ChatID: 100, MessageID: 42})
			callCtx.Logger = nil
			want, other := runtimeLogs, callLogs
			if withCallLogger {
				callCtx.Logger = slog.New(slog.NewTextHandler(callLogs, nil))
				want, other = callLogs, runtimeLogs
			}
			result := callSetReaction(t, runtime, callCtx, `{"emoji":"🎉"}`)
			if result.Status != execution.StatusOK {
				t.Fatalf("Telegram confirmed the reaction; the tool must succeed, got %+v", result)
			}
			if got := eventsOf[execution.BotReactionSet](recorder.events); len(got) != 1 {
				t.Fatalf("BotReactionSet events = %d, want 1", len(got))
			}
			if !strings.Contains(want.String(), "cannot record confirmed reaction") {
				t.Fatalf("lost reaction record was not logged:\n%s", want.String())
			}
			if strings.Contains(other.String(), "cannot record confirmed reaction") {
				t.Fatalf("lost reaction record went to the wrong logger:\n%s", other.String())
			}
		})
	}
}

// cancelingReactionSender cancels the call context right after Telegram
// confirms the reaction, as a turn deadline can.
type cancelingReactionSender struct {
	*stubActionSender
	cancel context.CancelFunc
}

func (s cancelingReactionSender) SetMessageReaction(ctx context.Context, params *tg.SetMessageReactionParams) error {
	err := s.stubActionSender.SetMessageReaction(ctx, params)
	s.cancel()

	return err
}

func TestSetReactionRecordsBotReactionWithCanceledContext(t *testing.T) {
	t.Parallel()

	store := memory.New(memory.Config{}, testLogger()).Conversations()
	scope := state.ConversationScope{ChatID: 100}
	mustAppend(t, store, scope, state.Message{Text: "a joke", FromID: 11, MessageID: 42, Name: "alice"})

	ctx, cancel := context.WithCancel(t.Context())
	runtime := newSetReactionRuntime(t, store, &stubActionSender{})
	runtime.actions = cancelingReactionSender{stubActionSender: &stubActionSender{}, cancel: cancel}

	callCtx := reactionCallCtx(scope, state.Message{FromID: 11, ChatID: 100, MessageID: 42})
	result, err := runtime.setReaction(ctx, callCtx, json.RawMessage(`{"emoji":"🎉"}`))
	if err != nil || result.Status != execution.StatusOK {
		t.Fatalf("setReaction = %+v, %v; want success", result, err)
	}
	if ctx.Err() == nil {
		t.Fatal("the call context was not canceled; the test proves nothing")
	}

	reactions := mustSnapshot(t, store, scope).Messages[0].Reactions
	if len(reactions) != 1 || reactions[0].Emoji != "🎉" {
		t.Fatalf("bot reaction not recorded after the context was canceled: %+v", reactions)
	}
}

// failingAppend loses the append of a confirmed send.
type failingAppend struct {
	state.ConversationStore
}

func (failingAppend) AppendMessage(context.Context, state.ConversationScope, state.Message) (state.AppendResult, error) {
	return state.AppendResult{}, state.ErrUnavailable
}

// A confirmed send that cannot be recorded is a defect worth an error log
// whether or not the call carries its own logger.
func TestRecordSentLogsLostAppendAsError(t *testing.T) {
	t.Parallel()

	for _, withCallLogger := range []bool{false, true} {
		t.Run(fmt.Sprintf("call logger=%t", withCallLogger), func(t *testing.T) {
			t.Parallel()

			logs := &bytes.Buffer{}
			logger := slog.New(slog.NewTextHandler(logs, nil))
			runtime, _ := newRecordingRuntime(t, &stubActionSender{})
			runtime.history = failingAppend{ConversationStore: runtime.history}
			runtime.logger = logger

			call := recordingCall()
			if withCallLogger {
				call.Logger = logger
			}
			runtime.recordSent(t.Context(), call, &tg.Message{MessageID: 55, Date: sentDate}, &state.Attachment{Kind: state.AttachmentPoll, Label: "Dinner?"})

			if !strings.Contains(logs.String(), "level=ERROR") {
				t.Fatalf("lost confirmed send was not logged as an error:\n%s", logs.String())
			}
			if strings.Contains(logs.String(), "Dinner?") {
				t.Fatalf("log carries message content:\n%s", logs.String())
			}
		})
	}
}

// An image the triggering message or its reply chain carries needs no history
// read: the request itself is the source, so the image tools still work while
// history is unreadable.
func TestImageToolsUseTheRequesterChainWithoutHistory(t *testing.T) {
	t.Parallel()

	history := unreadableHistory{ConversationStore: memory.New(memory.Config{}, testLogger()).Conversations()}
	runtime := New(&stubLLM{}, history, &stubExtractor{}, nil, &stubActionSender{}, nil, testLogger(), Config{})
	analyzer := &stubAnalyzer{analysis: "a cat on a mat"}
	runtime.AttachImageAnalyzer(analyzer)
	call := CallContext{Scope: state.ConversationScope{ChatID: 7}, Requester: imageMessage(5, 7, 0, "f-requester"), run: recognitionRun(true, adminconfig.RecognizerOpenAICompat)}

	result, err := runtime.analyzeImage(t.Context(), call, json.RawMessage(`{"message_id":5,"prompt":"what is it?"}`))
	if err != nil || result.Status != execution.StatusOK || analyzer.lastMeta.FileID != "f-requester" {
		t.Fatalf("analyze_image of the requester = %+v, %v (meta %+v); want the requester's image analyzed", result, err, analyzer.lastMeta)
	}

	result, err = runtime.listRecentImages(t.Context(), call, json.RawMessage(`{"limit":1}`))
	if err != nil || result.Status != execution.StatusOK {
		t.Fatalf("list_recent_images filled by the requester = %+v, %v; want ok", result, err)
	}

	// A message outside the chain does need history, and fails closed.
	if _, err := runtime.analyzeImage(t.Context(), call, json.RawMessage(`{"message_id":4,"prompt":"what is it?"}`)); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("analyze_image outside the chain error = %v, want ErrUnavailable", err)
	}
}
