package fetch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchAcceptsURLsWithFragments(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		suffix      string
		wantRequest string
	}{
		"after a path":  {suffix: "/doc#part", wantRequest: "/doc"},
		"after a query": {suffix: "?x=1#part", wantRequest: "/?x=1"},
		"after a host":  {suffix: "#part", wantRequest: "/"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			requested := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requested <- r.RequestURI
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, "<html><body><p>hello</p></body></html>")
			}))
			defer server.Close()

			if _, err := newTestFetcher(t, nil).Fetch(context.Background(), server.URL+tc.suffix, Limits{}); err != nil {
				t.Fatalf("Fetch returned error: %v", err)
			}

			if got := <-requested; got != tc.wantRequest {
				t.Fatalf("server received %q, want %q", got, tc.wantRequest)
			}
		})
	}
}
