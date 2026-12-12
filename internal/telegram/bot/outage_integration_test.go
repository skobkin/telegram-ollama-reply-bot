package bot

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/state/outbox"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/support/markdown"
	"telegram-ollama-reply-bot/internal/tooluse"

	tg "github.com/mymmrac/telego"
)

// The end-to-end outage test (docs/specs/history_service_integration.md
// §3–§7): a real historyd server and client, the availability monitor, the
// write outbox, Bot.Run with telego long polling against a fake Bot API, and
// the real middleware chain and turn pipeline over a stub model.

const (
	outageDaemonToken = "outage-test-token-0123456789abcdef"
	outageChatID      = -100999
	// outageWait bounds every wait for an asynchronous outcome.
	outageWait = 5 * time.Second
	// outageQuiet is how long a negative outcome is watched for.
	outageQuiet = 150 * time.Millisecond
	// outageReminderID is the Telegram ID of the static reminder delivered
	// during the outage.
	outageReminderID = 700
)

var outageScope = state.ConversationScope{ChatID: outageChatID}

type daemonMode int32

const (
	daemonServing daemonMode = iota
	// daemonStalling holds every request until the client gives up.
	daemonStalling
	// daemonRefusing answers every request with 503.
	daemonRefusing
)

// outageDaemon is a real historyd server on one httptest listener for the
// whole test. It can stall, refuse and serve again, and restart as a new
// instance (new epoch, empty stores).
type outageDaemon struct {
	url     string
	mode    atomic.Int32
	handler atomic.Pointer[http.Handler]
	stores  atomic.Pointer[memory.Stores]
}

func newOutageDaemon(t *testing.T) *outageDaemon {
	t.Helper()

	d := &outageDaemon{}
	d.restart(t)
	server := httptest.NewServer(d)
	t.Cleanup(server.Close)
	d.url = server.URL

	return d
}

// restart replaces the daemon with a new instance: new epoch, empty stores.
func (d *outageDaemon) restart(t *testing.T) {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	stores := memory.New(memory.Config{}, logger)
	service := historyd.NewService(stores.Conversations(), stores.Images(), historyd.ServiceOptions{
		BuildVersion: "outage-test-build",
		Logger:       logger,
	})
	server, err := historyd.NewServer(service, historyd.ServerConfig{Token: outageDaemonToken, Logger: logger})
	if err != nil {
		t.Fatalf("create historyd server: %v", err)
	}
	handler := server.Handler()
	d.stores.Store(stores)
	d.handler.Store(&handler)
}

func (d *outageDaemon) set(mode daemonMode) { d.mode.Store(int32(mode)) }

func (d *outageDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch daemonMode(d.mode.Load()) {
	case daemonStalling:
		// The server notices the client giving up only once the body is
		// read; the timer keeps a missed disconnect from blocking Close.
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(outageWait):
		}

		return
	case daemonRefusing:
		w.WriteHeader(http.StatusServiceUnavailable)

		return
	case daemonServing:
	}
	(*d.handler.Load()).ServeHTTP(w, r)
}

// stored is what the running daemon instance holds for the test chat, read
// from its stores directly.
func (d *outageDaemon) stored(t *testing.T) []state.Message {
	t.Helper()

	return mustSnapshot(t, d.stores.Load().Conversations(), outageScope).Messages
}

// outageTelegram is the fake Bot API: sends are recorded by fakeAPIServer,
// and getUpdates hands out the fed updates the way Telegram does, until a
// later call's offset confirms them.
type outageTelegram struct {
	sends  *fakeAPIServer
	server *httptest.Server

	mu sync.Mutex
	// queue holds the fed updates not yet confirmed.
	queue []tg.Update
	// offset is the highest offset a getUpdates call asked for.
	offset int
	// handedOut is the highest update ID a getUpdates call returned.
	handedOut int
	fed       chan struct{}
}

