package historyd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
)

// sentinel marks request content: it must never surface in an error or a log.
const sentinel = "SENTINEL-c0ntent-7f3a"

var testScope = &historydv1.Scope{ChatId: -10042, TopicId: 7}

type testClients struct {
	history historydv1connect.HistoryServiceClient
	images  historydv1connect.ImageCacheServiceClient
	system  historydv1connect.SystemServiceClient
}

// serve mounts svc's handlers on an httptest server and returns the generated
// clients for it.
func serve(t *testing.T, svc *Service) testClients {
	t.Helper()
	mux := http.NewServeMux()
	for _, h := range svc.Handlers() {
		mux.Handle(h.Path, h.Handler)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return testClients{
		history: historydv1connect.NewHistoryServiceClient(srv.Client(), srv.URL),
		images:  historydv1connect.NewImageCacheServiceClient(srv.Client(), srv.URL),
		system:  historydv1connect.NewSystemServiceClient(srv.Client(), srv.URL),
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// serveMemory serves a fresh memory store and returns it with the clients.
func serveMemory(t *testing.T, opts ServiceOptions) (*memory.Stores, testClients) {
	t.Helper()
	stores := memory.New(memory.Config{}, discardLogger())
	if opts.Logger == nil {
		opts.Logger = discardLogger()
	}

	return stores, serve(t, NewService(stores.Conversations(), stores.Images(), opts))
}

// connectError unwraps the client error of a call.
func connectError(t *testing.T, err error) *connect.Error {
	t.Helper()
	var ce *connect.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is not a *connect.Error", err)
	}

	return ce
}

// assertWireError checks the code and the ErrorDetail reason of err.
func assertWireError(t *testing.T, err error, code connect.Code, reason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want %v/%s", code, reason)
	}
	ce := connectError(t, err)
	if ce.Code() != code {
		t.Errorf("code = %v, want %v", ce.Code(), code)
	}
	if got := errorReason(t, ce); got != reason {
		t.Errorf("reason = %q, want %q", got, reason)
	}
}

// spyRecorder backs the spy stores: it records the methods called and
// returns err from each.
type spyRecorder struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (r *spyRecorder) hit(method string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, method)

	return r.err
}

func (r *spyRecorder) takeCalls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := r.calls
	r.calls = nil

	return calls
}

type spyConversations struct{ *spyRecorder }

func (s spyConversations) AppendMessage(context.Context, state.ConversationScope, state.Message) (state.AppendResult, error) {
	return state.AppendResult{Status: state.AppendStored}, s.hit("AppendMessage")
}

func (s spyConversations) Overview(context.Context, state.ConversationScope) (state.Overview, error) {
	return state.Overview{}, s.hit("Overview")
}

func (s spyConversations) ReadTail(context.Context, state.ConversationScope, state.TailQuery) (state.Tail, error) {
	return state.Tail{}, s.hit("ReadTail")
}

func (s spyConversations) ReadRange(context.Context, state.ConversationScope, int64, int) (state.Range, error) {
	return state.Range{}, s.hit("ReadRange")
}

func (s spyConversations) GetMessages(context.Context, state.ConversationScope, []int) ([]state.Message, error) {
	return nil, s.hit("GetMessages")
}

func (s spyConversations) GetMessageWindow(context.Context, state.ConversationScope, int, int, int) (state.Window, error) {
	return state.Window{}, s.hit("GetMessageWindow")
}

func (s spyConversations) ListReplies(context.Context, state.ConversationScope, int, []int, int) ([]state.Message, bool, error) {
	return nil, false, s.hit("ListReplies")
}

func (s spyConversations) ScanBackward(context.Context, state.ConversationScope, state.ScanFilter, int64, int) (state.ScanPage, error) {
	return state.ScanPage{}, s.hit("ScanBackward")
}

func (s spyConversations) Search(context.Context, state.ConversationScope, state.HistorySearchQuery) (state.SearchResult, error) {
	return state.SearchResult{}, s.hit("Search")
}

func (s spyConversations) SetEarlierSummary(context.Context, state.ConversationScope, state.SummaryCommit) error {
	return s.hit("SetEarlierSummary")
}

func (s spyConversations) SetMessageReactions(context.Context, int64, int, int64, int64, []state.Reaction) (state.ReactionResult, error) {
	return state.ReactionResult{Status: state.ReactionApplied}, s.hit("SetMessageReactions")
}

