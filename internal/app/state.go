package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/state/outbox"
	"telegram-ollama-reply-bot/internal/support/urlredact"

	"github.com/getsentry/sentry-go"
)

// helloPolicy bounds the startup Hello to historyd. Each attempt is bounded
// by the client's timeout.
type helloPolicy struct {
	attempts int
	// backoff is the pause before the first retry, doubled for each next one.
	backoff time.Duration
}

func startupHelloPolicy() helloPolicy {
	// Two attempts: a daemon that is down starts the bot paused, so more
	// attempts would only delay intake; two still catch a bad token on a
	// running daemon.
	return helloPolicy{attempts: 2, backoff: time.Second}
}

// stateBackend is the opened history backend.
type stateBackend struct {
	// backend is config.StateBackendMemory or config.StateBackendRemote.
	backend string
	// conversations is the outbox with the remote backend.
	conversations state.ConversationStore
	images        state.ImageStore
	// availability is what the update gate follows: the outbox, or
	// state.AlwaysAvailable() for the memory backend.
	availability state.AvailabilitySource
	// monitor and outbox are nil for the memory backend. Both are running and
	// outlive the context they were opened with: the caller closes the
	// outbox, then stops the monitor, then calls close.
	monitor *historyd.Monitor
	outbox  *outbox.Outbox
	// client and epochChanges are nil for the memory backend. epochChanges
	// counts the observed daemon restarts.
	client       *historyd.Client
	epochChanges *atomic.Int64
	// close releases the client's connections; a no-op for memory.
	close func()
}

// stateHooks are the app's callbacks into the remote backend.
type stateHooks struct {
	// OnChange is the monitor's MonitorConfig.OnChange.
	OnChange func(prev, next state.AvailabilityStatus)
	// OnEpochChange runs after each observed daemon restart, after the Sentry
	// capture.
	OnEpochChange func()
	// Intervals overrides the monitor's probe intervals (tests).
	Intervals historyd.MonitorIntervals
}

