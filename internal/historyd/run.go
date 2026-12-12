package historyd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/buildinfo"
	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/support/secretscrub"
)

// authTokenEnv is the variable the daemon token is loaded from. The name is
// configuration metadata, not a credential.
const authTokenEnv = "HISTORYD__AUTH_TOKEN" //nolint:gosec // environment variable name, not a credential

// loadConfig is the configuration loader; tests replace it.
var loadConfig = config.LoadHistoryd

// Run is the historyd subcommand: it hardens the process, loads the daemon
// configuration from the environment, listens and serves until ctx is done.
// The returned error is scrubbed of the token: main prints it to plain
// stderr.
func Run(ctx context.Context) error {
	if err := harden(); err != nil {
		return err
	}

	return runFromEnv(ctx)
}

// runFromEnv loads the configuration, listens and runs the daemon.
func runFromEnv(ctx context.Context) (runErr error) {
	// A failed load returns before the configured token is known, and its
	// error can quote a mispasted value; the token is read straight from the
	// environment the way the loader reads it, so a failed boot cannot echo
	// it either. This mirrors app.Run's bootstrap scrubber.
	bootstrap := secretscrub.New(tokenSecrets(envToken()))
	defer func() {
		runErr = scrubFatalError(bootstrap, runErr)
	}()

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", cfg.Historyd.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	// Serve closes the listener; this covers a failure before it.
	defer func() { _ = l.Close() }()

	return run(ctx, cfg, l)
}

// run runs the daemon on l until ctx is done. Its error is scrubbed of the
// token.
func run(ctx context.Context, cfg *config.HistorydConfig, l net.Listener) error {
	return runWithLogging(ctx, cfg, l, logging.Options{SetDefault: true})
}

// runWithLogging is run with the logger options open to tests; Level and Scrubber
// come from cfg.
func runWithLogging(ctx context.Context, cfg *config.HistorydConfig, l net.Listener, logOpts logging.Options) (runErr error) {
	// Built before any logging exists, so every log record is scrubbed from
	// the first line on, and so is the error escaping to main's stderr.
	scrubber := secretscrub.New(tokenSecrets(cfg.Historyd.AuthToken))
	defer func() {
		runErr = scrubFatalError(scrubber, runErr)
	}()

	logOpts.Level = cfg.Log.Level
	logOpts.Scrubber = scrubber
	logManager, err := logging.NewManager(logOpts)
	if err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}
	logger := logManager.Logger("historyd")

	// The stores need no teardown: they are plain memory referenced by the
	// service, so handlers that outlive a forced shutdown keep a valid store
	// until they finish.
	stores := memory.New(memory.Config{
		MaxBytes:           cfg.State.MaxBytes,
		HistoryMaxBytes:    cfg.State.HistoryMaxBytes,
		HistoryStreamsMax:  cfg.State.HistoryStreamsMax,
		ImageCacheMaxBytes: cfg.State.ImageCacheMaxBytes,
		ImageCacheTTL:      cfg.State.ImageCacheTTL,
	}, logManager.Logger("state/memory"))

	epoch := NewEpoch()
	svc := NewService(stores.Conversations(), stores.Images(), ServiceOptions{
		Epoch:        epoch,
		BuildVersion: buildinfo.Version,
		Logger:       logger,
	})
	srv, err := NewServer(svc, ServerConfig{Token: cfg.Historyd.AuthToken, Logger: logger})
	if err != nil {
		return err
	}

	logger.Info("historyd started",
		"listen_addr", l.Addr().String(),
		"version", buildinfo.Version,
		"epoch", epoch,
		"protocol", ProtocolVersion,
		"state_max_bytes", cfg.State.MaxBytes,
		"state_history_max_bytes", cfg.State.HistoryMaxBytes,
		"state_history_streams_max", cfg.State.HistoryStreamsMax,
		"state_image_cache_max_bytes", cfg.State.ImageCacheMaxBytes,
		"state_image_cache_ttl", cfg.State.ImageCacheTTL.String(),
		"max_request_bytes", MaxRequestBytes,
		"max_response_bytes", MaxResponseBytes,
		"request_timeout", RequestTimeout.String(),
	)

	if err := srv.Serve(ctx, l); err != nil {
		logger.Error("historyd stopped with an error", "error", err)

		return err
	}
	logger.Info("historyd stopped")

	return nil
}

// envToken returns HISTORYD__AUTH_TOKEN the way the loader reads it: the
// name matched case-insensitively, blank values ignored, the last occurrence
// winning.
func envToken() string {
	var token string
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, authTokenEnv) && strings.TrimSpace(value) != "" {
			token = value
		}
	}

	return token
}

// tokenSecrets registers the token with its derived renderings, as
// internal/app/scrubbing.go does for every scalar secret: the trimmed form
// (what HTTP header transmission carries) and the %q renderings of both
// (what parse errors print).
func tokenSecrets(token string) []secretscrub.Secret {
	if strings.TrimSpace(token) == "" {
		return nil
	}

	const name = "historyd-auth-token"
	secrets := []secretscrub.Secret{{Name: name, Value: token}}
	if trimmed := strings.TrimSpace(token); trimmed != token {
		secrets = append(secrets, secretscrub.Secret{Name: name + "-trimmed", Value: trimmed})
		secrets = withQuoted(secrets, name+"-trimmed", trimmed)
	}

	return withQuoted(secrets, name, token)
}

// withQuoted adds the %q rendering of value when it differs from value.
func withQuoted(secrets []secretscrub.Secret, name, value string) []secretscrub.Secret {
	quoted := strconv.Quote(value)
	if inner := quoted[1 : len(quoted)-1]; inner != value {
		secrets = append(secrets, secretscrub.Secret{Name: name + "-quoted", Value: inner})
	}

	return secrets
}

// scrubFatalError scrubs the error escaping Run, which main prints to plain
// stderr, the one surface no other scrubbing layer covers. It mirrors
// app.scrubFatalError.
func scrubFatalError(scrubber *secretscrub.Scrubber, err error) error {
	if err == nil {
		return nil
	}

	return errors.New(scrubber.Scrub(err.Error()))
}
