package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	xhtml "golang.org/x/net/html"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/persistence/sqlite"
)

// settingsEnv is a web server over a real SQLite settings store.
type settingsEnv struct {
	*harness

	store   *sqlite.Store
	service *adminconfig.Service
	session *http.Cookie
	csrf    string

	mu     sync.Mutex
	hooked []hookedChange
}

type hookedChange struct {
	Field, Value string
	Actor        int64
}

func newSettingsEnv(t *testing.T, mutate func(*Deps)) *settingsEnv {
	t.Helper()

	ctx := context.Background()

	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "bot.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() { _ = store.Close() })

	service := adminconfig.NewService(store, nil, nil)
	env := &settingsEnv{store: store, service: service}

	service.OnGlobalSettingChanged(func(_ context.Context, field, value string, actorID int64) {
		env.mu.Lock()
		defer env.mu.Unlock()

		env.hooked = append(env.hooked, hookedChange{Field: field, Value: value, Actor: actorID})
	})

	auth := &fakeAuth{userID: testAdminID}
	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	deps := Deps{
		Admin:     service,
		AdminIDs:  []int64{testAdminID},
		BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1.2.3"},
		Now:       clock.now,
	}
	if mutate != nil {
		mutate(&deps)
	}

	srv, err := newServer(deps, Options{PublicURL: testPublicURL, Auth: auth})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	env.harness = &harness{t: t, srv: srv, auth: auth, clock: clock}
	env.session = env.signIn()
	env.csrf = env.csrfFor(env.session)

	return env
}

func (e *settingsEnv) hooks() []hookedChange {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]hookedChange(nil), e.hooked...)
}

func (e *settingsEnv) settingsPage() *httpRecorder {
	e.t.Helper()

	return e.get(settingsPath, withCookies(e.session))
}

// postForm posts a form with the session's CSRF token.
func (e *settingsEnv) postForm(path string, form url.Values) *httpRecorder {
	e.t.Helper()

	form.Set("csrf", e.csrf)

	return e.post(path, form, withCookies(e.session))
}

func (e *settingsEnv) global() adminconfig.GlobalSettings {
	e.t.Helper()

	settings, err := e.store.GetGlobalSettings(context.Background())
	if err != nil {
		e.t.Fatalf("read global settings: %v", err)
	}

	return settings
}

// browserForm is what a browser would post for the settings form of a page:
// every control's value as rendered.
func browserForm(t *testing.T, body string) url.Values {
	t.Helper()

	doc, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse page: %v", err)
	}

	var form *xhtml.Node

	walk(doc, func(n *xhtml.Node) {
		if form == nil && n.Type == xhtml.ElementNode && n.Data == "form" && hasAttr(n, "data-settings-form") {
			form = n
		}
	})

	if form == nil {
		t.Fatalf("no settings form in page: %.600s", body)
	}

	values := url.Values{}

	walk(form, func(n *xhtml.Node) {
		if n.Type != xhtml.ElementNode {
			return
		}

		name := attr(n, "name")

		switch n.Data {
		case "input":
			switch attr(n, "type") {
			case "checkbox", "radio":
				if hasAttr(n, "checked") {
					values.Add(name, attr(n, "value"))
				}
			case "submit", "button":
			default:
				values.Add(name, attr(n, "value"))
			}
		case "textarea":
			values.Add(name, textOf(n))
		case "select":
			selected, first := "", ""
			walk(n, func(o *xhtml.Node) {
				if o.Type == xhtml.ElementNode && o.Data == "option" {
					if first == "" {
						first = attr(o, "value")
					}

					if hasAttr(o, "selected") {
						selected = attr(o, "value")
					}
				}
			})

			if selected == "" {
				selected = first
			}

			values.Add(name, selected)
		}
	})

	return values
}

func walk(n *xhtml.Node, fn func(*xhtml.Node)) {
	fn(n)

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, fn)
	}
}

func attr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}

	return ""
}

func hasAttr(n *xhtml.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}

	return false
}

func textOf(n *xhtml.Node) string {
	var b strings.Builder

	walk(n, func(c *xhtml.Node) {
		if c.Type == xhtml.TextNode {
			b.WriteString(c.Data)
		}
	})

	return b.String()
}

// reviewForm collects the values the review page posts to the save.
func reviewForm(t *testing.T, body string) url.Values {
	t.Helper()

	doc, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse page: %v", err)
	}

	var form *xhtml.Node

	walk(doc, func(n *xhtml.Node) {
		if form == nil && n.Type == xhtml.ElementNode && n.Data == "form" && strings.Contains(" "+attr(n, "class")+" ", " review-form ") {
			form = n
		}
	})

	if form == nil {
		t.Fatalf("no review form in page")
	}

	values := url.Values{}

	walk(form, func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "input" && attr(n, "type") == "hidden" {
			values.Add(attr(n, "name"), attr(n, "value"))
		}
	})

	return values
}
