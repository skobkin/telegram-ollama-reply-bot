package fetch

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// countingResolver records the looked-up hosts and answers with lookup.
type countingResolver struct {
	lookup func(ctx context.Context, host string) ([]net.IPAddr, error)

	mu    sync.Mutex
	hosts []string
}

func (r *countingResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	r.mu.Lock()
	r.hosts = append(r.hosts, host)
	r.mu.Unlock()

	return r.lookup(ctx, host)
}

func (r *countingResolver) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.hosts...)
}

func answers(ips ...string) func(context.Context, string) ([]net.IPAddr, error) {
	return func(context.Context, string) ([]net.IPAddr, error) {
		addrs := make([]net.IPAddr, 0, len(ips))
		for _, ip := range ips {
			addrs = append(addrs, net.IPAddr{IP: net.ParseIP(ip)})
		}

		return addrs, nil
	}
}

// blockUntilDone is a DNS server that never answers.
func blockUntilDone(ctx context.Context, _ string) ([]net.IPAddr, error) {
	<-ctx.Done()

	return nil, &net.DNSError{Err: ctx.Err().Error(), IsTimeout: true}
}

// fakeProxy records what reaches it. A plain request for a host named in
// redirects gets a redirect to the mapped URL, everything else a page.
type fakeProxy struct {
	redirects map[string]string

	mu   sync.Mutex
	seen []string
}

func (p *fakeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.seen = append(p.seen, r.Host)
	p.mu.Unlock()

	if target, ok := p.redirects[r.URL.Host]; ok {
		http.Redirect(w, r, target, http.StatusFound)

		return
	}
	w.Header().Set("Content-Type", "text/html")
	_, _ = io.WriteString(w, "<html><body>via proxy</body></html>")
}

func (p *fakeProxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.seen...)
}

// newProxiedFetcher builds a fetcher that sends HTTP and HTTPS through proxy.
// It mutates the environment, so its tests must not call t.Parallel.
func newProxiedFetcher(t *testing.T, proxy *fakeProxy, opts Options, resolver ipResolver) *Fetcher {
	t.Helper()

	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	t.Setenv("HTTP_PROXY", server.URL)
	t.Setenv("HTTPS_PROXY", server.URL)
	t.Setenv("NO_PROXY", "")

	f, err := New(opts, testLogger())
	if err != nil {
		t.Fatalf("New returned error: %v", err)
	}
	f.resolver = resolver

	return f
}

func TestProxiedFetchRefusesDeniedAnswers(t *testing.T) {
	cases := []struct {
		name string
		url  string
		ips  []string
	}{
		{"private", "http://site.example/page", []string{"10.1.2.3"}},
		{"private over https", "https://site.example/page", []string{"10.1.2.3"}},
		{"mixed", "http://site.example/page", []string{"93.184.216.34", "127.0.0.1"}},
		{"operator range", "http://site.example/page", []string{"203.0.113.7"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proxy := &fakeProxy{}
			f := newProxiedFetcher(t, proxy, Options{DenyCIDRs: []string{"203.0.113.0/24"}},
				&countingResolver{lookup: answers(tc.ips...)})

			_, err := f.Fetch(context.Background(), tc.url, Limits{})
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("expected ErrBlocked, got %v", err)
			}
			if got := proxy.requests(); len(got) != 0 {
				t.Fatalf("refused destination reached the proxy: %q", got)
			}
		})
	}
}

func TestProxiedFetchChecksRedirects(t *testing.T) {
	proxy := &fakeProxy{redirects: map[string]string{"public.example": "http://private.example/landing"}}
	resolver := &countingResolver{lookup: func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host == "private.example" {
			return answers("192.168.5.5")(ctx, host)
		}

		return answers("93.184.216.34")(ctx, host)
	}}
	f := newProxiedFetcher(t, proxy, Options{}, resolver)

	_, err := f.Fetch(context.Background(), "http://public.example/page", Limits{})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("expected ErrBlocked for the redirect target, got %v", err)
	}
	if got := proxy.requests(); len(got) != 1 || got[0] != "public.example" {
		t.Fatalf("only the first hop may reach the proxy, got %q", got)
	}
}

