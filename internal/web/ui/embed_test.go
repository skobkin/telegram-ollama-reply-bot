package ui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAssetsAreContentHashed(t *testing.T) {
	t.Parallel()

	a, err := newAssets(fstest.MapFS{"app.css": {Data: []byte("a{}")}, "x.js": {Data: []byte("1")}})
	if err != nil {
		t.Fatal(err)
	}

	css, err := a.URL("app.css")
	if err != nil || !strings.HasPrefix(css, "/static/app.") || !strings.HasSuffix(css, ".css") || css == "/static/app.css" {
		t.Fatalf("URL = %q, %v", css, err)
	}

	changed, _ := newAssets(fstest.MapFS{"app.css": {Data: []byte("b{}")}})
	other, _ := changed.URL("app.css")

	if css == other {
		t.Fatal("different content must give a different URL")
	}

	if _, err := a.URL("missing.css"); err == nil {
		t.Fatal("unknown asset resolved")
	}

	if got := strings.Join(a.Names(), ","); got != "app.css,x.js" {
		t.Fatalf("Names = %q", got)
	}
}

// The static route matches one path segment, so a nested file could never be
// served: it must fail the build of the assets instead.
func TestNestedAssetsAreRejected(t *testing.T) {
	t.Parallel()

	if _, err := newAssets(fstest.MapFS{"app.css": {Data: []byte("a{}")}, "sub/x.js": {Data: []byte("1")}}); err == nil {
		t.Fatal("a nested static file must be an error")
	}
}

func TestServeFile(t *testing.T) {
	t.Parallel()

	a, _ := newAssets(fstest.MapFS{"app.css": {Data: []byte("a{}")}})
	u, _ := a.URL("app.css")

	rec := httptest.NewRecorder()
	a.ServeFile(rec, httptest.NewRequest(http.MethodGet, u, nil), strings.TrimPrefix(u, StaticPrefix))

	if rec.Code != http.StatusOK || rec.Body.String() != "a{}" ||
		rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") || rec.Header().Get("ETag") == "" {
		t.Fatalf("got %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}

	for _, name := range []string{"app.css", "app.000000000000.css", "../x"} {
		rec := httptest.NewRecorder()
		a.ServeFile(rec, httptest.NewRequest(http.MethodGet, "/static/"+name, nil), name)

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", name, rec.Code)
		}
	}
}

func TestEmbeddedFilesExist(t *testing.T) {
	t.Parallel()

	a, err := NewAssets()
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"app.css", "app.js"} {
		if _, err := a.URL(name); err != nil {
			t.Errorf("embedded asset %s: %v", name, err)
		}
	}

	for _, name := range []string{"layout.html", "login.html", "refused.html", "error.html", "status.html"} {
		if _, err := fs.Stat(Templates(), name); err != nil {
			t.Errorf("embedded template %s: %v", name, err)
		}
	}
}
