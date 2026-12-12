package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/historyd"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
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
	return helloPolicy{attempts: 5, backoff: time.Second}
}

// openStateStores returns the conversation history and the image description
// cache of the configured backend. With the remote one the daemon must answer
// first; there is no fallback to a local store. closeStores is nil on error.
func openStateStores(ctx context.Context, cfg *config.Config, logs *logging.Manager, policy helloPolicy) (conv state.ConversationStore, images state.ImageStore, closeStores func(), err error) {
	if cfg.State.Backend == config.StateBackendMemory {
		stores := memory.New(memory.Config{
			MaxBytes:           cfg.State.MaxBytes,
			HistoryMaxBytes:    cfg.State.HistoryMaxBytes,
			HistoryStreamsMax:  cfg.State.HistoryStreamsMax,
			ImageCacheMaxBytes: cfg.State.ImageCacheMaxBytes,
			ImageCacheTTL:      cfg.State.ImageCacheTTL,
		}, logs.Logger("state/memory"))

		return stores.Conversations(), stores.Images(), func() {}, nil
	}

	logger := logs.Logger("state/historyd")
	if len(cfg.State.IgnoredLimitVars) > 0 {
		logger.Warn("history limits are ignored with the remote backend, set them on the daemon",
			"variables", cfg.State.IgnoredLimitVars)
	}

	client, err := historyd.NewClient(historyd.ClientConfig{
		BaseURL: cfg.State.Remote.URL,
		Token:   cfg.State.Remote.AuthToken,
		Timeout: cfg.State.Remote.Timeout,
		Logger:  logger,
		OnEpochChange: func() {
			sentry.CaptureMessage("historyd restarted: conversation history was reset")
		},
	})
	if err != nil {
		logger.Error("historyd client initialization failed", "error", err)

		return nil, nil, nil, err
	}

	info, attempts, err := awaitHistoryd(ctx, client, logger, policy)
	if err != nil {
		client.Close()
		// A shutdown signal during the wait is not a failure to report.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, nil, fmt.Errorf("connect to historyd: %w", ctxErr)
		}
		logger.Error("historyd connection failed", "attempts", attempts, "error", err)

		return nil, nil, nil, fmt.Errorf("connect to historyd: %w", err)
	}
	logger.Info("historyd connected",
		"url", urlredact.RedactOne(cfg.State.Remote.URL),
		"daemon_version", info.BuildVersion,
		"daemon_uptime", info.Uptime.String(),
	)

	return client.Conversations(), client.Images(), client.Close, nil
}

// awaitHistoryd sends Hello until the daemon answers, as policy allows, and
// reports how many attempts it made. A daemon that rejects the bot
// (state.ErrIncompatible) is not asked again.
func awaitHistoryd(ctx context.Context, client *historyd.Client, logger *slog.Logger, policy helloPolicy) (historyd.HelloInfo, int, error) {
	pause := policy.backoff
	for attempt := 1; ; attempt++ {
		info, err := client.Hello(ctx)
		if err == nil || errors.Is(err, state.ErrIncompatible) || attempt >= policy.attempts || ctx.Err() != nil {
			return info, attempt, err
		}
		logger.Warn("historyd hello failed, retrying", "attempt", attempt, "retry_in", pause.String(), "error", err)

		select {
		case <-ctx.Done():
			return historyd.HelloInfo{}, attempt, ctx.Err()
		case <-time.After(pause):
		}
		pause *= 2
	}
}
