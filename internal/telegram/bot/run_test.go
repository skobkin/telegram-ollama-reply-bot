package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

// pollingCallerFunc answers getMe and hands getUpdates to the test.
type pollingCallerFunc func(ctx context.Context) (*ta.Response, error)

func (f pollingCallerFunc) Call(ctx context.Context, url string, _ *ta.RequestData) (*ta.Response, error) {
	if strings.HasSuffix(url, "/getUpdates") {
		return f(ctx)
	}

	return &ta.Response{Ok: true, Result: []byte(`{"id":999,"is_bot":true,"first_name":"TestBot","username":"testbot"}`)}, nil
}

func runBot(ctx context.Context, t *testing.T, polls pollingCallerFunc) <-chan error {
	t.Helper()

	api, err := tg.NewBot(bootTestToken, tg.WithAPICaller(polls), tg.WithDiscardLogger())
	if err != nil {
		t.Fatalf("create bot api: %v", err)
	}
	bot := &Bot{
		ctx:    ctx,
		api:    api,
		logger: reactionTestLogger(),
		stats:  statistics.NewCollector(statistics.Config{}),
	}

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
