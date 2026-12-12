package bot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"
)

// pollingCallerFunc hands getUpdates to the test and accepts everything else.
type pollingCallerFunc func(ctx context.Context) (*ta.Response, error)

func (f pollingCallerFunc) Call(ctx context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
	if strings.HasSuffix(url, "/getUpdates") {
		return f(ctx)
	}

	return &ta.Response{Ok: true, Result: []byte(`true`)}, nil
}

// callRecorder notes every Bot API method and whether it was given a deadline.
type callRecorder struct {
	mu      sync.Mutex
	bounded map[string]bool
}

func (r *callRecorder) Call(ctx context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
	_, bounded := ctx.Deadline()
	r.mu.Lock()
	if r.bounded == nil {
		r.bounded = map[string]bool{}
	}
	r.bounded[url[strings.LastIndex(url, "/")+1:]] = bounded
	r.mu.Unlock()

	return pollingCallerFunc(stopPolling).Call(ctx, url, data)
}

func stopPolling(context.Context) (*ta.Response, error) { return nil, context.Canceled }

// commandMenuSpy is an admin UI that notes how the menu sync was called.
type commandMenuSpy struct{ synced, bounded bool }

func (*commandMenuSpy) RegisterRoutes(*th.BotHandler, int64, th.Predicate) {}

func (*commandMenuSpy) IsAdminInput(tg.Message) bool { return false }

func (s *commandMenuSpy) SyncCommandMenus(ctx context.Context) {
	s.synced = true
	_, s.bounded = ctx.Deadline()
}

// newRunTestBot is a bot ready for Run, wired as internal/app leaves it.
func newRunTestBot(ctx context.Context, t *testing.T, caller ta.Caller) *Bot {
	t.Helper()

	api, err := tg.NewBot(bootTestToken, tg.WithAPICaller(caller), tg.WithDiscardLogger())
	if err != nil {
		t.Fatalf("create bot api: %v", err)
	}
	bot := &Bot{
		ctx:    ctx,
		api:    api,
		logger: reactionTestLogger(),
		stats:  statistics.NewCollector(statistics.Config{}),
	}
	bot.SetIdentity(&tg.BotFullInfo{ID: 999, IsBot: true, FirstName: "TestBot", Username: "testbot"})

	return bot
}

func runBot(ctx context.Context, t *testing.T, polls pollingCallerFunc) <-chan error {
	t.Helper()

	bot := newRunTestBot(ctx, t, polls)

	done := make(chan error, 1)
	go func() { done <- bot.Run() }()

	return done
}

func awaitRun(t *testing.T, done <-chan error) error {
	t.Helper()

	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")

		return nil
	}
}

// The identity was verified at startup; a second getMe is one more request
// that can fail and end the process.
func TestRunDoesNotAskForTheIdentityAgain(t *testing.T) {
	calls := &callRecorder{}
	bot := newRunTestBot(context.Background(), t, calls)

	done := make(chan error, 1)
	go func() { done <- bot.Run() }()
	if err := awaitRun(t, done); !errors.Is(err, ErrPollingStopped) {
		t.Fatalf("Run = %v, want ErrPollingStopped", err)
	}

	calls.mu.Lock()
	defer calls.mu.Unlock()
	if _, asked := calls.bounded["getMe"]; asked {
		t.Fatal("Run asked for the identity again")
	}
}

func TestRunRequiresTheIdentity(t *testing.T) {
	bot := newRunTestBot(context.Background(), t, &callRecorder{})
	bot.SetIdentity(nil)

	done := make(chan error, 1)
	go func() { done <- bot.Run() }()
	if err := awaitRun(t, done); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Run = %v, want ErrNoIdentity", err)
	}
}

// A hung proxy handshake must not stop the bot before it handles anything.
func TestRunBoundsItsStartupCalls(t *testing.T) {
	calls := &callRecorder{}
	menus := &commandMenuSpy{}
	bot := newRunTestBot(context.Background(), t, calls)
	bot.cfg.Telegram.ReadAllGroupMessages = true
	bot.SetAdminUI(menus)

	done := make(chan error, 1)
	go func() { done <- bot.Run() }()
	if err := awaitRun(t, done); !errors.Is(err, ErrPollingStopped) {
		t.Fatalf("Run = %v, want ErrPollingStopped", err)
	}

	calls.mu.Lock()
	defer calls.mu.Unlock()
	if !calls.bounded["setMySettings"] {
		t.Fatalf("setMySettings needs a deadline, calls: %v", calls.bounded)
	}
	if !menus.synced || !menus.bounded {
		t.Fatalf("the command menu sync needs a deadline: %+v", menus)
	}
}

// telego gives up polling for good on a cancellation error and closes the
// updates channel. With the application still running that leaves a deaf bot,
// which must not pass for a clean exit.
func TestRunFailsWhenPollingStopsOnItsOwn(t *testing.T) {
	done := runBot(context.Background(), t, func(context.Context) (*ta.Response, error) {
		return nil, context.Canceled
	})

	if err := awaitRun(t, done); !errors.Is(err, ErrPollingStopped) {
		t.Fatalf("Run = %v, want ErrPollingStopped", err)
	}
}

func TestRunReturnsCleanlyOnShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	polling := make(chan struct{}, 1)
	done := runBot(ctx, t, func(ctx context.Context) (*ta.Response, error) {
		select {
		case polling <- struct{}{}:
		default:
		}
		<-ctx.Done()

		return nil, ctx.Err()
	})

	select {
	case <-polling:
	case <-time.After(10 * time.Second):
		t.Fatal("polling never started")
	}
	cancel()

	if err := awaitRun(t, done); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
}
