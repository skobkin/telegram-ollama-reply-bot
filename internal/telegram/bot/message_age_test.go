package bot

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/state"

	tg "github.com/mymmrac/telego"
)

// totalCalls counts every captured Bot API request.
func (f *fakeAPIServer) totalCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.requests)
}

// dated sets the message date to age ago (negative: in the future).
func dated(update tg.Update, age time.Duration) tg.Update {
	update.Message.Date = time.Now().Add(-age).Unix()

	return update
}

const (
	oldAge   = 11 * time.Minute
	youngAge = 9 * time.Minute
)

// settingsReadCounter counts global settings reads on top of the admin store.
type settingsReadCounter struct {
	dmCatalogSpy
	reads atomic.Int32
}

func (s *settingsReadCounter) GetGlobalSettings(ctx context.Context) (adminconfig.GlobalSettings, error) {
	s.reads.Add(1)

	return s.dmCatalogSpy.GetGlobalSettings(ctx)
}

func ageSettingStore(age adminconfig.StaleMessageAge) *dmCatalogSpy {
	return &dmCatalogSpy{adminStoreStub: adminStoreStub{GlobalSettings: adminconfig.GlobalSettings{StaleMessageAge: age}}}
}

// An old message is recorded but gets no reply: the chain ends before the
// request statistics, so no handler (reply, link auto-summary, proactive
// decision) sees it, and it is counted as skipped.
func TestOldMessageRecordedButNotAnswered(t *testing.T) {
	t.Parallel()

	store := newMemoryConversationStore()
	p := newReactionTestBot(t, &dmCatalogSpy{}, store)

	p.deliver(t, dated(pipelinePrivateUpdate(7, "hello https://example.com/a"), oldAge))

	if got := mustSnapshot(t, store, state.ConversationScope{ChatID: 100500}).MessageCount; got != 1 {
		t.Fatalf("history holds %d messages, want the old one recorded", got)
	}
	if got := p.bot.stats.GeneralSnapshot().PrivateRequests; got != 0 {
		t.Fatalf("the old message reached the handlers: requests = %d", got)
	}
	if got := p.api.totalCalls(); got != 0 {
		t.Fatalf("the old message caused %d Bot API calls", got)
	}
	if got := p.bot.OldMessagesSkipped(); got != 1 {
		t.Fatalf("OldMessagesSkipped = %d, want 1", got)
	}
}

// A skipped old message is logged at INFO with its age and content-free IDs,
// so a bot that answers nothing (a clock ahead of Telegram's, a backlog after
// an outage) is visible at the default level.
func TestOldMessageSkipLoggedAtInfo(t *testing.T) {
	t.Parallel()

	logs := &gateLogRecorder{}
	p := newReactionTestBot(t, &dmCatalogSpy{}, newMemoryConversationStore())
	p.bot.logger = slog.New(logs)

	update := dated(pipelinePrivateUpdate(7, "secret words"), oldAge)
	p.deliver(t, update)

	records := logs.matching(slog.LevelInfo, "not answering old message")
	if len(records) != 1 {
		t.Fatalf("INFO skip records = %d, want 1", len(records))
	}
	r := records[0]
	if v, ok := recordAttr(r, "reason"); !ok || v.String() != "old" {
		t.Fatalf("reason = %v (present %v), want old", v, ok)
	}
	if v, ok := recordAttr(r, "age"); !ok || v.Duration() < oldAge {
		t.Fatalf("age = %v (present %v), want at least %v", v, ok, oldAge)
	}
	if v, ok := recordAttr(r, "chat_id"); !ok || v.Int64() != update.Message.Chat.ID {
		t.Fatalf("chat_id = %v (present %v), want %d", v, ok, update.Message.Chat.ID)
	}
	if v, ok := recordAttr(r, "message_id"); !ok || v.Int64() != int64(update.Message.MessageID) {
		t.Fatalf("message_id = %v (present %v), want %d", v, ok, update.Message.MessageID)
	}
	r.Attrs(func(a slog.Attr) bool {
		if strings.Contains(a.Value.String(), "secret") {
			t.Errorf("attribute %q carries the message text", a.Key)
		}

		return true
	})
}

// A backlog message younger than the age is answered.
func TestBacklogMessageYoungerThanAgeAnswered(t *testing.T) {
	t.Parallel()

	p := newReactionTestBot(t, &dmCatalogSpy{}, newMemoryConversationStore())

	p.deliver(t, dated(pipelinePrivateUpdate(7, "hello"), youngAge))

	assertAnswered(t, p)
}

func TestOldMessageAnsweredWhenOff(t *testing.T) {
	t.Parallel()

	p := newReactionTestBot(t, ageSettingStore("off"), newMemoryConversationStore())

	p.deliver(t, dated(pipelinePrivateUpdate(7, "hello"), 3*time.Hour))

	assertAnswered(t, p)
}

