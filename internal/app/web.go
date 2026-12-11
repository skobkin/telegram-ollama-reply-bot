package app

import (
	"fmt"
	"net/http"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/web"
	"telegram-ollama-reply-bot/internal/web/auth/telegramoidc"
)

// webCallbackPath is the path BotFather's Allowed URLs must include, under the
// public URL.
const webCallbackPath = "/auth/callback"

// newWebHandler builds the web admin UI with Telegram OIDC sign-in. botID is
// the verified bot user's ID, the OAuth client ID. The OIDC client uses its
// default HTTP client, the bot's standard proxied one (httpclient.New).
func newWebHandler(cfg config.WebConfig, botID int64, deps web.Deps) (http.Handler, error) {
	oidc, err := telegramoidc.New(telegramoidc.Config{
		BotID:        botID,
		ClientSecret: cfg.OIDC.ClientSecret,
		RedirectURL:  cfg.PublicURL + webCallbackPath,
	})
	if err != nil {
		return nil, fmt.Errorf("web sign-in: %w", err)
	}

	handler, err := web.New(deps, web.Options{
		PublicURL: cfg.PublicURL,
		Auth:      web.NewOIDCAuthenticator(oidc, deps.Now),
	})
	if err != nil {
		return nil, fmt.Errorf("web admin UI: %w", err)
	}

	return handler, nil
}