func newOutageTelegram(t *testing.T) *outageTelegram {
	t.Helper()

	f := &outageTelegram{sends: newFakeAPIServer(t), fed: make(chan struct{}, 1)}
	sends := f.sends.server.Config.Handler
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getUpdates") {
			f.getUpdates(w, r)

			return
		}
		sends.ServeHTTP(w, r)
	}))
	t.Cleanup(f.server.Close)

	return f
}

// feed makes the updates available to the next getUpdates call, all under one
// lock, so a waiting getUpdates sees them as one batch.
func (f *outageTelegram) feed(updates ...tg.Update) {
	f.mu.Lock()
	f.queue = append(f.queue, updates...)
	f.mu.Unlock()

	select {
	case f.fed <- struct{}{}:
	default:
	}
}

// getUpdates answers with the unconfirmed updates, holding an empty answer
// briefly as a long poll does.
func (f *outageTelegram) getUpdates(w http.ResponseWriter, r *http.Request) {
	var params struct {
		Offset int `json:"offset"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &params)

	f.mu.Lock()
	f.offset = max(f.offset, params.Offset)
	f.queue = slices.DeleteFunc(f.queue, func(u tg.Update) bool { return u.UpdateID < params.Offset })
	f.mu.Unlock()

	hold := time.NewTimer(50 * time.Millisecond)
	defer hold.Stop()
	for {
		f.mu.Lock()
		batch := slices.Clone(f.queue)
		if len(batch) > 0 {
			f.handedOut = max(f.handedOut, batch[len(batch)-1].UpdateID)
		}
		f.mu.Unlock()
		if len(batch) > 0 {
			writeUpdates(w, batch)

			return
		}
		select {
		case <-f.fed:
		case <-hold.C:
			writeUpdates(w, nil)

			return
		case <-r.Context().Done():
			return
		}
	}
}

func writeUpdates(w http.ResponseWriter, updates []tg.Update) {
	if updates == nil {
		updates = []tg.Update{}
	}
	result, _ := json.Marshal(updates)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true,"result":` + string(result) + `}`))
}

// confirmedThrough is the highest update ID a getUpdates offset confirmed.
func (f *outageTelegram) confirmedThrough() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.offset - 1
}

func (f *outageTelegram) handedOutThrough() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.handedOut
}

// repliesTo counts the delivered messages that reply to messageID, on both
// send paths.
func (f *outageTelegram) repliesTo(messageID int) int {
	f.sends.mu.Lock()
	defer f.sends.mu.Unlock()

	count := 0
	for _, request := range f.sends.requests {
		if request.Method != "sendMessage" && request.Method != "sendRichMessage" {
			continue
		}
		var payload struct {
			ReplyParameters *struct {
				MessageID int `json:"message_id"`
			} `json:"reply_parameters"`
		}
		if json.Unmarshal([]byte(request.Body), &payload) == nil &&
			payload.ReplyParameters != nil && payload.ReplyParameters.MessageID == messageID {
			count++
		}
	}

	return count
}

// outageHarness is the bot wired as internal/app wires the remote backend.
type outageHarness struct {
	daemon   *outageDaemon
	telegram *outageTelegram
	bot      *Bot
	llm      *turnStubLLM
	box      *outbox.Outbox
	settings *gatedSettingsStore
	logs     *gateLogRecorder
	cancel   context.CancelFunc
	// runDone is closed when Run has returned runErr.
	runDone chan struct{}
	runErr  error
}

