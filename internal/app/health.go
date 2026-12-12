package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/httpserver"
	"telegram-ollama-reply-bot/internal/state"
)

// ErrUnhealthy is returned by CheckHealth when the target answered with a
// state that is not healthy, or did not answer. The state has already been
// printed; the process exit code is the only thing left to report.
var ErrUnhealthy = errors.New("not healthy")

const (
	healthTimeout = 3 * time.Second
	// healthMaxBody bounds what is read from the answer: a state word is
	// a few bytes, anything longer is not ours.
	healthMaxBody = 64

	healthUnreachable = "unreachable"
	healthNoListener  = "no listener configured"
	healthUnknown     = "unknown"
)

// CheckHealth asks the running bot, over loopback, for its /healthz state and
// prints the state word to stdout. It returns nil when the bot is healthy
// (ok, paused) and an error wrapping ErrUnhealthy otherwise. It reads only the
// HTTP__* section of the environment, so the container's health check works
// without the rest of the bot's configuration being loadable.
func CheckHealth(ctx context.Context, target string, stdout io.Writer) error {
	if target != "bot" {
		return fmt.Errorf("unknown health target %q", target)
	}

	cfg, err := config.LoadHTTP()
	if err != nil {
		return err
	}
	if cfg.ListenAddr == "" {
		return reportHealth(stdout, healthNoListener, false)
	}

	addrs, err := httpserver.LoopbackAddrs(cfg.ListenAddr)
	if err != nil {
		return err
	}

	// One budget for all candidates, so the check stays bounded.
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	state, healthy := firstAnswer(ctx, addrs, queryHealth)

	return reportHealth(stdout, state, healthy)
}

// firstAnswer queries the candidates in order and returns the first answer
// whose state is not "unreachable"; that answer is the listener's own and
// final, so the remaining candidates are not queried. When every candidate is
// unreachable the answer is "unreachable".
func firstAnswer(ctx context.Context, addrs []string, query func(ctx context.Context, addr string) (string, bool)) (state string, healthy bool) {
	state = healthUnreachable
	for _, addr := range addrs {
		state, healthy = query(ctx, addr)
		if state != healthUnreachable {
			break
		}
	}

	return state, healthy
}

func reportHealth(stdout io.Writer, state string, healthy bool) error {
	if _, err := fmt.Fprintln(stdout, state); err != nil {
		return fmt.Errorf("write health state: %w", err)
	}
	if !healthy {
		return fmt.Errorf("%w: %s", ErrUnhealthy, state)
	}

	return nil
}

// queryHealth returns the state word to print and whether it counts as
// healthy. The word is taken from the body only when it looks like a state;
// a foreign service on the port must not get to print arbitrary text. The
// caller's ctx carries the time budget.
func queryHealth(ctx context.Context, addr string) (state string, healthy bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return healthUnreachable, false
	}

	// Loopback only: never through a proxy from the environment.
	// A redirect is not a state: the first response is the answer.
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return healthUnreachable, false
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, healthMaxBody))
	if err != nil {
		return healthUnreachable, false
	}
	word := strings.TrimSpace(string(body))

	switch {
	case word == httpserver.StateOK && resp.StatusCode == http.StatusOK:
		return word, true
	case word == httpserver.StatePaused && resp.StatusCode == http.StatusOK:
		return word, true
	case word == httpserver.StateStarting:
		return word, false
	case isStateWord(word) && word != httpserver.StateOK && word != httpserver.StatePaused:
		return word, false
	default:
		return healthUnknown, false
	}
}

// isStateWord reports whether s is a short lowercase word.
func isStateWord(s string) bool {
	if s == "" || len(s) > 16 {
		return false
	}
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}

	return true
}

// pausedWhileUnavailable is the /healthz paused source: the bot is paused
// while the source its update gate follows is not available.
func pausedWhileUnavailable(src state.AvailabilitySource) func() bool {
	return func() bool { return src.Status().State != state.Available }
}