// The lookup asks for the name the destination is reached by: IDNA-mapped,
// without a trailing dot. Address literals need no lookup.
func TestProxiedFetchLooksUpTheMappedName(t *testing.T) {
	proxy := &fakeProxy{}
	resolver := &countingResolver{lookup: answers("93.184.216.34")}
	f := newProxiedFetcher(t, proxy, Options{}, resolver)

	for _, raw := range []string{"http://BÜCHER.example./page", "http://93.184.216.34/page"} {
		if _, err := f.Fetch(context.Background(), raw, Limits{}); err != nil {
			t.Fatalf("Fetch(%q) returned error: %v", raw, err)
		}
	}

	if got := resolver.seen(); len(got) != 1 || got[0] != "xn--bcher-kva.example" {
		t.Fatalf("unexpected lookups: %q", got)
	}
}

func TestProxiedFetchAllowsFailedLookups(t *testing.T) {
	cases := map[string]func(context.Context, string) ([]net.IPAddr, error){
		"error": func(context.Context, string) ([]net.IPAddr, error) {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		},
		"no addresses": answers(),
	}

	for name, lookup := range cases {
		t.Run(name, func(t *testing.T) {
			proxy := &fakeProxy{redirects: map[string]string{"first.example": "http://second.example/landing"}}
			resolver := &countingResolver{lookup: lookup}
			f := newProxiedFetcher(t, proxy, Options{}, resolver)

			if _, err := f.Fetch(context.Background(), "http://first.example/page", Limits{}); err != nil {
				t.Fatalf("a failed lookup must not block the fetch: %v", err)
			}
			// Only a timeout stops further lookups.
			if got := resolver.seen(); len(got) != 2 {
				t.Fatalf("expected a lookup per hop, got %q", got)
			}
		})
	}
}

func TestProxiedFetchLookupTimeoutCostsOneLookupPerFetch(t *testing.T) {
	proxy := &fakeProxy{redirects: map[string]string{
		"first.example":  "http://second.example/landing",
		"second.example": "http://third.example/landing",
	}}
	resolver := &countingResolver{lookup: blockUntilDone}
	f := newProxiedFetcher(t, proxy, Options{}, resolver)
	f.proxyLookupTimeout = 20 * time.Millisecond

	for fetch := 1; fetch <= 2; fetch++ {
		if _, err := f.Fetch(context.Background(), "http://first.example/page", Limits{}); err != nil {
			t.Fatalf("a lookup timeout must not block the fetch: %v", err)
		}
		if got := resolver.seen(); len(got) != fetch {
			t.Fatalf("after fetch %d expected %d lookups, got %q", fetch, fetch, got)
		}
	}
	if got := proxy.requests(); len(got) != 6 {
		t.Fatalf("expected every hop to reach the proxy, got %q", got)
	}
}

// A lookup that ends because the fetch itself ended is not a failure to allow.
func TestProxiedFetchCancelledDuringLookup(t *testing.T) {
	cases := []struct {
		name   string
		limits Limits
		cancel bool
		want   error
	}{
		{"caller cancels", Limits{}, true, context.Canceled},
		{"fetch deadline", Limits{Timeout: 20 * time.Millisecond}, false, context.DeadlineExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			proxy := &fakeProxy{}
			f := newProxiedFetcher(t, proxy, Options{}, &countingResolver{
				lookup: func(lookupCtx context.Context, host string) ([]net.IPAddr, error) {
					if tc.cancel {
						cancel()
					}

					return blockUntilDone(lookupCtx, host)
				},
			})

			_, err := f.Fetch(ctx, "http://site.example/page", tc.limits)
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			if got := proxy.requests(); len(got) != 0 {
				t.Fatalf("ended fetch reached the proxy: %q", got)
			}
		})
	}
}

func TestProxiedFetchDNSCheckDisabled(t *testing.T) {
	proxy := &fakeProxy{}
	resolver := &countingResolver{lookup: answers("10.1.2.3")}
	f := newProxiedFetcher(t, proxy, Options{DisableProxyDNSCheck: true}, resolver)

	if _, err := f.Fetch(context.Background(), "http://site.example/page", Limits{}); err != nil {
		t.Fatalf("Fetch returned error: %v", err)
	}
	if got := resolver.seen(); len(got) != 0 {
		t.Fatalf("expected no lookups, got %q", got)
	}

	// The name rules do not depend on the switch.
	_, err := f.Fetch(context.Background(), "http://printer.local/page", Limits{})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("expected ErrBlocked for a local name, got %v", err)
	}
}
