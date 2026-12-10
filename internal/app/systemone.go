package app

import (
	"log/slog"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/systemone"
)

// newSystemOneClient builds the decision client. Without its own endpoint
// (SYSTEMONE__BASE_URL) it uses the main LLM connector's URL and token; the
// decision features stay idle until an administrator selects a decision model.
//
// A broken dedicated endpoint is an error. A main connector the decision
// client cannot use only leaves the client unconfigured: nothing asked for a
// decision backend, so it must not refuse the boot.
func newSystemOneClient(cfg *config.Config, logger *slog.Logger) (*systemone.Client, error) {
	// The timeout and the request size are runtime settings applied per
	// call; the client only enforces their hard ceilings.
	connection := systemone.Config{
		BaseURL:          cfg.SystemOne.BaseURL,
		APIKey:           cfg.SystemOne.APIKey,
		Timeout:          systemone.MaxTimeout,
		MaxResponseBytes: cfg.SystemOne.MaxResponseBytes,
		InputBudgetBytes: systemone.MaxInputBudgetBytes,
	}
	if connection.BaseURL != "" {
		return systemone.New(connection, logger)
	}

	connection.BaseURL = cfg.LLM.Backends.OpenAICompat.BaseURL
	connection.APIKey = cfg.LLM.Backends.OpenAICompat.APIToken

	client, err := systemone.New(connection, logger)
	if err != nil {
		logger.Warn("system one cannot use the main llm connector, decision features are off", "error", err)

		return systemone.New(systemone.Config{}, logger)
	}

	if client.Configured() {
		logger.Info("system one uses the main llm connector; idle until a decision model is selected")
	}

	return client, nil
}