func newOutageHarness(t *testing.T) *outageHarness {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	h := &outageHarness{
		daemon:   newOutageDaemon(t),
		telegram: newOutageTelegram(t),
		settings: &gatedSettingsStore{countingSettingsStore: &countingSettingsStore{}},
		logs:     &gateLogRecorder{},
		runDone:  make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel

	client, err := historyd.NewClient(historyd.ClientConfig{
		BaseURL: h.daemon.url,
		Token:   outageDaemonToken,
		Timeout: 500 * time.Millisecond,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	monitor := historyd.NewMonitor(historyd.MonitorConfig{
		Client:    client,
		Initial:   state.AvailabilityStatus{State: state.Available, Since: time.Now()},
		Logger:    logger,
		Intervals: historyd.MonitorIntervals{Health: 20 * time.Millisecond, Recovery: 20 * time.Millisecond},
	})
	h.box = outbox.New(outbox.Config{
		Store:      client.Conversations(),
		Source:     monitor,
		NotApplied: historyd.NotSent,
		Logger:     logger,
	})
	monitor.Start(ctx)
	h.box.Start(ctx)

	h.bot, h.llm = newOutageBot(ctx, t, h.telegram.server.URL, h.box, client.Images(), h.settings, slog.New(h.logs))
	h.bot.SetAvailability(h.box)
	h.box.SetOnCommitted(h.bot.OnHistoryCommitted)

	go func() {
		h.runErr = h.bot.Run()
		close(h.runDone)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.runDone:
		case <-time.After(outageWait):
			t.Error("Run did not return at cleanup")
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
		defer closeCancel()
		h.box.Close(closeCtx)
		monitor.Stop()
		client.Close()
	})

	return h
}

// gatedSettingsStore can hold the next chat settings read. Only the handler's
// chat config resolution reads chat settings, after the ingress append and
// before the turn reads its history.
type gatedSettingsStore struct {
	*countingSettingsStore

	mu      sync.Mutex
	hold    chan struct{}
	entered chan struct{}
}

// holdNextChatRead makes the next GetChatSettings close entered and wait
// until release is closed.
func (s *gatedSettingsStore) holdNextChatRead() (entered <-chan struct{}, release chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.hold, s.entered = make(chan struct{}), make(chan struct{})

	return s.entered, s.hold
}

func (s *gatedSettingsStore) GetChatSettings(ctx context.Context, chatID int64) (adminconfig.ChatSettings, bool, error) {
	s.mu.Lock()
	hold, entered := s.hold, s.entered
	s.hold, s.entered = nil, nil
	s.mu.Unlock()

	if hold != nil {
		close(entered)
		<-hold
	}

	return s.countingSettingsStore.GetChatSettings(ctx, chatID)
}

// newOutageBot is the bot over history, with an answering stub model.
func newOutageBot(ctx context.Context, t *testing.T, apiURL string, history state.ConversationStore, images state.ImageStore,
	settings *gatedSettingsStore, logger *slog.Logger,
) (*Bot, *turnStubLLM) {
	t.Helper()

	api, err := tg.NewBot("1:"+strings.Repeat("A", 35), tg.WithAPIServer(apiURL), tg.WithDiscardLogger())
	if err != nil {
		t.Fatalf("NewBot: %v", err)
	}
	interactiveConfig(&settings.adminStoreStub)

	b := &Bot{
		ctx:        ctx,
		api:        api,
		logger:     logger,
		cfg:        config.BotConfig{AdminIDs: []int64{7}},
		history:    history,
		imageCache: images,
		stats:      statistics.NewCollector(statistics.Config{}),
		admin:      adminconfig.NewService(settings, nil, nil),
		sanitizer:  markdown.NewTgMarkdownV2Sanitizer(),
	}
	b.SetIdentity(&tg.BotFullInfo{ID: testBotID.ID, IsBot: true, FirstName: testBotID.FirstName, Username: testBotID.Username})
	b.replyCtx = llmcontext.NewReplyBuilder(history, b.hydrateMessagesWithImageDescriptions)
	model := &turnStubLLM{}
	b.tools = tooluse.New(model, history, nil, nil, apiActionSender{api: api}, nil, slog.New(slog.DiscardHandler),
		tooluse.Config{BotIdentity: tooluse.BotIdentity{UserID: testBotID.ID, Name: testBotID.FirstName, Username: testBotID.Username}},
	)

	return b, model
}

// outageMention is a group message mentioning the bot, dated date.
func outageMention(updateID, messageID int, date time.Time) tg.Update {
	return tg.Update{UpdateID: updateID, Message: &tg.Message{
		MessageID: messageID,
		Date:      date.Unix(),
		Chat:      tg.Chat{ID: outageChatID, Type: tg.ChatTypeSupergroup, Title: "Test Group"},
		Text:      "@testbot what now?",
		From:      &tg.User{ID: 21, FirstName: "Alice"},
		Entities:  []tg.MessageEntity{{Type: tg.EntityTypeMention, Offset: 0, Length: 8}},
	}}
}

// position is the index of the user (isMe false) or bot message with id in
// messages, or -1.
func position(messages []state.Message, id int, isMe bool) int {
	return slices.IndexFunc(messages, func(m state.Message) bool { return m.MessageID == id && m.IsMe == isMe })
}

// botMessageIDs lists the IDs of the bot's messages in order.
func botMessageIDs(messages []state.Message) []int {
	var ids []int
	for _, m := range messages {
		if m.IsMe {
			ids = append(ids, m.MessageID)
		}
	}

	return ids
}

func (h *outageHarness) setModelGate(gate chan struct{}) {
	h.llm.mu.Lock()
	h.llm.gate = gate
	h.llm.mu.Unlock()
}

// waitPaused waits until the outbox is unavailable and the gate has closed
// for the closures-th time.
func (h *outageHarness) waitPaused(t *testing.T, closures int64) {
	t.Helper()

	waitForCondition(t, outageWait, "the gate closes", func() bool {
		stats := h.bot.GateStats()

		return h.box.Status().State != state.Available && stats.Closures == closures && !stats.ClosedSince.IsZero()
	})
}

// requireQuiet fails when cond turns false within outageQuiet.
func requireQuiet(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(outageQuiet)
	for time.Now().Before(deadline) {
		if !cond() {
			t.Fatalf("%s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOutageEndToEnd(t *testing.T) {
	h := newOutageHarness(t)

	// The bot's reply to the first mention, as the daemon stored it, and the
	// reply to the second one, which the outage queues: the IDs the fake Bot
	// API assigned to those sends.
	//
	// The steps share this state and one harness and build on each other, so
	// a failed step ends the test instead of cascading into misleading
	// failures below it.
	var firstReplyID, queuedReplyID int

	if !t.Run("serving: a fresh mention is recorded and answered", func(t *testing.T) {
		h.telegram.feed(outageMention(1, 10, time.Now()))

		waitForCondition(t, outageWait, "the reply is recorded", func() bool {
			return len(botMessageIDs(h.daemon.stored(t))) == 1
		})
		if got := h.telegram.repliesTo(10); got != 1 {
			t.Fatalf("replies to the mention = %d, want 1", got)
		}
		stored := h.daemon.stored(t)
		firstReplyID = botMessageIDs(stored)[0]
		if position(stored, 10, false) > position(stored, firstReplyID, true) {
			t.Fatalf("the mention is stored after its reply: %+v", stored)
		}
	}) {
		return
	}

	if !t.Run("the daemon stalls under a turn", func(t *testing.T) {
		release := make(chan struct{})
		h.setModelGate(release)
		builds := h.llm.buildCount()
		h.telegram.feed(outageMention(2, 20, time.Now()))

		waitForCondition(t, outageWait, "the turn reaches the model", func() bool {
			return position(h.daemon.stored(t), 20, false) >= 0 && h.llm.buildCount() > builds
		})
		h.daemon.set(daemonStalling)
		h.waitPaused(t, 1)

		close(release)
		h.setModelGate(nil)

		// The reply was built from one complete history, read before the
		// outage, so it is delivered; the bot message is queued in the outbox
		// (spec §3, §6: "bot messages sent as the daemon went away").
		waitForCondition(t, outageWait, "the reply is queued", func() bool {
			return h.box.QueueStats().Queued == 1
		})
		if got := h.telegram.repliesTo(20); got != 1 {
			t.Fatalf("replies to the mention = %d, want 1", got)
		}
		// The last ID the fake assigned is this reply's only if nothing else
		// was sent in between; the firstReplyID+1 check below guards that.
		queuedReplyID = int(h.telegram.sends.nextMessageID.Load())
		if queuedReplyID != firstReplyID+1 {
			t.Fatalf("queued reply ID = %d, want %d (the send after the first reply)", queuedReplyID, firstReplyID+1)
		}
		if ids := botMessageIDs(h.daemon.stored(t)); !slices.Equal(ids, []int{firstReplyID}) {
			t.Fatalf("bot messages in the daemon = %v, want only the first reply", ids)
		}
		if got := h.box.Status().State; got != state.Unavailable {
			t.Fatalf("outbox status = %v, want unavailable", got)
		}
	}) {
		return
	}

	if !t.Run("a static reminder during the outage is queued", func(t *testing.T) {
		h.bot.RecordBotMessage(context.Background(), outageScope, state.Message{Text: "static reminder", MessageID: outageReminderID})

		if stats := h.box.QueueStats(); stats.Depth != 2 || stats.Queued != 2 {
			t.Fatalf("outbox = %+v, want the reply and the reminder queued", stats)
		}
		if position(h.daemon.stored(t), outageReminderID, true) >= 0 {
			t.Fatal("the reminder reached the stalled daemon")
		}
	}) {
		return
	}

	if !t.Run("updates during the outage are not consumed", func(t *testing.T) {
		// One call: fed one at a time, a waiting getUpdates could answer with
		// update 3 alone, and telego, blocked handing it to the paused gate,
		// would never fetch update 4.
		h.telegram.feed(
			outageMention(3, 30, time.Now().Add(-11*time.Minute)),
			outageMention(4, 31, time.Now().Add(-2*time.Minute)),
		)

		// telego fetched the batch and blocks handing over its first update.
		waitForCondition(t, outageWait, "telego fetches the backlog", func() bool {
			return h.telegram.handedOutThrough() == 4
		})
		requireQuiet(t, "the gate took an update while paused", func() bool {
			// A delivered update would have been appended through the outbox.
			// telego confirms an update with the next getUpdates offset once
			// it has handed the update over, and the gate holds update 3
			// (the first of the backlog) back, so nothing past update 2 may
			// be confirmed.
			return h.box.QueueStats().Queued == 2 && h.bot.GateStats().CatchUpUpdates == 0 &&
				h.telegram.confirmedThrough() < 3
		})
	}) {
		return
	}

	if !t.Run("the daemon serves again", func(t *testing.T) {
		h.daemon.set(daemonServing)

		waitForCondition(t, outageWait, "the backlog is answered", func() bool {
			return h.telegram.repliesTo(31) == 1
		})
		if stats := h.box.QueueStats(); stats.Flushed != 2 || stats.Depth != 0 || stats.Lost != 0 || stats.Dropped != 0 {
			t.Fatalf("outbox = %+v, want both entries flushed", stats)
		}
		if got := h.bot.OldMessagesSkipped(); got != 1 {
			t.Fatalf("old messages skipped = %d, want 1", got)
		}

		h.telegram.feed(outageMention(5, 32, time.Now()))
		waitForCondition(t, outageWait, "the fresh mention is answered", func() bool {
			return h.telegram.repliesTo(32) == 1
		})
		if got := h.telegram.repliesTo(30); got != 0 {
			t.Fatalf("replies to the old message = %d, want 0", got)
		}

		stored := h.daemon.stored(t)
		order := []int{
			position(stored, 20, false),
			position(stored, queuedReplyID, true),
			position(stored, outageReminderID, true),
			position(stored, 30, false),
			position(stored, 31, false),
			position(stored, 32, false),
		}
		if slices.Contains(order, -1) || !slices.IsSorted(order) {
			t.Fatalf("stored order = %v (queued reply %d), want the outbox flushed first, then the backlog in feed order: %+v",
				order, queuedReplyID, stored)
		}

		stats := h.bot.GateStats()
		if stats.Closures != 1 || !stats.ClosedSince.IsZero() || stats.CatchUpUpdates < 2 {
			t.Fatalf("gate stats = %+v, want one closure, open, the backlog caught up one at a time", stats)
		}
	}) {
		return
	}

	t.Run("shutdown while paused", func(t *testing.T) {
		h.daemon.set(daemonRefusing)
		h.waitPaused(t, 2)

		// Run returns only when telego's update channel, the gate's output,
		// has closed: a gate paused on the unavailable store must still end
		// at the cancellation, closing its output, or shutdown would hang.
		h.cancel()
		select {
		case <-h.runDone:
			if h.runErr != nil {
				t.Fatalf("Run = %v, want nil", h.runErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not return within 2 s of the cancellation")
		}
	})
}

// A daemon that comes back as a new instance takes the outbox first, then
// the backlog; the history before the restart is gone.
func TestOutageEndToEndDaemonRestart(t *testing.T) {
	h := newOutageHarness(t)

	h.telegram.feed(outageMention(1, 10, time.Now()))
	waitForCondition(t, outageWait, "the first reply", func() bool { return h.telegram.repliesTo(10) == 1 })

	h.daemon.set(daemonRefusing)
	h.waitPaused(t, 1)
	h.bot.RecordBotMessage(context.Background(), outageScope, state.Message{Text: "static reminder", MessageID: outageReminderID})
	h.telegram.feed(outageMention(2, 20, time.Now().Add(-2*time.Minute)))
	waitForCondition(t, outageWait, "telego fetches the backlog", func() bool {
		return h.telegram.handedOutThrough() == 2
	})

	h.daemon.restart(t)
	h.daemon.set(daemonServing)

	waitForCondition(t, outageWait, "the backlog is answered", func() bool { return h.telegram.repliesTo(20) == 1 })
	stored := h.daemon.stored(t)
	if position(stored, 10, false) >= 0 {
		t.Fatalf("the restarted daemon holds history from before: %+v", stored)
	}
	reminder, backlog := position(stored, outageReminderID, true), position(stored, 20, false)
	if reminder < 0 || backlog < 0 || reminder > backlog {
		t.Fatalf("reminder at %d, backlog at %d, want the reminder first: %+v", reminder, backlog, stored)
	}
}

// A turn whose history is not read yet when the daemon goes away fails
// closed: the message is recorded, but nothing is answered from partial
// history and no bot message is recorded, then or after the recovery.
func TestOutageEndToEndBeforeContextRead(t *testing.T) {
	h := newOutageHarness(t)

	entered, release := h.settings.holdNextChatRead()
	h.telegram.feed(outageMention(1, 10, time.Now()))
	select {
	case <-entered:
	case <-time.After(outageWait):
		t.Fatal("the handler did not reach its chat config")
	}
	if position(h.daemon.stored(t), 10, false) < 0 {
		t.Fatal("the mention was not recorded before the handler ran")
	}

	h.daemon.set(daemonStalling)
	h.waitPaused(t, 1)
	close(release)

	waitForCondition(t, outageWait, "the turn fails closed", func() bool {
		return len(h.logs.matching(slog.LevelError, "cannot read history for turn")) == 1
	})
	if got := h.telegram.repliesTo(10); got != 0 {
		t.Fatalf("replies = %d, want none", got)
	}
	if got := h.llm.buildCount(); got != 0 {
		t.Fatalf("model builds = %d, want none", got)
	}
	if stats := h.box.QueueStats(); stats.Queued != 0 {
		t.Fatalf("outbox = %+v, want no bot message queued", stats)
	}

	h.daemon.set(daemonServing)
	waitForCondition(t, outageWait, "the gate reopens", func() bool {
		return h.box.Status().State == state.Available && h.bot.GateStats().ClosedSince.IsZero()
	})
	stored := h.daemon.stored(t)
	if ids := botMessageIDs(stored); len(ids) != 0 || position(stored, 10, false) < 0 {
		t.Fatalf("stored = %+v, want the mention and no bot message", stored)
	}
	if got := h.telegram.repliesTo(10); got != 0 {
		t.Fatalf("replies = %d, want none", got)
	}
}