// openStateStores returns the conversation history and the image description
// cache of the configured backend. With the remote one the daemon is asked
// first: a daemon that rejects the bot is an error, one that cannot be reached
// after the policy's attempts starts the backend paused (spec §2). There is no
// fallback to a local store. ctx bounds the startup Hello only: the remote
// backend's monitor and outbox run until the caller stops them, so they keep
// watching the daemon and flushing while the handlers drain after the
// shutdown signal (spec §6). On error the backend is zero.
func openStateStores(ctx context.Context, cfg *config.Config, logs *logging.Manager, policy helloPolicy, hooks stateHooks) (stateBackend, error) {
	if cfg.State.Backend == config.StateBackendMemory {
		stores := memory.New(memory.Config{
			MaxBytes:           cfg.State.MaxBytes,
			HistoryMaxBytes:    cfg.State.HistoryMaxBytes,
			HistoryStreamsMax:  cfg.State.HistoryStreamsMax,
			ImageCacheMaxBytes: cfg.State.ImageCacheMaxBytes,
			ImageCacheTTL:      cfg.State.ImageCacheTTL,
		}, logs.Logger("state/memory"))

		return stateBackend{
			backend:       config.StateBackendMemory,
			conversations: stores.Conversations(),
			images:        stores.Images(),
			availability:  state.AlwaysAvailable(),
			close:         func() {},
		}, nil
	}

	logger := logs.Logger("state/historyd")
	if len(cfg.State.IgnoredLimitVars) > 0 {
		logger.Warn("history limits are ignored with the remote backend, set them on the daemon",
			"variables", cfg.State.IgnoredLimitVars)
	}

	epochChanges := &atomic.Int64{}
	client, err := historyd.NewClient(historyd.ClientConfig{
		BaseURL: cfg.State.Remote.URL,
		Token:   cfg.State.Remote.AuthToken,
		Timeout: cfg.State.Remote.Timeout,
		Logger:  logger,
		OnEpochChange: func() {
			epochChanges.Add(1)
			sentry.CaptureMessage("historyd restarted: conversation history was reset")
			if hooks.OnEpochChange != nil {
				hooks.OnEpochChange()
			}
		},
	})
	if err != nil {
		logger.Error("historyd client initialization failed", "error", err)

		return stateBackend{}, err
	}

	hello := awaitHistoryd(ctx, client, logger, policy)
	var initial state.AvailabilityStatus
	switch {
	case hello.err == nil:
		initial = state.AvailabilityStatus{State: state.Available, Since: time.Now()}
		logger.Info("historyd connected",
			"url", urlredact.RedactOne(cfg.State.Remote.URL),
			"daemon_version", hello.info.BuildVersion,
			"daemon_uptime", hello.info.Uptime.String(),
		)
	case ctx.Err() != nil:
		// A shutdown signal during the wait is not a failure to report.
		client.Close()

		return stateBackend{}, fmt.Errorf("connect to historyd: %w", ctx.Err())
	case errors.Is(hello.err, state.ErrUnavailable) && !errors.Is(hello.err, state.ErrIncompatible):
		// The monitor announces the paused start (its initial edge) and keeps
		// asking.
		initial = state.AvailabilityStatus{State: state.Unavailable, Since: hello.firstFailure}
		logger.Warn("history service unreachable, starting paused",
			"url", urlredact.RedactOne(cfg.State.Remote.URL), "attempts", hello.attempts, "error", hello.err)
	default:
		client.Close()
		logger.Error("historyd connection failed", "attempts", hello.attempts, "error", hello.err)

		return stateBackend{}, fmt.Errorf("connect to historyd: %w", hello.err)
	}

	monitor := historyd.NewMonitor(historyd.MonitorConfig{
		Client:    client,
		Initial:   initial,
		Logger:    logs.Logger("state/historyd/monitor"),
		OnChange:  hooks.OnChange,
		Intervals: hooks.Intervals,
	})
	box := outbox.New(outbox.Config{
		Store:      client.Conversations(),
		Source:     monitor,
		NotApplied: historyd.NotSent,
		Logger:     logs.Logger("state/outbox"),
	})
	monitor.Start(context.WithoutCancel(ctx))
	box.Start(context.WithoutCancel(ctx))

	return stateBackend{
		backend:       config.StateBackendRemote,
		conversations: box,
		images:        client.Images(),
		availability:  box,
		monitor:       monitor,
		outbox:        box,
		client:        client,
		epochChanges:  epochChanges,
		close:         client.Close,
	}, nil
}

// helloOutcome is the result of the startup Hello.
type helloOutcome struct {
	info     historyd.HelloInfo
	attempts int
	// firstFailure is when the first attempt failed; zero after a success at
	// the first attempt.
	firstFailure time.Time
	err          error
}

// awaitHistoryd sends Hello until the daemon answers, as policy allows, and
// reports how many attempts it made and when the first one failed. A daemon
// that rejects the bot (state.ErrIncompatible) is not asked again.
func awaitHistoryd(ctx context.Context, client *historyd.Client, logger *slog.Logger, policy helloPolicy) helloOutcome {
	var out helloOutcome
	pause := policy.backoff
	for out.attempts = 1; ; out.attempts++ {
		out.info, out.err = client.Hello(ctx)
		if out.err != nil && out.firstFailure.IsZero() {
			out.firstFailure = time.Now()
		}
		if out.err == nil || errors.Is(out.err, state.ErrIncompatible) || out.attempts >= policy.attempts || ctx.Err() != nil {
			return out
		}
		logger.Warn("historyd hello failed, retrying", "attempt", out.attempts, "retry_in", pause.String(), "error", out.err)

		select {
		case <-ctx.Done():
			out.info, out.err = historyd.HelloInfo{}, ctx.Err()

			return out
		case <-time.After(pause):
		}
		pause *= 2
	}
}
