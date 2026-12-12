package app

import (
	"context"
	"fmt"
	"net/http"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/web"
	"telegram-ollama-reply-bot/internal/web/auth/telegramoidc"
)

// webCallbackPath is the path, under the public URL, that must be registered
// in BotFather's Redirect URIs.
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

	trusted, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		return nil, fmt.Errorf("web admin UI: %w", err)
	}

	handler, err := web.New(deps, web.Options{
		PublicURL:      cfg.PublicURL,
		Auth:           web.NewOIDCAuthenticator(oidc, deps.Now),
		TrustedProxies: trusted,
	})
	if err != nil {
		return nil, fmt.Errorf("web admin UI: %w", err)
	}

	return handler, nil
}

// modelNameLister is one backend's model list: the discovery providers the
// Telegram menu's pickers use (see purposeDiscovery).
type modelNameLister interface {
	ListModels(ctx context.Context) ([]string, error)
}

// webModelLister feeds the web settings pages' model suggestions from the same
// discovery providers the Telegram menu uses, routed by setting like the
// menu's discoveryFor.
type webModelLister struct {
	chat, image, decision, imageGeneration modelNameLister
}

// newWebModelLister takes the providers of the chat/summarize, image
// recognition, System One and image generation pickers; nil ones (a backend
// that is not configured) offer no suggestions.
func newWebModelLister(chat, image, decision, imageGeneration modelNameLister) webModelLister {
	return webModelLister{chat: chat, image: image, decision: decision, imageGeneration: imageGeneration}
}

// ListModels implements web.ModelLister. An unknown field or a missing
// backend is an empty list, not an error.
func (l webModelLister) ListModels(ctx context.Context, field string) ([]string, error) {
	var source modelNameLister

	switch field {
	case "chat_model", "summarize_model":
		source = l.chat
	case "image_recognition_model":
		source = l.image
	case "systemone_model":
		source = l.decision
	case "image_generation_model":
		source = l.imageGeneration
	}

	if source == nil {
		return nil, nil
	}

	return source.ListModels(ctx)
}
