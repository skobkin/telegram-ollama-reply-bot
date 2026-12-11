package app

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/web"
)

func TestNewWebHandlerSignsInThroughTelegramOIDC(t *testing.T) {
	t.Parallel()

	cfg := config.WebConfig{
		Enabled:   true,
		PublicURL: "https://admin.example.test",
		OIDC:      config.WebOIDCConfig{ClientSecret: "client-secret"},
	}

	handler, err := newWebHandler(cfg, 123456789, web.Deps{AdminIDs: []int64{1}})
	if err != nil {
		t.Fatalf("newWebHandler: %v", err)
	}

	// Unauthenticated pages lead to the sign-in page.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://admin.example.test/status", nil))

	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("GET /status = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	// Starting a sign-in redirects to Telegram with the bot as the client and
	// the callback under the public URL.
	req := httptest.NewRequest(http.MethodPost, "https://admin.example.test/auth/login", nil)
	req.Header.Set("Origin", "https://admin.example.test")

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /auth/login = %d -> %q (%v)", rec.Code, rec.Header().Get("Location"), err)
	}

	q := loc.Query()
	if loc.Host != "oauth.telegram.org" || q.Get("client_id") != "123456789" ||
		q.Get("redirect_uri") != "https://admin.example.test/auth/callback" ||
		q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		t.Fatalf("authorization URL wrong: %s", loc)
	}

	if strings.Contains(loc.String(), "client-secret") {
		t.Fatal("the client secret must never appear in the authorization URL")
	}
}

func TestNewWebHandlerRejectsBadConfig(t *testing.T) {
	t.Parallel()

	cfg := config.WebConfig{Enabled: true, PublicURL: "https://admin.example.test"}

	if _, err := newWebHandler(cfg, 1, web.Deps{}); err == nil {
		t.Fatal("a missing client secret must be an error")
	}

	cfg.OIDC.ClientSecret = "s"

	if _, err := newWebHandler(cfg, 0, web.Deps{}); err == nil {
		t.Fatal("a missing bot ID must be an error")
	}
}