func (s spyConversations) SetBotReaction(context.Context, state.ConversationScope, int, state.Reaction) (state.ReactionResult, error) {
	return state.ReactionResult{Status: state.ReactionApplied}, s.hit("SetBotReaction")
}

func (s spyConversations) RememberSearchURLs(context.Context, state.ConversationScope, []string) error {
	return s.hit("RememberSearchURLs")
}

func (s spyConversations) SearchURLs(context.Context, state.ConversationScope) ([]string, error) {
	return nil, s.hit("SearchURLs")
}

func (s spyConversations) Reset(context.Context, state.ConversationScope) error {
	return s.hit("Reset")
}

func (s spyConversations) ResetChat(context.Context, int64) error {
	return s.hit("ResetChat")
}

func (s spyConversations) Stats(context.Context) (state.ConversationStats, error) {
	return state.ConversationStats{}, s.hit("Stats")
}

type spyImages struct{ *spyRecorder }

func (s spyImages) Get(context.Context, *state.ImageMeta) (string, bool, error) {
	return "", false, s.hit("ImageGet")
}

func (s spyImages) GetMany(context.Context, []*state.ImageMeta) (map[string]string, error) {
	return map[string]string{}, s.hit("ImageGetMany")
}

func (s spyImages) Set(context.Context, *state.ImageMeta, string) error {
	return s.hit("ImageSet")
}

func (s spyImages) Stats(context.Context) (state.ImageStats, error) {
	return state.ImageStats{}, s.hit("ImageStats")
}

var (
	_ state.ConversationStore = spyConversations{}
	_ state.ImageStore        = spyImages{}
)

// serveSpy serves spy stores that share one recorder.
func serveSpy(t *testing.T, logger *slog.Logger) (*spyRecorder, testClients) {
	t.Helper()
	rec := &spyRecorder{}
	if logger == nil {
		logger = discardLogger()
	}
	svc := NewService(spyConversations{rec}, spyImages{rec}, ServiceOptions{Logger: logger})

	return rec, serve(t, svc)
}

type rpcCase struct {
	name string
	call func(ctx context.Context, c testClients) error
}

