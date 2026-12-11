package fetch

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"
)

// serveBody answers every request with one content type (nil header value
// means none at all, which also stops net/http from sniffing one) and body.
func serveBody(t *testing.T, contentType string, body []byte, seen *http.Header) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			*seen = r.Header.Clone()
		}
		if contentType == "" {
			w.Header()["Content-Type"] = nil
		} else {
			w.Header().Set("Content-Type", contentType)
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	return server
}

func TestFetchStillRejectsFeedTypesOnTheArticlePath(t *testing.T) {
	t.Parallel()

	for _, contentType := range []string{
		"application/rss+xml", "application/atom+xml", "application/xml", "text/xml",
		"application/feed+json", "application/json", "text/plain", "application/octet-stream",
	} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()

			var seen http.Header
			server := serveBody(t, contentType, []byte(`<?xml version="1.0"?><rss version="2.0"></rss>`), &seen)
			f := newTestFetcher(t, nil)

			_, err := f.Fetch(context.Background(), server.URL, Limits{})
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "not an html document") {
				t.Fatalf("err = %v, want ErrUnsupported (not an html document)", err)
			}
			if accept := seen.Get("Accept"); accept != "text/html, application/xhtml+xml" {
				t.Fatalf("article Accept header changed: %q", accept)
			}
		})
	}
}

func TestFetchFeedAcceptsFeedTypesAndReturnsRawBytes(t *testing.T) {
	t.Parallel()

	// A windows-1251 document: the fetcher must hand it over untouched so the
	// XML parser can honor the prolog's declaration.
	doc, err := charmap.Windows1251.NewEncoder().String(`<?xml version="1.0" encoding="windows-1251"?><rss version="2.0"><channel><title>Новости</title></channel></rss>`)
	if err != nil {
		t.Fatal(err)
	}

	for _, contentType := range []string{
		"application/rss+xml; charset=windows-1251", "application/atom+xml", "application/rdf+xml",
		"application/feed+json", "application/json", "application/xml", "text/xml",
	} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()

			var seen http.Header
			server := serveBody(t, contentType, []byte(doc), &seen)
			f := newTestFetcher(t, nil)

			page, err := f.FetchFeed(context.Background(), server.URL, Limits{UserAgent: "feed-agent/1"})
			if err != nil {
				t.Fatalf("FetchFeed: %v", err)
			}
			if !page.IsFeed || page.URL != server.URL || page.ContentType != contentType || !bytes.Equal(page.Body, []byte(doc)) {
				t.Fatalf("page = %+v", page)
			}
			if accept := seen.Get("Accept"); !strings.Contains(accept, "application/rss+xml") || !strings.Contains(accept, "application/atom+xml") || strings.HasPrefix(accept, "text/html") {
				t.Fatalf("Accept = %q", accept)
			}
			if seen.Get("User-Agent") != "feed-agent/1" {
				t.Fatalf("user agent = %q", seen.Get("User-Agent"))
			}
		})
	}
}

func TestFetchFeedRejectsHTMLAndOtherTypes(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ contentType, body string }{
		"html":                   {"text/html; charset=utf-8", "<html><body>hi</body></html>"},
		"xhtml":                  {"application/xhtml+xml", "<html></html>"},
		"image":                  {"image/png", "\x89PNG"},
		"plain text article":     {"text/plain", "just words, not a feed"},
		"plain text with html":   {"text/plain", "  <!DOCTYPE HTML><html></html>"},
		"octet stream with html": {"application/octet-stream", "<html><head></head></html>"},
		"untyped words":          {"", "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := serveBody(t, tc.contentType, []byte(tc.body), nil)
			f := newTestFetcher(t, nil)

			if _, err := f.FetchFeed(context.Background(), server.URL, Limits{}); !errors.Is(err, ErrNotFeed) {
				t.Fatalf("err = %v, want ErrNotFeed", err)
			}
		})
	}
}

// Servers often serve feeds as text/plain, octet-stream or without a type;
// those are taken only when the body starts like XML or JSON.
func TestFetchFeedSniffsMislabeledFeeds(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ contentType, body string }{
		"text/plain xml":     {"text/plain; charset=utf-8", `<?xml version="1.0"?><rss></rss>`},
		"octet-stream xml":   {"application/octet-stream", "\xef\xbb\xbf\n  <rss version=\"2.0\"></rss>"},
		"untyped json":       {"", ` {"version":"https://jsonfeed.org/version/1.1","items":[]}`},
		"text/plain atom":    {"text/plain", `<feed xmlns="http://www.w3.org/2005/Atom"></feed>`},
		"text/plain rdf upc": {"text/plain", `<RDF></RDF>`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := serveBody(t, tc.contentType, []byte(tc.body), nil)
			f := newTestFetcher(t, nil)

			page, err := f.FetchFeed(context.Background(), server.URL, Limits{})
			if err != nil || !page.IsFeed || string(page.Body) != tc.body {
				t.Fatalf("page = %+v, err = %v", page, err)
			}
		})
	}
}

