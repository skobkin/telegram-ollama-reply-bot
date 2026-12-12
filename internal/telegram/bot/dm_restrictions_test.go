package bot

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/statistics"

	tg "github.com/mymmrac/telego"
	th "github.com/mymmrac/telego/telegohandler"
)

// dmHistorySpy counts history appends without storing anything.
type dmHistorySpy struct {
	appended atomic.Int32

	// appendErr, when set, makes AppendMessage fail (after counting the call).
	appendErr error

	reactionMu    sync.Mutex
	reactionCalls int
	lastReaction  reactionRecord
	// reactionFound is what SetMessageReactions reports; false by default so
	// every reaction counts as unmapped unless a test opts in.
	reactionFound bool
}

// reactionRecord captures one SetMessageReactions call.
type reactionRecord struct {
	chatID    int64
	messageID int
	userID    int64
	updateSeq int64
	reactions []state.Reaction
}

func (s *dmHistorySpy) AppendMessage(context.Context, state.ConversationScope, state.Message) (state.AppendResult, error) {
	s.appended.Add(1)
	if s.appendErr != nil {
		return state.AppendResult{}, s.appendErr
	}

	return state.AppendResult{Status: state.AppendStored}, nil
}

func (s *dmHistorySpy) Overview(context.Context, state.ConversationScope) (state.Overview, error) {
	return state.Overview{}, nil
}

func (s *dmHistorySpy) ReadTail(context.Context, state.ConversationScope, state.TailQuery) (state.Tail, error) {
	return state.Tail{Messages: make([]state.Message, 0)}, nil
}

func (s *dmHistorySpy) ReadRange(context.Context, state.ConversationScope, int64, int) (state.Range, error) {
	return state.Range{Messages: make([]state.Message, 0)}, nil
}

func (s *dmHistorySpy) GetMessages(context.Context, state.ConversationScope, []int) ([]state.Message, error) {
	return make([]state.Message, 0), nil
}

func (s *dmHistorySpy) GetMessageWindow(context.Context, state.ConversationScope, int, int, int) (state.Window, error) {
	return state.Window{}, nil
}

func (s *dmHistorySpy) ListReplies(context.Context, state.ConversationScope, int, []int, int) ([]state.Message, bool, error) {
	return make([]state.Message, 0), false, nil
}

func (s *dmHistorySpy) ScanBackward(context.Context, state.ConversationScope, state.ScanFilter, int64, int) (state.ScanPage, error) {
	return state.ScanPage{Messages: make([]state.Message, 0)}, nil
}

func (s *dmHistorySpy) Search(context.Context, state.ConversationScope, state.HistorySearchQuery) (state.SearchResult, error) {
	return state.SearchResult{}, nil
}

func (s *dmHistorySpy) SetEarlierSummary(context.Context, state.ConversationScope, state.SummaryCommit) error {
	return state.ErrStale
}
func (s *dmHistorySpy) Reset(context.Context, state.ConversationScope) error { return nil }
func (s *dmHistorySpy) ResetChat(context.Context, int64) error               { return nil }

func (s *dmHistorySpy) Stats(context.Context) (state.ConversationStats, error) {
	return state.ConversationStats{}, nil
}

func (s *dmHistorySpy) RememberSearchURLs(context.Context, state.ConversationScope, []string) error {
	return nil
}
func (s *dmHistorySpy) SearchURLs(context.Context, state.ConversationScope) ([]string, error) {
	return nil, nil
}

func (s *dmHistorySpy) SetMessageReactions(_ context.Context, chatID int64, messageID int, userID int64, updateSeq int64, reactions []state.Reaction) (state.ReactionResult, error) {
	s.reactionMu.Lock()
	defer s.reactionMu.Unlock()

	s.reactionCalls++
	s.lastReaction = reactionRecord{chatID: chatID, messageID: messageID, userID: userID, updateSeq: updateSeq, reactions: reactions}
	if s.reactionFound {
		return state.ReactionResult{Status: state.ReactionApplied}, nil
	}

	return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
}

func (s *dmHistorySpy) SetBotReaction(context.Context, state.ConversationScope, int, state.Reaction) (state.ReactionResult, error) {
	return state.ReactionResult{Status: state.ReactionTargetMissing}, nil
}

func (s *dmHistorySpy) reactionCallCount() int {
	s.reactionMu.Lock()
	defer s.reactionMu.Unlock()

	return s.reactionCalls
}

func (s *dmHistorySpy) lastReactionCall() reactionRecord {
	s.reactionMu.Lock()
	defer s.reactionMu.Unlock()

	return s.lastReaction
}

// dmCatalogSpy counts catalog upserts on top of the shared admin store stub.
type dmCatalogSpy struct {
	adminStoreStub
	upserts atomic.Int32
}

func (s *dmCatalogSpy) UpsertChatCatalog(context.Context, adminconfig.ChatCatalogEntry) error {
	s.upserts.Add(1)

	return nil
}

