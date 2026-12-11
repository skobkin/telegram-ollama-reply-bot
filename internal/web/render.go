package web

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"telegram-ollama-reply-bot/internal/web/ui"
)

const (
	layoutFile = "layout.html"
	// partialPrefix marks a template file of shared partials.
	partialPrefix = "partials_"
)

// partialFiles are template files that only hold shared {{define}} blocks:
// they are parsed into every page's set and are not pages themselves.
var partialFiles = []string{"fields.html"}

// NavItem is one entry of the navigation bar; an entry with Children is a
// group heading (with or without a page of its own).
type NavItem struct {
	Key      string
	Label    string
	Href     string
	Children []NavItem
}

// navItems is the navigation, in display order. A page's active entry is the
// one with the longest Href that is a path prefix of the request.
var navItems = []NavItem{
	{Key: "status", Label: "Status", Href: "/status"},
	{Key: "global", Label: "Global", Children: []NavItem{
		{Key: "global-settings", Label: "Settings", Href: "/global/settings"},
		{Key: "global-prompts", Label: "Prompts", Href: "/global/prompts"},
	}},
	{Key: "chats", Label: "Chats", Children: []NavItem{
		{Key: "chats-list", Label: "List", Href: "/chats"},
		{Key: "chats-overrides", Label: "Overrides", Href: "/chats/overrides"},
	}},
	{Key: "access", Label: "Access", Href: "/access"},
	{Key: "statistics", Label: "Statistics", Href: "/statistics"},
}

// activeNav returns the key and label of the navigation entry that owns path.
func activeNav(path string) (key, label string) {
	best := -1

	var visit func(items []NavItem)

	visit = func(items []NavItem) {
		for _, it := range items {
			if it.Href != "" && (path == it.Href || strings.HasPrefix(path, it.Href+"/")) && len(it.Href) > best {
				best, key, label = len(it.Href), it.Key, it.Label
			}

			visit(it.Children)
		}
	}

	visit(navItems)

	return key, label
}

// PageData is what every template receives, inside layout.html.
type PageData struct {
	// Title is the page title; it defaults to the label of the active
	// navigation entry. A page template may define "title" to replace it.
	Title string
	// Nav is the key of the active navigation entry.
	Nav      string
	NavItems []NavItem
	// CSRF is the signed-in session's token, for the hidden "csrf" field of
	// every POST form. Empty before sign-in.
	CSRF  string
	Flash *Flash
	// Admin is the signed-in user's Telegram ID, 0 before sign-in. Templates
	// only test it for presence; pages never print it.
	Admin int64
	// Data is the page's own data, as passed to page.
	Data any
}

// ErrorData is the data of error.html.
type ErrorData struct {
	Heading string
	Message string
}

// renderer holds the parsed page templates. Every page file is parsed with
// the layout into its own set, so pages may define "title" and "content"
// independently.
type renderer struct {
	pages map[string]*template.Template
}

// newRenderer parses every template in fsys against layout.html. A template
// that does not parse fails here, at construction, not on a request.
func newRenderer(fsys fs.FS, assets *ui.Assets) (*renderer, error) {
	funcs := template.FuncMap{
		"asset": assets.URL,
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read templates: %w", err)
	}

	if _, err := fs.Stat(fsys, layoutFile); err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}

	// The layout alone must parse too, so that a pageless build is caught.
	if _, err := template.New(layoutFile).Funcs(funcs).ParseFS(fsys, layoutFile); err != nil {
		return nil, fmt.Errorf("parse template %s: %w", layoutFile, err)
	}

	r := &renderer{pages: map[string]*template.Template{}}

	// Shared partials (fields.html and every partials_*.html) are parsed into
	// every page's set and are not pages themselves.
	isPartial := func(name string) bool {
		return slices.Contains(partialFiles, name) || strings.HasPrefix(name, partialPrefix)
	}

	partials := []string{}

	for _, e := range entries {
		if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".html") && isPartial(name) {
			partials = append(partials, name)
		}
	}

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == layoutFile || !strings.HasSuffix(name, ".html") || isPartial(name) {
			continue
		}

		files := append([]string{layoutFile}, partials...)
		files = append(files, name)

		t, err := template.New(name).Funcs(funcs).ParseFS(fsys, files...)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}

		r.pages[strings.TrimSuffix(name, ".html")] = t
	}

	return r, nil
}

// render executes the page into a buffer first, so a template failure yields
// a clean error instead of a half-written page.
func (r *renderer) render(page string, data PageData) ([]byte, error) {
	t, ok := r.pages[page]
	if !ok {
		return nil, fmt.Errorf("unknown page template %q", page)
	}

	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {
		return nil, fmt.Errorf("render %s: %w", page, err)
	}

	return buf.Bytes(), nil
}

// errorTemplate is the page template of errorPage().
const errorTemplate = "error"

// page renders the template name inside layout.html with status 200. The
// signed-in user, CSRF token, pending flash message and navigation come from
// the request; data is the page's own data, available as .Data.
func (s *Server) page(w http.ResponseWriter, r *http.Request, name string, data any) {
	s.pageStatus(w, r, http.StatusOK, name, data)
}

// pageStatus is page with another status, for refusals and failed forms.
func (s *Server) pageStatus(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	pd := PageData{NavItems: navItems, Data: data}
	pd.Nav, pd.Title = activeNav(r.URL.Path)

	if sess, ok := sessionOf(r); ok {
		pd.Admin = sess.UserID
		pd.CSRF = csrfToken(r)

		// An error page does not show the flash, so it leaves it for the
		// next page instead of losing it.
		if name != errorTemplate {
			pd.Flash = s.sessions.popFlash(sess.ID)
		}
	}

	body, err := s.renderer.render(name, pd)
	if err != nil {
		s.logger.Error("web page failed to render", "page", name, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)

	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// errorPage renders error.html with the given status.
func (s *Server) errorPage(w http.ResponseWriter, r *http.Request, status int, heading, message string) {
	s.pageStatus(w, r, status, errorTemplate, ErrorData{Heading: heading, Message: message})
}