func TestFetchFeedAppliesTheSharedLimitsAndPolicy(t *testing.T) {
	t.Parallel()

	t.Run("body limit", func(t *testing.T) {
		t.Parallel()

		server := serveBody(t, "application/rss+xml", bytes.Repeat([]byte("a"), 4096), nil)
		f := newTestFetcher(t, nil)

		if _, err := f.FetchFeed(context.Background(), server.URL, Limits{MaxBodyBytes: 1024}); !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("err = %v, want ErrBodyTooLarge", err)
		}
	})

	t.Run("private redirect", func(t *testing.T) {
		t.Parallel()

		var target string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		}))
		defer server.Close()
		f := newTestFetcher(t, func(_ *Options, f *Fetcher) {
			f.resolver = &stubResolver{hosts: map[string][]net.IPAddr{
				"private.example": {net.IPAddr{IP: net.ParseIP("192.168.5.5")}},
			}}
		})
		target = "http://private.example/feed.xml"

		if _, err := f.FetchFeed(context.Background(), server.URL, Limits{}); !errors.Is(err, ErrBlocked) {
			t.Fatalf("err = %v, want ErrBlocked", err)
		}
	})

	t.Run("redirect budget", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", r.URL.Path+"x")
			w.WriteHeader(http.StatusFound)
		}))
		defer server.Close()
		f := newTestFetcher(t, nil)

		if _, err := f.FetchFeed(context.Background(), server.URL+"/", Limits{MaxRedirects: 2}); !errors.Is(err, ErrRedirectLimit) {
			t.Fatalf("err = %v, want ErrRedirectLimit", err)
		}
	})

	t.Run("default policy blocks loopback", func(t *testing.T) {
		t.Parallel()

		server := serveBody(t, "application/rss+xml", []byte("<rss/>"), nil)
		f, err := New(Options{}, testLogger())
		if err != nil {
			t.Fatal(err)
		}
		transportProxy(f, nil)

		if _, err := f.FetchFeed(context.Background(), server.URL, Limits{}); !errors.Is(err, ErrBlocked) {
			t.Fatalf("err = %v, want ErrBlocked", err)
		}
	})

	t.Run("unsupported scheme", func(t *testing.T) {
		t.Parallel()

		f := newTestFetcher(t, nil)
		if _, err := f.FetchFeed(context.Background(), "ftp://example.com/feed", Limits{}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("err = %v, want ErrUnsupported", err)
		}
	})

	t.Run("bad status", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "gone", http.StatusGone)
		}))
		defer server.Close()
		f := newTestFetcher(t, nil)

		_, err := f.FetchFeed(context.Background(), server.URL, Limits{})
		if err == nil || errors.Is(err, ErrNotFeed) || !strings.Contains(err.Error(), "unexpected status") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestFetchPageOrFeed(t *testing.T) {
	t.Parallel()

	t.Run("html is decoded", func(t *testing.T) {
		t.Parallel()

		body, err := charmap.Windows1251.NewEncoder().String("<html><body>Привет</body></html>")
		if err != nil {
			t.Fatal(err)
		}
		var seen http.Header
		server := serveBody(t, "text/html; charset=windows-1251", []byte(body), &seen)
		f := newTestFetcher(t, nil)

		page, err := f.FetchPageOrFeed(context.Background(), server.URL, Limits{})
		if err != nil || page.IsFeed || !strings.Contains(string(page.Body), "Привет") {
			t.Fatalf("page = %+v, err = %v", page, err)
		}
		if !strings.HasPrefix(seen.Get("Accept"), "text/html") {
			t.Fatalf("Accept = %q", seen.Get("Accept"))
		}
	})

	t.Run("feed is raw", func(t *testing.T) {
		t.Parallel()

		server := serveBody(t, "application/atom+xml", []byte(`<feed xmlns="http://www.w3.org/2005/Atom"/>`), nil)
		f := newTestFetcher(t, nil)

		page, err := f.FetchPageOrFeed(context.Background(), server.URL, Limits{})
		if err != nil || !page.IsFeed {
			t.Fatalf("page = %+v, err = %v", page, err)
		}
	})

	t.Run("other types fail", func(t *testing.T) {
		t.Parallel()

		server := serveBody(t, "image/png", []byte("x"), nil)
		f := newTestFetcher(t, nil)

		if _, err := f.FetchPageOrFeed(context.Background(), server.URL, Limits{}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("err = %v, want ErrUnsupported", err)
		}
	})

	t.Run("mislabeled html is read as a page", func(t *testing.T) {
		t.Parallel()

		for name, contentType := range map[string]string{
			"text/plain":   "text/plain; charset=windows-1251",
			"octet-stream": "application/octet-stream",
			"untyped":      "",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				body, err := charmap.Windows1251.NewEncoder().String(
					`<!DOCTYPE html><html><head><meta charset="windows-1251"></head><body>Привет</body></html>`)
				if err != nil {
					t.Fatal(err)
				}
				server := serveBody(t, contentType, []byte(body), nil)
				f := newTestFetcher(t, nil)

				page, err := f.FetchPageOrFeed(context.Background(), server.URL, Limits{})
				if err != nil || page.IsFeed || !strings.Contains(string(page.Body), "Привет") {
					t.Fatalf("page = %+v, err = %v", page, err)
				}
			})
		}
	})

	t.Run("mislabeled non-feed text fails", func(t *testing.T) {
		t.Parallel()

		server := serveBody(t, "text/plain", []byte("hello"), nil)
		f := newTestFetcher(t, nil)

		if _, err := f.FetchPageOrFeed(context.Background(), server.URL, Limits{}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("err = %v, want ErrUnsupported", err)
		}
	})
}

func TestLooksLikeFeed(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]bool{
		"":                               false,
		"   ":                            false,
		"<?xml version=\"1.0\"?>":        true,
		"{\"items\":[]}":                 true,
		"\xef\xbb\xbf<rss>":              true,
		"<HTML>":                         false,
		"<!DOCTYPE html>":                false,
		"<!doctype HTML PUBLIC>":         false,
		"[1,2]":                          false,
		"plain":                          false,
		"<html lang=en>":                 false,
		"<!-- c --><rss></rss>":          true,
		strings.Repeat(" ", 10) + "<rss": true,
	} {
		if got := looksLikeFeed([]byte(body)); got != want {
			t.Errorf("looksLikeFeed(%q) = %v, want %v", body, got, want)
		}
	}
}
