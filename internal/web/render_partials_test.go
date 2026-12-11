package web

import (
	"strings"
	"testing"
	"testing/fstest"

	"telegram-ollama-reply-bot/internal/web/ui"
)

// Files named partials_*.html are shared by every page and are not pages.
func TestRendererSharesPartialsWithEveryPage(t *testing.T) {
	t.Parallel()

	assets, err := ui.NewAssets()
	if err != nil {
		t.Fatal(err)
	}

	r, err := newRenderer(fstest.MapFS{
		"layout.html":          {Data: []byte(`{{define "layout"}}<main>{{block "content" .}}{{end}}</main>{{end}}`)},
		"partials_shared.html": {Data: []byte(`{{define "greet"}}hello {{.}}{{end}}`)},
		"one.html":             {Data: []byte(`{{define "content"}}{{template "greet" "one"}}{{end}}`)},
		"two.html":             {Data: []byte(`{{define "content"}}{{template "greet" "two"}}{{end}}`)},
	}, assets)
	if err != nil {
		t.Fatalf("newRenderer: %v", err)
	}

	for page, want := range map[string]string{"one": "hello one", "two": "hello two"} {
		out, err := r.render(page, PageData{})
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("page %s = %q, %v; want %q", page, out, err, want)
		}
	}

	if _, err := r.render("partials_shared", PageData{}); err == nil {
		t.Error("a partials file must not be a page of its own")
	}
}

// The real templates: every statistics partial a later page reuses exists.
func TestStatsPartialsExistInTheEmbeddedTemplates(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	for _, name := range []string{"chart_bars", "chart_stacked", "chart_hist", "datatext", "datatable", "stats_figure", "stats_tabs", "stats_scope"} {
		if h.srv.renderer.pages["stats_view"].Lookup(name) == nil {
			t.Errorf("partial %q is not defined", name)
		}
	}
}