func TestMessageWithoutDateIsNotOld(t *testing.T) {
	t.Parallel()

	p := newReactionTestBot(t, ageSettingStore("2m"), newMemoryConversationStore())

	p.deliver(t, pipelinePrivateUpdate(7, "hello")) // Date 0

	assertAnswered(t, p)
}

func assertAnswered(t *testing.T, p *reactionTestBot) {
	t.Helper()

	if got := p.bot.stats.GeneralSnapshot().PrivateRequests; got != 1 {
		t.Fatalf("the message did not reach the handlers: requests = %d", got)
	}
	if got := p.bot.OldMessagesSkipped(); got != 0 {
		t.Fatalf("OldMessagesSkipped = %d, want 0", got)
	}
}

// Fresh commands, administrative and user-facing, are handled as before.
func TestFreshCommandHandled(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"/stats", "/start", "/help"} {
		p := newReactionTestBot(t, &dmCatalogSpy{}, newMemoryConversationStore())

		p.deliver(t, dated(pipelinePrivateUpdate(7, text), time.Second))

		if got := p.api.callCount("sendMessage") + p.api.callCount("sendRichMessage"); got == 0 {
			t.Fatalf("%s: fresh command not answered", text)
		}
	}
}

// A date far in the future is probable clock skew: logged at WARN, at most
// once per interval. A date within the age is not.
func TestFutureDateWarnsOnce(t *testing.T) {
	t.Parallel()

	const msg = "message date is in the future, check the clock"

	logs := &gateLogRecorder{}
	p := newReactionTestBot(t, &dmCatalogSpy{}, newMemoryConversationStore())
	p.bot.logger = slog.New(logs)

	p.deliver(t, dated(pipelinePrivateUpdate(7, "near"), -5*time.Minute))
	if got := len(logs.matching(slog.LevelWarn, msg)); got != 0 {
		t.Fatalf("a date within the age warned %d times", got)
	}

	for i := range 3 {
		update := dated(pipelinePrivateUpdate(7, "far"), -20*time.Minute)
		update.Message.MessageID = 20 + i
		p.deliver(t, update)
	}
	if got := len(logs.matching(slog.LevelWarn, msg)); got != 1 {
		t.Fatalf("future-date warnings = %d, want 1", got)
	}

	// With the rule off the tolerance is 10 minutes.
	logsOff := &gateLogRecorder{}
	off := newReactionTestBot(t, ageSettingStore("off"), newMemoryConversationStore())
	off.bot.logger = slog.New(logsOff)
	off.deliver(t, dated(pipelinePrivateUpdate(7, "far"), -11*time.Minute))
	if got := len(logsOff.matching(slog.LevelWarn, msg)); got != 1 {
		t.Fatalf("future-date warnings with the rule off = %d, want 1", got)
	}
}

// Old administrative messages that end before the history are dropped: no
// handler runs, nothing is recorded, and the drop is logged at INFO.
func TestOldAdminCommandDropped(t *testing.T) {
	t.Parallel()

	for _, update := range []tg.Update{
		fusedPrivate(fusedAdmin, "/stats"),
		fusedPrivate(fusedAdmin, "/reset"),
		fusedPrivate(fusedAdmin, "/admin"),
		fusedPrivate(fusedAdmin, "/cancel"),
		fusedPrivate(fusedAdmin, "/foo"),
		fusedPrivate(fusedAdmin, "/admin@test_bot"),
		fusedChatShared(777, -1001234567890),
	} {
		c := newAdminChainBot(t, config.BotConfig{AdminIDs: []int64{fusedAdmin}}, &dmCatalogSpy{})
		what := update.Message.Text
		logs := &gateLogRecorder{}
		c.bot.logger = slog.New(logs)

		c.deliver(t, dated(update, oldAge))

		// The unknown command (/foo) in particular must end here, not at the
		// unknown-command guard after the history.
		if got := len(logs.matching(slog.LevelInfo, "dropping old message")); got != 1 {
			t.Fatalf("%q: \"dropping old message\" INFO records = %d, want 1", what, got)
		}
		if got := c.history.appended.Load(); got != 0 {
			t.Fatalf("%q: old message recorded %d times", what, got)
		}
		if got := c.api.totalCalls(); got != 0 {
			t.Fatalf("%q: a handler ran (%d Bot API calls)", what, got)
		}
		if got := c.stats.GeneralSnapshot().ChatHistoryResets; got != 0 {
			t.Fatalf("%q: reset ran", what)
		}
	}
}