// GetAccessPolicy isolates these tests from the access layer: the DM gate is
// the concern here, so the chain must pass the access gate unconditionally.
func (s *dmCatalogSpy) GetAccessPolicy(context.Context) (adminconfig.AccessPolicy, error) {
	return adminconfig.AccessPolicyAllowAll, nil
}

// runDMGateChain pushes one update through the REAL registerRoutes pipeline
// (request logger → DM gate → catalog → access gate → admin routes → command
// guards → history → stats → handlers) and reports which side effects fired.
// "Reached" means the update made it past every gate into the ephemeral-state
// middlewares — the DM-gate ordering concern — observed via the history spy
// (the conversational catch-all terminates the chain, so a trailing marker
// handler would never fire). The base group is driven synchronously via
// HandleUpdate: BotHandler.Start dispatches updates in goroutines and returns
// on channel close, which would race the completion checks.
func runDMGateChain(t *testing.T, cfg config.BotConfig, update tg.Update) (reached bool, history *dmHistorySpy, stats *statistics.Collector, catalog *dmCatalogSpy) {
	t.Helper()

	history = &dmHistorySpy{}
	reached, stats, catalog = runDMGateChainWith(t, cfg, update, history)

	return reached, history, stats, catalog
}

// runDMGateChainWith is runDMGateChain with a caller-prepared history spy.
func runDMGateChainWith(t *testing.T, cfg config.BotConfig, update tg.Update, history *dmHistorySpy) (reached bool, stats *statistics.Collector, catalog *dmCatalogSpy) {
	t.Helper()

	bh, err := th.NewBotHandler(nil, make(chan tg.Update))
	if err != nil {
		t.Fatalf("NewBotHandler: %v", err)
	}

	stats = statistics.NewCollector(statistics.Config{})
	catalog = &dmCatalogSpy{}

	testBot := &Bot{
		ctx:     context.Background(),
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		cfg:     cfg,
		history: history,
		stats:   stats,
		admin:   adminconfig.NewService(catalog, nil, nil),
	}
	testBot.registerRoutes(bh)

	if err := bh.BaseGroup().HandleUpdate(context.Background(), nil, update); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}

	reached = history.appended.Load() > 0

	return reached, stats, catalog
}

func dmPrivateUpdate(fromID int64, text string) tg.Update {
	message := &tg.Message{
		MessageID: 11,
		Chat:      tg.Chat{ID: 100500, Type: tg.ChatTypePrivate},
		Text:      text,
	}
	if fromID != 0 {
		message.From = &tg.User{ID: fromID}
	}

	return tg.Update{UpdateID: 42, Message: message}
}

// TestDMAdminsOnlyGateFlagFalseKeepsPrivateFlow is the DM-gate contract: with
// the flag off (the default), a private message from an access-allowed chat
// flows through the whole chain — cataloged, stored, and counted. (The access
// policy itself is allow_all in this fixture; it is covered separately.)
func TestDMAdminsOnlyGateFlagFalseKeepsPrivateFlow(t *testing.T) {
	reached, history, stats, catalog := runDMGateChain(t,
		config.BotConfig{AdminIDs: []int64{7}},
		dmPrivateUpdate(2, "hello"))

	if !reached {
		t.Fatal("flag off must not stop the chain for private messages")
	}
	if got := history.appended.Load(); got != 1 {
		t.Fatalf("expected history append, got %d", got)
	}
	if got := stats.GeneralSnapshot().PrivateRequests; got != 1 {
		t.Fatalf("expected private request counter, got %d", got)
	}
	if got := catalog.upserts.Load(); got != 1 {
		t.Fatalf("expected catalog upsert, got %d", got)
	}
}

// TestDMAdminsOnlyGateAllowsAdminDM proves admins (BOT__ADMIN_IDS) keep full
// private-chat access while the restriction is enabled.
func TestDMAdminsOnlyGateAllowsAdminDM(t *testing.T) {
	reached, history, stats, catalog := runDMGateChain(t,
		config.BotConfig{AdminIDs: []int64{7}, DMAdminsOnly: true},
		dmPrivateUpdate(7, "admin hello"))

	if !reached {
		t.Fatal("admin DM must reach the handlers")
	}
	if got := history.appended.Load(); got != 1 {
		t.Fatalf("expected history append for admin DM, got %d", got)
	}
	if got := stats.GeneralSnapshot().PrivateRequests; got != 1 {
		t.Fatalf("expected private request counter for admin DM, got %d", got)
	}
	if got := catalog.upserts.Load(); got != 1 {
		t.Fatalf("expected catalog upsert for admin DM, got %d", got)
	}
}

