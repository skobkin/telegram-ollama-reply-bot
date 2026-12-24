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

// NavItem is one entry of the navigation. A top-level entry with Children is
// a section: its primary link goes to its first child, and the children form
// the secondary row while the section is active. Such an entry must not set
// its own Href: buildNav fills it in from the first child, and activeNav
// matches only the entries without children, so an Href of its own would
// never mark the section active.
type NavItem struct {
	Key      string
	Label    string
	Href     string
	Children []NavItem
}

// navItems returns the navigation of this server, in display order. It is
// built per server so that an entry whose dependency is not configured (the
// schedule and audit log pages) is left out.
func (s *Server) navItems() []NavItem {
	chats := []NavItem{
		{Key: "chats-list", Label: "List", Href: "/chats"},
		{Key: "chats-overrides", Label: "Overrides", Href: "/chats/overrides"},
	}
	if s.deps.Schedule != nil {
		chats = append(chats, NavItem{Key: "chats-schedule", Label: "Schedule", Href: "/schedule"})
	}

	settings := []NavItem{
		{Key: "global-settings", Label: "Global settings", Href: "/global/settings"},
		{Key: "global-prompts", Label: "Prompts", Href: "/global/prompts"},
	}
	if s.deps.Profiles != nil {
		settings = append(settings, NavItem{Key: "global-profiles", Label: "Profiles", Href: profilesPath})
	}
	if s.deps.Stickers != nil {
		settings = append(settings, NavItem{Key: "global-stickers", Label: "Stickers", Href: stickersPath})
	}
	settings = append(settings, NavItem{Key: "global-backup", Label: "Backup", Href: "/global/backup"})

	items := []NavItem{
		{Key: "status", Label: "Status", Href: "/status"},
		{Key: "settings", Label: "Settings", Children: settings},
		{Key: "chats", Label: "Chats", Children: chats},
		{Key: "access", Label: "Access", Href: "/access"},
		{Key: "statistics", Label: "Statistics", Href: "/statistics"},
	}
	if s.deps.AuditLog != nil {
		items = append(items, NavItem{Key: "audit", Label: "Audit log", Href: "/audit"})
	}

	return buildNav(items)
}

// buildNav gives every section without a page of its own the Href of its
// first child, so the primary row can link it.
func buildNav(items []NavItem) []NavItem {
	out := slices.Clone(items)

	for i := range out {
		if out[i].Href == "" && len(out[i].Children) > 0 {
			out[i].Href = out[i].Children[0].Href
		}
	}

	return out
}

// activeNav returns the key and label of the navigation entry that owns path
// (the one with the longest Href that is a path prefix of it) and the key of
// the top-level section that holds it: the entry's parent, or the entry
// itself. A section's own Href is only its first child's link, so only
// entries without children are matched.
func activeNav(items []NavItem, path string) (key, label, group string) {
	best := -1

	for _, top := range items {
		candidates := top.Children
		if len(candidates) == 0 {
			candidates = []NavItem{top}
		}

		for _, it := range candidates {
			if it.Href != "" && (path == it.Href || strings.HasPrefix(path, it.Href+"/")) && len(it.Href) > best {
				best, key, label, group = len(it.Href), it.Key, it.Label, top.Key
			}
		}
	}

	return key, label, group
}

// subNav returns the secondary row of the section group: its children, empty
// for a section without any.
func subNav(items []NavItem, group string) []NavItem {
	for _, it := range items {
		if it.Key == group {
			return it.Children
		}
	}

	return nil
}

// NavCurrent is the aria-current value of an entry of the primary row: empty
// when the page belongs to another section, "page" when the entry's own link
// leads to this page, and "true" for a section whose child page (other than the
// one its link goes to) is the current one: the section is current, the page
// is not its link's target.
func (p PageData) NavCurrent(item NavItem) string {
	switch {
	case item.Key != p.NavGroup:
		return ""
	case len(item.Children) > 0 && p.Nav != item.Children[0].Key:
		return "true"
	default:
		return "page"
	}
}

// PageData is what every template receives, inside layout.html.
type PageData struct {
	// Title is the page title; it defaults to the label of the active
	// navigation entry. A page template may define "title" to replace it.
	Title string
	// Nav is the key of the active navigation entry; NavGroup is the key of
	// the top-level section that holds it (the entry itself when it is one).
	Nav      string
	NavGroup string
	// NavItems is the primary row; SubNav the secondary row, the children of
	// the active section (empty for a section without any).
	NavItems []NavItem
	SubNav   []NavItem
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
	items := s.navItems()
	pd := PageData{NavItems: items, Data: data}
	pd.Nav, pd.Title, pd.NavGroup = activeNav(items, r.URL.Path)
	pd.SubNav = subNav(items, pd.NavGroup)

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