// storeCalls returns one valid request for every store-backed RPC, each
// carrying the sentinel wherever the request has free text.
func storeCalls() []rpcCase {
	meta := &historydv1.ImageMeta{FileUniqueId: "uniq-1"}

	return []rpcCase{
		{"AppendMessage", func(ctx context.Context, c testClients) error {
			_, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{
				Scope: testScope, Message: &historydv1.Message{MessageId: 1, Text: sentinel},
			}))

			return err
		}},
		{"Overview", func(ctx context.Context, c testClients) error {
			_, err := c.history.Overview(ctx, connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))

			return err
		}},
		{"ReadTail", func(ctx context.Context, c testClients) error {
			_, err := c.history.ReadTail(ctx, connect.NewRequest(&historydv1.ReadTailRequest{Scope: testScope}))

			return err
		}},
		{"ReadRange", func(ctx context.Context, c testClients) error {
			_, err := c.history.ReadRange(ctx, connect.NewRequest(&historydv1.ReadRangeRequest{Scope: testScope, Limit: 5}))

			return err
		}},
		{"GetMessages", func(ctx context.Context, c testClients) error {
			_, err := c.history.GetMessages(ctx, connect.NewRequest(&historydv1.GetMessagesRequest{Scope: testScope, Ids: []int64{1}}))

			return err
		}},
		{"GetMessageWindow", func(ctx context.Context, c testClients) error {
			_, err := c.history.GetMessageWindow(ctx, connect.NewRequest(&historydv1.GetMessageWindowRequest{Scope: testScope, MessageId: 1}))

			return err
		}},
		{"ListReplies", func(ctx context.Context, c testClients) error {
			_, err := c.history.ListReplies(ctx, connect.NewRequest(&historydv1.ListRepliesRequest{Scope: testScope, ParentId: 1}))

			return err
		}},
		{"ScanBackward", func(ctx context.Context, c testClients) error {
			_, err := c.history.ScanBackward(ctx, connect.NewRequest(&historydv1.ScanBackwardRequest{Scope: testScope}))

			return err
		}},
		{"Search", func(ctx context.Context, c testClients) error {
			_, err := c.history.Search(ctx, connect.NewRequest(&historydv1.SearchRequest{
				Scope: testScope, Query: &historydv1.SearchQuery{Keywords: []string{sentinel}},
			}))

			return err
		}},
		{"SetEarlierSummary", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetEarlierSummary(ctx, connect.NewRequest(&historydv1.SetEarlierSummaryRequest{
				Scope: testScope, Commit: &historydv1.SummaryCommit{Text: sentinel, FromSeq: 1, ThroughSeq: 1, Revision: 1},
			}))

			return err
		}},
		{"SetMessageReactions", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetMessageReactions(ctx, connect.NewRequest(&historydv1.SetMessageReactionsRequest{
				ChatId: testScope.GetChatId(), MessageId: 1, UserId: 5, UpdateSeq: 1,
				Reactions: []*historydv1.Reaction{{UserId: 5, Name: sentinel, Emoji: "x"}},
			}))

			return err
		}},
		{"SetBotReaction", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetBotReaction(ctx, connect.NewRequest(&historydv1.SetBotReactionRequest{
				Scope: testScope, MessageId: 1, Reaction: &historydv1.Reaction{Name: sentinel, Emoji: "x"},
			}))

			return err
		}},
		{"RememberSearchURLs", func(ctx context.Context, c testClients) error {
			_, err := c.history.RememberSearchURLs(ctx, connect.NewRequest(&historydv1.RememberSearchURLsRequest{
				Scope: testScope, Urls: []string{"https://example.com/" + sentinel},
			}))

			return err
		}},
		{"SearchURLs", func(ctx context.Context, c testClients) error {
			_, err := c.history.SearchURLs(ctx, connect.NewRequest(&historydv1.SearchURLsRequest{Scope: testScope}))

			return err
		}},
		{"Reset", func(ctx context.Context, c testClients) error {
			_, err := c.history.Reset(ctx, connect.NewRequest(&historydv1.ResetRequest{Scope: testScope}))

			return err
		}},
		{"ResetChat", func(ctx context.Context, c testClients) error {
			_, err := c.history.ResetChat(ctx, connect.NewRequest(&historydv1.ResetChatRequest{ChatId: testScope.GetChatId()}))

			return err
		}},
		{"Stats", func(ctx context.Context, c testClients) error {
			_, err := c.history.Stats(ctx, connect.NewRequest(&historydv1.StatsRequest{}))

			return err
		}},
		{"ImageGet", func(ctx context.Context, c testClients) error {
			_, err := c.images.Get(ctx, connect.NewRequest(&historydv1.ImageGetRequest{Meta: meta}))

			return err
		}},
		{"ImageGetMany", func(ctx context.Context, c testClients) error {
			_, err := c.images.GetMany(ctx, connect.NewRequest(&historydv1.ImageGetManyRequest{Metas: []*historydv1.ImageMeta{meta}}))

			return err
		}},
		{"ImageSet", func(ctx context.Context, c testClients) error {
			_, err := c.images.Set(ctx, connect.NewRequest(&historydv1.ImageSetRequest{Meta: meta, Description: sentinel}))

			return err
		}},
		{"ImageStats", func(ctx context.Context, c testClients) error {
			_, err := c.images.Stats(ctx, connect.NewRequest(&historydv1.ImageStatsRequest{}))

			return err
		}},
	}
}

func TestStoreCallsReachTheStore(t *testing.T) {
	rec, c := serveSpy(t, nil)
	for _, tc := range storeCalls() {
		if err := tc.call(t.Context(), c); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if got := rec.takeCalls(); len(got) != 1 || got[0] != tc.name {
			t.Errorf("%s: store calls = %v, want [%s]", tc.name, got, tc.name)
		}
	}
}

