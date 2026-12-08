package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/support/safeerr"
	"telegram-ollama-reply-bot/internal/tooluse"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

// identityPolicy bounds the startup identity check. It is the first request to
// Telegram, and a network hiccup there must neither end the process at once nor
// hang it.
type identityPolicy struct {
	attempts int
	// timeout bounds one attempt: a SOCKS5 handshake has no deadline of its
	// own.
	timeout time.Duration
	// backoff is the pause before the first retry, doubled for each next one.
	backoff time.Duration
	// maxWait caps the longer pause Telegram's rate limit may ask for.
	maxWait time.Duration
	// reset drops the pooled connections before a retry, so that it does not
	// reuse one that stopped forwarding. It runs after the pause, which gives
	// the abandoned request time to leave its connection idle.
	reset func()
}

func startupIdentityPolicy(reset func()) identityPolicy {
	return identityPolicy{
		attempts: 5,
		timeout:  15 * time.Second,
		backoff:  time.Second,
		maxWait:  time.Minute,
		reset:    reset,
	}
}

// verifyTelegramIdentity resolves the bot's own identity, logging the
// outcome. A failed GetMe is sanitized before it is logged or returned:
// telego's transport errors embed the token-bearing API URL, and the telego
// logger's redaction does not cover this path. The caller may report the
// returned error to Sentry and to the startup failure as-is.
func verifyTelegramIdentity(ctx context.Context, api *tg.Bot, logger *slog.Logger, policy identityPolicy) (*tg.BotFullInfo, error) {
	pause := policy.backoff
	for attempt := 1; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, policy.timeout)
		botUser, err := api.GetMe(attemptCtx)
		cancel()
		if err == nil {
			logger.Info("telegram api connected", "bot_id", botUser.ID, "bot_username", botUser.Username)

			return botUser, nil
		}

		sanitized := safeerr.WrapTransport(ErrTelegramConnect, err)
		attrs := []any{"attempt", attempt, "error", sanitized}
		var apiErr *ta.Error
		refused := false
		wait := pause
		// An answer of "ok": false without an error body yields a nil apiErr.
		if errors.As(err, &apiErr) && apiErr != nil {
			attrs = append(attrs, "error_code", apiErr.ErrorCode)
			// Telegram answered: only its rate limit is worth waiting out.
			refused = apiErr.ErrorCode != http.StatusTooManyRequests
			if apiErr.Parameters != nil {
				retryAfter := time.Duration(apiErr.Parameters.RetryAfter) * time.Second
				wait = max(pause, min(retryAfter, policy.maxWait))
			}
		}

		if refused || attempt >= policy.attempts || ctx.Err() != nil {
			logger.Error("telegram api connect failed", attrs...)

			return nil, sanitized
		}
		logger.Warn("telegram api connect failed, retrying", append(attrs, "retry_in", wait)...)

		select {
		case <-ctx.Done():
			return nil, safeerr.WrapTransport(ErrTelegramConnect, ctx.Err())
		case <-time.After(wait):
		}
		pause *= 2
		policy.reset()
	}
}

// botIdentityFromUser converts the verified startup identity into the
// tool runtime's actor identity, with the same display-name derivation the
// bot package uses for its own stored replies.
func botIdentityFromUser(botUser *tg.BotFullInfo) tooluse.BotIdentity {
	if botUser == nil {
		return tooluse.BotIdentity{}
	}

	name := strings.TrimSpace(botUser.FirstName)
	if name == "" {
		name = botUser.Username
	}

	return tooluse.BotIdentity{
		UserID:   botUser.ID,
		Name:     name,
		Username: botUser.Username,
	}
}
