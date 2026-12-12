package historyd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"telegram-ollama-reply-bot/internal/httpserver"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/support/secretscrub"
)

// ErrUnhealthy is returned by CheckHealth when the daemon did not answer as
// healthy. The state has already been printed; the process exit code is the
// only thing left to report.
var ErrUnhealthy = errors.New("not healthy")

// healthTimeout bounds the whole check, both calls included; tests shorten
// it.
var healthTimeout = 3 * time.Second

// The state words CheckHealth prints.
const (
	HealthOK           = "ok"
	healthUnreachable  = "unreachable"
	healthRejected     = "rejected"
	healthIncompatible = "incompatible"
	healthError        = "error"
)

// CheckHealth is `app health historyd`, the daemon's container health check.
// It reads the daemon's own configuration, calls Hello and then Health on its
// listen address over loopback with its token, prints one state word to
// stdout, and returns nil only when both calls succeed. Like Run it hardens
// the process first, as it holds the token. Its errors are scrubbed of the
// token.
func CheckHealth(ctx context.Context, stdout io.Writer) error {
	if err := harden(); err != nil {
		return err
	}

	return checkHealthFromEnv(ctx, stdout)
}

func checkHealthFromEnv(ctx context.Context, stdout io.Writer) (err error) {
	// As in runFromEnv: a failed load can quote a mispasted value.
	bootstrap := secretscrub.New(tokenSecrets(envToken()))
	defer func() {
		if err != nil && !errors.Is(err, ErrUnhealthy) {
			err = scrubFatalError(bootstrap, err)
		}
	}()

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	addrs, err := httpserver.LoopbackAddrs(cfg.Historyd.ListenAddr)
	if err != nil {
		return err
	}

	// One budget for all candidates, so the check stays bounded.
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	word, err := firstAnswer(ctx, addrs, func(ctx context.Context, addr string) (string, error) {
		return probeAddr(ctx, addr, cfg.Historyd.AuthToken)
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stdout, word); err != nil {
		return fmt.Errorf("write health state: %w", err)
	}
	if word != HealthOK {
		return fmt.Errorf("%w: %s", ErrUnhealthy, word)
	}

	return nil
}

// firstAnswer probes the candidates in order and returns the first state word
// that is not "unreachable"; that answer is the daemon's own and final, so
// the remaining candidates are not probed. When every candidate is
// unreachable the word is "unreachable". A probe error is returned at once.
func firstAnswer(ctx context.Context, addrs []string, probe func(ctx context.Context, addr string) (string, error)) (string, error) {
	word := healthUnreachable
	for _, addr := range addrs {
		var err error
		word, err = probe(ctx, addr)
		if err != nil {
			return "", err
		}
		if word != healthUnreachable {
			break
		}
	}

	return word, nil
}

// probeAddr probes the daemon at one address with a client of its own, closed
// before it returns.
func probeAddr(ctx context.Context, addr, token string) (string, error) {
	client, err := NewClient(ClientConfig{
		BaseURL: "http://" + addr,
		Token:   token,
		Timeout: healthTimeout,
		Logger:  slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return "", err
	}
	defer client.Close()

	return probeHealth(ctx, client), nil
}

// probeHealth returns the daemon's state word. Hello needs no epoch and checks
// the token and the protocol; Health then goes through the epoch check every
// storage call passes.
func probeHealth(ctx context.Context, client *Client) string {
	if _, err := client.Hello(ctx); err != nil {
		return healthWord(err)
	}
	if err := client.Health(ctx); err != nil {
		return healthWord(err)
	}

	return HealthOK
}

// healthWord names a failed call without its text.
func healthWord(err error) string {
	switch {
	case errors.Is(err, errRemoteUnauthenticated):
		return healthRejected
	case errors.Is(err, state.ErrIncompatible):
		return healthIncompatible
	case errors.Is(err, errRemoteInternal):
		// The daemon answered, with an internal error.
		return healthError
	case errors.Is(err, state.ErrUnavailable),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return healthUnreachable
	default:
		return healthError
	}
}