func TestNewEpochIsRandomHex(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{32}$`)
	a, b := NewEpoch(), NewEpoch()
	if !re.MatchString(a) || !re.MatchString(b) {
		t.Fatalf("epochs %q, %q are not 32 hex characters", a, b)
	}
	if a == b {
		t.Fatalf("two epochs are equal: %q", a)
	}
}

func TestNewServiceDefaults(t *testing.T) {
	svc := NewService(nil, nil, ServiceOptions{})
	if len(svc.Epoch()) != 32 {
		t.Errorf("default epoch = %q, want a generated one", svc.Epoch())
	}
	if svc.now == nil || svc.logger == nil {
		t.Errorf("nil clock or logger left in place")
	}
	if got := NewService(nil, nil, ServiceOptions{Epoch: "fixed"}).Epoch(); got != "fixed" {
		t.Errorf("Epoch() = %q, want fixed", got)
	}
}

func TestHandlersMountEveryService(t *testing.T) {
	var paths []string
	for _, h := range NewService(nil, nil, ServiceOptions{}).Handlers() {
		if h.Handler == nil {
			t.Errorf("%s: nil handler", h.Path)
		}
		paths = append(paths, h.Path)
	}
	want := []string{
		"/" + historydv1connect.HistoryServiceName + "/",
		"/" + historydv1connect.ImageCacheServiceName + "/",
		"/" + historydv1connect.SystemServiceName + "/",
	}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Errorf("paths = %v, want %v", paths, want)
	}
}

func TestHandlersApplyTheirOptions(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	icpt := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			mu.Lock()
			seen = append(seen, req.Spec().Procedure)
			mu.Unlock()

			return next(ctx, req)
		}
	})
	stores := memory.New(memory.Config{}, discardLogger())
	svc := NewService(stores.Conversations(), stores.Images(), ServiceOptions{Logger: discardLogger()})
	mux := http.NewServeMux()
	for _, h := range svc.Handlers(connect.WithInterceptors(icpt)) {
		mux.Handle(h.Path, h.Handler)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := t.Context()
	if _, err := historydv1connect.NewSystemServiceClient(srv.Client(), srv.URL).Health(ctx, connect.NewRequest(&historydv1.HealthRequest{})); err != nil {
		t.Fatal(err)
	}
	if _, err := historydv1connect.NewImageCacheServiceClient(srv.Client(), srv.URL).Stats(ctx, connect.NewRequest(&historydv1.ImageStatsRequest{})); err != nil {
		t.Fatal(err)
	}
	if _, err := historydv1connect.NewHistoryServiceClient(srv.Client(), srv.URL).Stats(ctx, connect.NewRequest(&historydv1.StatsRequest{})); err != nil {
		t.Fatal(err)
	}
	want := []string{
		historydv1connect.SystemServiceHealthProcedure,
		historydv1connect.ImageCacheServiceStatsProcedure,
		historydv1connect.HistoryServiceStatsProcedure,
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Errorf("intercepted = %v, want %v", seen, want)
	}
}

func TestValidationRunsBeforeTheStore(t *testing.T) {
	rec, c := serveSpy(t, nil)
	deep := &historydv1.Message{Text: "leaf"}
	for range maxReplyDepth + 1 {
		deep = &historydv1.Message{Text: "hop", ReplyTo: deep}
	}
	big := func(n int) string { return strings.Repeat("a", n+1) }
	urls := make([]string, maxURLs+1)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://example.com/%d", i)
	}

	cases := []rpcCase{
		{"AppendMessage no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{Message: &historydv1.Message{Text: "x"}}))

			return err
		}},
		{"AppendMessage too deep", func(ctx context.Context, c testClients) error {
			_, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{Scope: testScope, Message: deep}))

			return err
		}},
		{"AppendMessage text too large", func(ctx context.Context, c testClients) error {
			_, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{
				Scope: testScope, Message: &historydv1.Message{Text: big(maxMessageTextBytes)},
			}))

			return err
		}},
		{"AppendMessage image too large", func(ctx context.Context, c testClients) error {
			_, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{
				Scope: testScope, Message: &historydv1.Message{Image: big(maxImageDescriptionBytes)},
			}))

			return err
		}},
		{"Overview zero chat", func(ctx context.Context, c testClients) error {
			_, err := c.history.Overview(ctx, connect.NewRequest(&historydv1.OverviewRequest{Scope: &historydv1.Scope{TopicId: 3}}))

			return err
		}},
		{"ReadTail no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.ReadTail(ctx, connect.NewRequest(&historydv1.ReadTailRequest{}))

			return err
		}},
		{"ReadRange no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.ReadRange(ctx, connect.NewRequest(&historydv1.ReadRangeRequest{}))

			return err
		}},
		{"GetMessages no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.GetMessages(ctx, connect.NewRequest(&historydv1.GetMessagesRequest{Ids: []int64{1}}))

			return err
		}},
		{"GetMessageWindow no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.GetMessageWindow(ctx, connect.NewRequest(&historydv1.GetMessageWindowRequest{MessageId: 1}))

			return err
		}},
		{"ListReplies no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.ListReplies(ctx, connect.NewRequest(&historydv1.ListRepliesRequest{ParentId: 1}))

			return err
		}},
		{"ScanBackward no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.ScanBackward(ctx, connect.NewRequest(&historydv1.ScanBackwardRequest{}))

			return err
		}},
		{"Search no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.Search(ctx, connect.NewRequest(&historydv1.SearchRequest{Query: &historydv1.SearchQuery{Keywords: []string{"a"}}}))

			return err
		}},
		{"Search keyword too large", func(ctx context.Context, c testClients) error {
			_, err := c.history.Search(ctx, connect.NewRequest(&historydv1.SearchRequest{
				Scope: testScope, Query: &historydv1.SearchQuery{Keywords: []string{big(maxKeywordBytes)}},
			}))

			return err
		}},
		{"SetEarlierSummary no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetEarlierSummary(ctx, connect.NewRequest(&historydv1.SetEarlierSummaryRequest{
				Commit: &historydv1.SummaryCommit{Text: "s", FromSeq: 1, ThroughSeq: 1},
			}))

			return err
		}},
		{"SetEarlierSummary too large", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetEarlierSummary(ctx, connect.NewRequest(&historydv1.SetEarlierSummaryRequest{
				Scope: testScope, Commit: &historydv1.SummaryCommit{Text: big(maxSummaryBytes), FromSeq: 1, ThroughSeq: 1},
			}))

			return err
		}},
		{"SetMessageReactions zero chat", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetMessageReactions(ctx, connect.NewRequest(&historydv1.SetMessageReactionsRequest{MessageId: 1, UserId: 1, UpdateSeq: 1}))

			return err
		}},
		{"SetBotReaction no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.SetBotReaction(ctx, connect.NewRequest(&historydv1.SetBotReactionRequest{MessageId: 1}))

			return err
		}},
		{"RememberSearchURLs too many", func(ctx context.Context, c testClients) error {
			_, err := c.history.RememberSearchURLs(ctx, connect.NewRequest(&historydv1.RememberSearchURLsRequest{Scope: testScope, Urls: urls}))

			return err
		}},
		{"RememberSearchURLs URL too large", func(ctx context.Context, c testClients) error {
			_, err := c.history.RememberSearchURLs(ctx, connect.NewRequest(&historydv1.RememberSearchURLsRequest{
				Scope: testScope, Urls: []string{"https://example.com/" + big(maxURLBytes)},
			}))

			return err
		}},
		{"SearchURLs no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.SearchURLs(ctx, connect.NewRequest(&historydv1.SearchURLsRequest{}))

			return err
		}},
		{"Reset no scope", func(ctx context.Context, c testClients) error {
			_, err := c.history.Reset(ctx, connect.NewRequest(&historydv1.ResetRequest{}))

			return err
		}},
		{"ResetChat zero chat", func(ctx context.Context, c testClients) error {
			_, err := c.history.ResetChat(ctx, connect.NewRequest(&historydv1.ResetChatRequest{}))

			return err
		}},
		{"ImageSet description too large", func(ctx context.Context, c testClients) error {
			_, err := c.images.Set(ctx, connect.NewRequest(&historydv1.ImageSetRequest{
				Meta: &historydv1.ImageMeta{FileUniqueId: "u"}, Description: big(maxImageDescriptionBytes),
			}))

			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertWireError(t, tc.call(t.Context(), c), connect.CodeInvalidArgument, ReasonInvalid)
			if calls := rec.takeCalls(); len(calls) != 0 {
				t.Errorf("store called with a rejected request: %v", calls)
			}
		})
	}
}

// syncBuffer is a bytes.Buffer safe for the handler goroutines' logs.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func debugLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestHandlerErrorsContainNoContent(t *testing.T) {
	assertClean := func(t *testing.T, name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: err = nil, want a failure", name)
		}
		ce := connectError(t, err)
		if strings.Contains(ce.Error(), sentinel) || strings.Contains(ce.Message(), sentinel) {
			t.Errorf("%s: error carries content: %q", name, ce.Error())
		}
	}

	t.Run("engine errors", func(t *testing.T) {
		var logs syncBuffer
		_, c := serveMemory(t, ServiceOptions{Logger: debugLogger(&logs)})
		ctx := t.Context()
		if _, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{
			Scope: testScope, Message: &historydv1.Message{MessageId: 1, Text: sentinel},
		})); err != nil {
			t.Fatal(err)
		}
		commit := func(rev, from int64) error {
			_, err := c.history.SetEarlierSummary(ctx, connect.NewRequest(&historydv1.SetEarlierSummaryRequest{
				Scope: testScope, Commit: &historydv1.SummaryCommit{Text: sentinel, FromSeq: from, ThroughSeq: 1, Revision: rev},
			}))

			return err
		}
		assertClean(t, "stale summary", commit(999, 1))
		assertClean(t, "invalid summary", commit(0, 0))
		_, err := c.history.AppendMessage(ctx, connect.NewRequest(&historydv1.AppendMessageRequest{
			Scope: testScope, Message: &historydv1.Message{Text: sentinel + strings.Repeat("a", maxMessageTextBytes)},
		}))
		assertClean(t, "text too large", err)
		_, err = c.history.Search(ctx, connect.NewRequest(&historydv1.SearchRequest{
			Scope: testScope, Query: &historydv1.SearchQuery{Keywords: []string{sentinel + strings.Repeat("a", maxKeywordBytes)}},
		}))
		assertClean(t, "keyword too large", err)
		_, err = c.history.RememberSearchURLs(ctx, connect.NewRequest(&historydv1.RememberSearchURLsRequest{
			Scope: testScope, Urls: []string{sentinel + strings.Repeat("a", maxURLBytes)},
		}))
		assertClean(t, "URL too large", err)
		_, err = c.images.Set(ctx, connect.NewRequest(&historydv1.ImageSetRequest{
			Meta: &historydv1.ImageMeta{FileUniqueId: sentinel}, Description: sentinel + strings.Repeat("a", maxImageDescriptionBytes),
		}))
		assertClean(t, "description too large", err)
		if strings.Contains(logs.String(), sentinel) {
			t.Errorf("logs carry content:\n%s", logs.String())
		}
	})

	for _, storeErr := range []error{
		fmt.Errorf("engine exploded on %q", sentinel),
		fmt.Errorf("lost %s: %w", sentinel, state.ErrUnavailable),
		fmt.Errorf("stale %s: %w", sentinel, state.ErrStale),
	} {
		t.Run("store error "+errorKind(storeErr), func(t *testing.T) {
			var logs syncBuffer
			rec, c := serveSpy(t, debugLogger(&logs))
			rec.err = storeErr
			for _, tc := range storeCalls() {
				assertClean(t, tc.name, tc.call(t.Context(), c))
			}
			out := logs.String()
			if strings.Contains(out, sentinel) {
				t.Errorf("logs carry content:\n%s", out)
			}
			internal := ToConnectError(storeErr).Code() == connect.CodeInternal
			warned := strings.Count(out, "level=WARN")
			switch {
			case internal && warned != len(storeCalls()):
				t.Errorf("WARN lines = %d, want one per RPC (%d):\n%s", warned, len(storeCalls()), out)
			case !internal && warned != 0:
				t.Errorf("WARN lines = %d for a non-internal error:\n%s", warned, out)
			}
		})
	}
}

func errorKind(err error) string {
	switch {
	case errors.Is(err, state.ErrUnavailable):
		return "unavailable"
	case errors.Is(err, state.ErrStale):
		return "stale"
	default:
		return "internal"
	}
}

func TestInternalErrorsAreLoggedWithoutContent(t *testing.T) {
	var logs syncBuffer
	rec, c := serveSpy(t, debugLogger(&logs))
	rec.err = errors.New(sentinel)
	_, err := c.history.Overview(t.Context(), connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))
	assertWireError(t, err, connect.CodeInternal, ReasonInternal)
	out := logs.String()
	for _, want := range []string{"level=WARN", "rpc=Overview", "chat_id=-10042", "topic_id=7", "error_class=*errors.errorString"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

func TestContextErrorsKeepTheirMeaning(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code connect.Code
	}{
		{context.DeadlineExceeded, connect.CodeDeadlineExceeded},
		{context.Canceled, connect.CodeCanceled},
		{fmt.Errorf("read: %w", context.DeadlineExceeded), connect.CodeDeadlineExceeded},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			var logs syncBuffer
			rec, c := serveSpy(t, debugLogger(&logs))
			rec.err = tc.err
			for _, call := range storeCalls() {
				err := call.call(t.Context(), c)
				if err == nil {
					t.Fatalf("%s: err = nil", call.name)
				}
				if got := connectError(t, err).Code(); got != tc.code {
					t.Errorf("%s: code = %v, want %v", call.name, got, tc.code)
				}
				if back := FromConnectError(err); !errors.Is(back, tc.err) && !errors.Is(tc.err, back) {
					t.Errorf("%s: FromConnectError = %v, want %v", call.name, back, tc.err)
				}
			}
			if strings.Contains(logs.String(), "level=WARN") {
				t.Errorf("a context error was logged as internal:\n%s", logs.String())
			}
		})
	}
}