// The old commands that are recorded are the user commands handled after the
// history; stats and reset are handled before it.
func TestRecordedOldCommands(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"start":     true,
		"help":      true,
		"summarize": true,
		"s":         true,
		"stats":     false,
		"reset":     false,
		"Summarize": true,
		"STATS":     false,
		"foo":       false,
		"admin":     false,
	} {
		if got := isRecordedCommand(name); got != want {
			t.Errorf("isRecordedCommand(%q) = %v, want %v", name, got, want)
		}
	}
}

// Old user-facing commands and commands for other bots are recorded like any
// message but not handled.
func TestOldUserCommandRecordedNotHandled(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"/start", "/help", "/summarize https://example.com/a", "/s", "/cmd@otherbot"} {
		c := newAdminChainBot(t, config.BotConfig{AdminIDs: []int64{fusedAdmin}}, &dmCatalogSpy{})

		c.deliver(t, dated(fusedPrivate(fusedAdmin, text), oldAge))

		if got := c.history.appended.Load(); got != 1 {
			t.Fatalf("%q: appended %d times, want 1", text, got)
		}
		if got := c.api.totalCalls(); got != 0 {
			t.Fatalf("%q: a handler ran (%d Bot API calls)", text, got)
		}
		if got := c.bot.OldMessagesSkipped(); got != 1 {
			t.Fatalf("%q: OldMessagesSkipped = %d, want 1", text, got)
		}
	}
}

// An old reply to a pending admin prompt is dropped: not consumed as input
// and not recorded; the prompt stays armed.
func TestOldAdminInputDropped(t *testing.T) {
	t.Parallel()

	spy := &dmCatalogSpy{}
	c := newAdminChainBot(t, config.BotConfig{AdminIDs: []int64{fusedAdmin}}, spy)
	c.deliver(t, fusedPrivate(fusedAdmin, "/admin"))
	c.tap(t, core.VerbGlobalSet)
	c.tap(t, core.VerbField, "lg")
	c.tap(t, core.VerbString, "lg")
	pending := c.manager.Session(fusedAdmin).Pending
	if pending == nil || pending.PromptMsgID == 0 {
		t.Fatal("pending input must be armed and correlated")
	}
	calls := c.api.totalCalls()

	c.deliver(t, dated(fusedReply("Русский", fusedBotMessage(pending.PromptMsgID, core.AdminInputMarker+" — Language")), oldAge))

	if got := spy.writes.Load(); got != 0 {
		t.Fatalf("the old reply was consumed as input: %d writes", got)
	}
	if got := c.history.appended.Load(); got != 0 {
		t.Fatalf("the old reply was recorded %d times", got)
	}
	if got := c.api.totalCalls(); got != calls {
		t.Fatalf("the old reply caused %d Bot API calls", got-calls)
	}
	if still := c.manager.Session(fusedAdmin).Pending; still == nil || still.PromptMsgID != pending.PromptMsgID {
		t.Fatal("the pending prompt did not survive the old reply")
	}
}

// An admin's old ordinary reply (to a rich bot answer, no prompt pending) is
// conversation: recorded, not answered.
func TestOldAdminOrdinaryReplyRecorded(t *testing.T) {
	t.Parallel()

	c := newAdminChainBot(t, config.BotConfig{AdminIDs: []int64{fusedAdmin}}, &dmCatalogSpy{})
	rich := tg.Message{
		MessageID:   80,
		Chat:        tg.Chat{ID: 100500, Type: tg.ChatTypePrivate},
		From:        &tg.User{ID: fusedBotID, IsBot: true},
		RichMessage: &tg.RichMessage{Blocks: []tg.RichBlock{}},
	}

	c.deliver(t, dated(fusedReply("thanks", rich), oldAge))

	if got := c.history.appended.Load(); got != 1 {
		t.Fatalf("appended %d times, want 1", got)
	}
	if got := c.stats.GeneralSnapshot().PrivateRequests; got != 0 {
		t.Fatalf("the old reply reached the handlers: requests = %d", got)
	}
	if got := c.api.totalCalls(); got != 0 {
		t.Fatalf("the old reply caused %d Bot API calls", got)
	}
}

// The age is read once per update, in dropStaleCommand; answerableMessage
// uses the resolved value.
func TestOldMessageSettingResolvedOnce(t *testing.T) {
	t.Parallel()

	store := &settingsReadCounter{}
	p := newReactionTestBot(t, store, newMemoryConversationStore())

	for i, text := range []string{"hello", "/start"} {
		update := dated(pipelinePrivateUpdate(7, text), oldAge)
		update.Message.MessageID = 30 + i
		before := store.reads.Load()

		p.deliver(t, update)

		if got := store.reads.Load() - before; got != 1 {
			t.Fatalf("%q: %d settings reads, want 1", text, got)
		}
	}
	if got := p.bot.OldMessagesSkipped(); got != 2 {
		t.Fatalf("OldMessagesSkipped = %d, want 2", got)
	}
}