// TestDMAdminsOnlyGateDropsNonAdminBeforeSideEffects proves the gate stops the
// chain before the catalog middleware (the first side effect) for ordinary
// non-admin private text: nothing is cataloged, stored, or counted, and no
// handler (conversation, LLM, commands) ever runs.
func TestDMAdminsOnlyGateDropsNonAdminBeforeSideEffects(t *testing.T) {
	reached, history, stats, catalog := runDMGateChain(t,
		config.BotConfig{AdminIDs: []int64{7}, DMAdminsOnly: true},
		dmPrivateUpdate(2, "hello"))

	if reached {
		t.Fatal("non-admin DM must be dropped before handlers")
	}
	if got := history.appended.Load(); got != 0 {
		t.Fatalf("denied DM must not reach history, got %d appends", got)
	}
	if got := stats.GeneralSnapshot().PrivateRequests; got != 0 {
		t.Fatalf("denied DM must not be counted, got %d", got)
	}
	if got := catalog.upserts.Load(); got != 0 {
		t.Fatalf("denied DM must not be cataloged (gate must precede catalog), got %d", got)
	}
}

// TestDMAdminsOnlyGateDropsNonAdminPhotoAndCommands covers the payload kinds
// that matter: photo posts and the dedicated commands — including /summarize,
// which would otherwise trigger an extractor fetch plus an LLM call for any
// private user. The marker handler stands in for all of them: not reached
// means zero command side effects.
func TestDMAdminsOnlyGateDropsNonAdminPhotoAndCommands(t *testing.T) {
	photoUpdate := tg.Update{UpdateID: 43, Message: &tg.Message{
		MessageID: 12,
		Chat:      tg.Chat{ID: 100500, Type: tg.ChatTypePrivate},
		From:      &tg.User{ID: 2},
		Photo:     []tg.PhotoSize{{FileID: "f", Width: 1, Height: 1}},
	}}

	messages := map[string]tg.Update{
		"photo":     photoUpdate,
		"summarize": dmPrivateUpdate(2, "/summarize https://example.com/article"),
		"stats":     dmPrivateUpdate(2, "/stats"),
		"reset":     dmPrivateUpdate(2, "/reset"),
		"start":     dmPrivateUpdate(2, "/start"),
		"help":      dmPrivateUpdate(2, "/help"),
	}

	for name, update := range messages {
		t.Run(name, func(t *testing.T) {
			reached, history, stats, catalog := runDMGateChain(t,
				config.BotConfig{AdminIDs: []int64{7}, DMAdminsOnly: true},
				update)

			if reached {
				t.Fatal("non-admin DM must be dropped before command handlers")
			}
			if got := history.appended.Load(); got != 0 {
				t.Fatalf("denied DM must not reach history, got %d appends", got)
			}
			if got := stats.GeneralSnapshot().PrivateRequests; got != 0 {
				t.Fatalf("denied DM must not be counted, got %d", got)
			}
			if got := catalog.upserts.Load(); got != 0 {
				t.Fatalf("denied DM must not be cataloged, got %d", got)
			}
		})
	}
}

// TestDMAdminsOnlyGateDropsNilSender proves the deny path is safe for private
// messages without a From user (the gate must not dereference it, and such a
// message can never prove adminship).
func TestDMAdminsOnlyGateDropsNilSender(t *testing.T) {
	reached, _, _, catalog := runDMGateChain(t,
		config.BotConfig{AdminIDs: []int64{7}, DMAdminsOnly: true},
		dmPrivateUpdate(0, "anonymous"))

	if reached {
		t.Fatal("private message without From must be dropped")
	}
	if got := catalog.upserts.Load(); got != 0 {
		t.Fatalf("denied DM must not be cataloged, got %d", got)
	}
}

// TestDMAdminsOnlyGateEmptyAdminsDropsEveryone pins the documented sharp edge:
// flag on + empty BOT__ADMIN_IDS means nobody is an admin, so ALL private
// messages (including from the would-be operator) are dropped.
func TestDMAdminsOnlyGateEmptyAdminsDropsEveryone(t *testing.T) {
	reached, history, _, _ := runDMGateChain(t,
		config.BotConfig{DMAdminsOnly: true},
		dmPrivateUpdate(7, "let me in"))

	if reached {
		t.Fatal("with empty admin list every private message must be dropped")
	}
	if got := history.appended.Load(); got != 0 {
		t.Fatalf("denied DM must not reach history, got %d appends", got)
	}
}

// TestDMAdminsOnlyGateLeavesGroupsUnchanged proves the restriction is
// DM-specific: with the flag on, group messages from non-admins keep flowing
// through the whole chain (whitelist and interactivity still apply downstream).
func TestDMAdminsOnlyGateLeavesGroupsUnchanged(t *testing.T) {
	groupUpdate := tg.Update{UpdateID: 44, Message: &tg.Message{
		MessageID: 13,
		Chat:      tg.Chat{ID: -100200, Type: tg.ChatTypeSupergroup},
		From:      &tg.User{ID: 2},
		Text:      "group hello",
	}}

	reached, history, _, catalog := runDMGateChain(t,
		config.BotConfig{AdminIDs: []int64{7}, DMAdminsOnly: true},
		groupUpdate)

	if !reached {
		t.Fatal("group messages must not be affected by the DM restriction")
	}
	if got := history.appended.Load(); got != 1 {
		t.Fatalf("expected history append for group message, got %d", got)
	}
	if got := catalog.upserts.Load(); got != 1 {
		t.Fatalf("expected catalog upsert for group message, got %d", got)
	}
}
