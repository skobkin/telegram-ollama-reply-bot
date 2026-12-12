package historyd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
)

// headerValue is one gate header: absent, or present with a value.
type headerValue struct {
	name    string
	present bool
	value   string
}

func (v headerValue) apply(h http.Header, key string) {
	if v.present {
		h.Set(key, v.value)
	}
}

func present(name, value string) headerValue {
	return headerValue{name: name, present: true, value: value}
}
func absent() headerValue { return headerValue{name: "missing"} }

func TestGate(t *testing.T) {
	wrongToken := strings.Repeat("x", len(testToken))
	tokens := []headerValue{
		present("ok", "Bearer "+testToken),
		absent(),
		present("wrong", "Bearer "+wrongToken),
		present("wrong-length", "Bearer short"),
	}
	protocols := []headerValue{
		present("ok", testProtocol),
		absent(),
		present("wrong", "999"),
	}
	epochs := []headerValue{
		present("ok", testEpoch),
		absent(),
		present("empty", ""),
		present("stale", "epoch-0"),
	}
	rpcs := gateRPCs()

	for _, tok := range tokens {
		for _, proto := range protocols {
			for _, ep := range epochs {
				for _, rpc := range rpcs {
					name := "token=" + tok.name + "/protocol=" + proto.name + "/epoch=" + ep.name + "/" + rpc.name
					t.Run(name, func(t *testing.T) {
						rec := &spyRecorder{}
						_, hs := serveServer(t, newTestServer(t, spyConversations{rec}, spyImages{rec}, nil))
						var code connect.Code
						var reason string
						switch {
						case tok.name != "ok":
							code, reason = connect.CodeUnauthenticated, ReasonUnauthenticated
						case proto.name != "ok":
							code, reason = connect.CodeFailedPrecondition, ReasonProtocolMismatch
						case !rpc.exempt && ep.name != "ok":
							code, reason = connect.CodeFailedPrecondition, ReasonEpochChanged
						}
						header, err := rpc.call(t.Context(), noRedirectClient(hs), hs.URL, func(h http.Header) {
							tok.apply(h, "Authorization")
							proto.apply(h, HeaderProtocol)
							ep.apply(h, HeaderEpoch)
						})

						calls := rec.takeCalls()
						switch {
						case code == 0 && rpc.served:
							if err != nil {
								t.Fatalf("err = %v, want success", err)
							}
							if len(calls) != rpc.storeCalls {
								t.Errorf("store calls = %v, want %d", calls, rpc.storeCalls)
							}
							assertGateHeaders(t, header, true)
						case code == 0:
							// Past the gate a path that is not an RPC fails
							// in the mux, without a gate reason.
							if err == nil {
								t.Fatal("a non-RPC path succeeded")
							}
							if got := errorReason(t, connectError(t, err)); got != "" {
								t.Errorf("reason = %q, want none", got)
							}
						default:
							assertWireError(t, err, code, reason)
							if len(calls) != 0 {
								t.Errorf("store called through a rejected gate: %v", calls)
							}
							assertGateHeaders(t, connectError(t, err).Meta(), code != connect.CodeUnauthenticated)
						}
					})
				}
			}
		}
	}
}

// gateRPC is one target of the gate table.
type gateRPC struct {
	name string
	// exempt marks the one RPC whose epoch the gate does not check.
	exempt bool
	// served marks a real RPC; the others are paths that only look like
	// Hello and must get no exemption.
	served     bool
	storeCalls int
	call       func(ctx context.Context, hc *http.Client, url string, set func(http.Header)) (http.Header, error)
}

// unaryAt returns a gateRPC call that posts an empty Req to path.
func unaryAt[Req, Res any](path string) func(context.Context, *http.Client, string, func(http.Header)) (http.Header, error) {
	return func(ctx context.Context, hc *http.Client, url string, set func(http.Header)) (http.Header, error) {
		req := connect.NewRequest(new(Req))
		set(req.Header())
		res, err := connect.NewClient[Req, Res](hc, url+path).CallUnary(ctx, req)
		if err != nil {
			return nil, err
		}

		return res.Header(), nil
	}
}

func gateRPCs() []gateRPC {
	hello := historydv1connect.SystemServiceHelloProcedure

	return []gateRPC{
		{name: "Hello", exempt: true, served: true, call: unaryAt[historydv1.HelloRequest, historydv1.HelloResponse](hello)},
		{name: "Health", served: true, call: unaryAt[historydv1.HealthRequest, historydv1.HealthResponse](historydv1connect.SystemServiceHealthProcedure)},
		{name: "Overview", served: true, storeCalls: 1, call: func(ctx context.Context, hc *http.Client, url string, set func(http.Header)) (http.Header, error) {
			req := connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope})
			set(req.Header())
			res, err := historydv1connect.NewHistoryServiceClient(hc, url).Overview(ctx, req)
			if err != nil {
				return nil, err
			}

			return res.Header(), nil
		}},
		{name: "Hello trailing slash", call: unaryAt[historydv1.HelloRequest, historydv1.HelloResponse](hello + "/")},
		{name: "Hello double slash", call: unaryAt[historydv1.HelloRequest, historydv1.HelloResponse]("/" + hello)},
		{name: "Hello suffix", call: unaryAt[historydv1.HelloRequest, historydv1.HelloResponse](hello + "x")},
	}
}

// noRedirectClient returns hs's client without redirects, so a path the mux
// would clean stays the path the gate saw.
func noRedirectClient(hs *httptest.Server) *http.Client {
	hc := *hs.Client()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &hc
}

func TestGateRejectsDuplicateHeaders(t *testing.T) {
	for _, tc := range []struct {
		name   string
		key    string
		values []string
		reason string
	}{
		{"protocol twice", HeaderProtocol, []string{testProtocol, testProtocol}, ReasonProtocolMismatch},
		{"protocol good then bad", HeaderProtocol, []string{testProtocol, "999"}, ReasonProtocolMismatch},
		{"epoch twice", HeaderEpoch, []string{testEpoch, testEpoch}, ReasonEpochChanged},
		{"epoch good then stale", HeaderEpoch, []string{testEpoch, "epoch-0"}, ReasonEpochChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, c := serveSpyServer(t, nil)
			req := gated(connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))
			req.Header().Del(tc.key)
			for _, v := range tc.values {
				req.Header().Add(tc.key, v)
			}
			_, err := c.history.Overview(t.Context(), req)
			assertWireError(t, err, connect.CodeFailedPrecondition, tc.reason)
			if calls := rec.takeCalls(); len(calls) != 0 {
				t.Errorf("store called: %v", calls)
			}
		})
	}
}

// assertGateHeaders checks that the protocol and epoch response headers are
// present (with the daemon's values) or absent.
func assertGateHeaders(t *testing.T, h http.Header, want bool) {
	t.Helper()
	gotProto, gotEpoch := h.Get(HeaderProtocol), h.Get(HeaderEpoch)
	if want {
		if gotProto != testProtocol || gotEpoch != testEpoch {
			t.Errorf("response headers protocol=%q epoch=%q, want %q %q", gotProto, gotEpoch, testProtocol, testEpoch)
		}

		return
	}
	if h.Values(HeaderProtocol) != nil || h.Values(HeaderEpoch) != nil {
		t.Errorf("response headers leak to an unauthenticated caller: protocol=%q epoch=%q", gotProto, gotEpoch)
	}
}

func TestTokenCompareIsConstantTimeShape(t *testing.T) {
	check := newTokenChecker(testToken)
	for _, tc := range []struct {
		name   string
		values []string
		want   bool
	}{
		{"exact", []string{"Bearer " + testToken}, true},
		{"absent", nil, false},
		{"empty", []string{""}, false},
		{"scheme only", []string{"Bearer"}, false},
		{"scheme and space", []string{"Bearer "}, false},
		{"lower-case scheme", []string{"bearer " + testToken}, false},
		{"upper-case scheme", []string{"BEARER " + testToken}, false},
		{"other scheme", []string{"Basic " + testToken}, false},
		{"double space", []string{"Bearer  " + testToken}, false},
		{"tab", []string{"Bearer\t" + testToken}, false},
		{"trailing space", []string{"Bearer " + testToken + " "}, false},
		{"bare token", []string{testToken}, false},
		{"shorter", []string{"Bearer " + testToken[:len(testToken)-1]}, false},
		{"longer", []string{"Bearer " + testToken + "x"}, false},
		{"one byte", []string{"Bearer x"}, false},
		{"very long", []string{"Bearer " + strings.Repeat("y", 4096)}, false},
		{"same length", []string{"Bearer " + strings.Repeat("z", len(testToken))}, false},
		{"two headers", []string{"Bearer " + testToken, "Bearer " + testToken}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for _, v := range tc.values {
				h.Add("Authorization", v)
			}
			if got := check.ok(h); got != tc.want {
				t.Errorf("ok(%q) = %v, want %v", tc.values, got, tc.want)
			}
		})
	}
}

// spyBody records whether anything read the request body.
type spyBody struct {
	mu   sync.Mutex
	r    io.Reader
	read bool
}

func (b *spyBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	b.read = true
	b.mu.Unlock()

	return b.r.Read(p)
}

func (b *spyBody) Close() error { return nil }

func (b *spyBody) wasRead() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.read
}

func TestBadTokenWithHugeBodyIsRejectedBeforeDecode(t *testing.T) {
	for _, auth := range []string{"", "Bearer wrong", "Bearer " + strings.Repeat("x", len(testToken))} {
		t.Run(auth, func(t *testing.T) {
			rec := &spyRecorder{}
			srv := newTestServer(t, spyConversations{rec}, spyImages{rec}, nil)
			body := &spyBody{r: bytes.NewReader(bytes.Repeat([]byte{0xff}, MaxRequestBytes))}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, historydv1connect.HistoryServiceAppendMessageProcedure, body)
			req.Body = body
			req.ContentLength = MaxRequestBytes
			req.Header.Set("Content-Type", "application/proto")
			req.Header.Set(HeaderProtocol, testProtocol)
			req.Header.Set(HeaderEpoch, testEpoch)
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, req)

			if w.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401", w.Code)
			}
			if body.wasRead() {
				t.Error("the request body was read before the gate passed")
			}
			if calls := rec.takeCalls(); len(calls) != 0 {
				t.Errorf("store called: %v", calls)
			}
			if !strings.Contains(w.Body.String(), `"unauthenticated"`) {
				t.Errorf("body = %q, want a Connect unauthenticated error", w.Body.String())
			}
		})
	}
}

func TestUnknownPathWithoutTokenIsUnauthenticated(t *testing.T) {
	srv := newTestServer(t, spyConversations{&spyRecorder{}}, spyImages{&spyRecorder{}}, nil)
	_, hs := serveServer(t, srv)

	unknown := connect.NewClient[historydv1.HelloRequest, historydv1.HelloResponse](hs.Client(), hs.URL+"/historyd.v1.NopeService/Probe")
	_, err := unknown.CallUnary(t.Context(), connect.NewRequest(&historydv1.HelloRequest{}))
	assertWireError(t, err, connect.CodeUnauthenticated, ReasonUnauthenticated)

	for _, path := range []string{"/", "/metrics", "/historyd.v1.SystemService/"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, hs.URL+path, http.NoBody)
		res, err := hs.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s status = %d, want 401", path, res.StatusCode)
		}
		if res.Header.Get(HeaderEpoch) != "" {
			t.Errorf("GET %s leaks the epoch", path)
		}
	}

	// With a good token an unknown path is an ordinary not-found.
	req := connect.NewRequest(&historydv1.HelloRequest{})
	_, err = unknown.CallUnary(t.Context(), gated(req))
	if got := connectError(t, err).Code(); got != connect.CodeUnimplemented && got != connect.CodeNotFound {
		t.Errorf("authenticated unknown path code = %v", got)
	}
}

func TestAuthFailuresAreLoggedWithoutSecrets(t *testing.T) {
	var logs syncBuffer
	_, c := serveSpyServer(t, debugLogger(&logs))
	wrongToken := "presented-wrong-token-" + sentinel
	for _, auth := range []string{"", "Bearer " + wrongToken, "bearer " + testToken, "Bearer  " + testToken} {
		req := connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope})
		setGoodHeaders(req.Header())
		req.Header().Del("Authorization")
		if auth != "" {
			req.Header().Set("Authorization", auth)
		}
		_, err := c.history.Overview(t.Context(), req)
		assertWireError(t, err, connect.CodeUnauthenticated, ReasonUnauthenticated)
	}
	req := connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope})
	setGoodHeaders(req.Header())
	req.Header().Set(HeaderEpoch, sentinel)
	_, err := c.history.Overview(t.Context(), req)
	assertWireError(t, err, connect.CodeFailedPrecondition, ReasonEpochChanged)

	out := logs.String()
	for _, secret := range []string{testToken, wrongToken, sentinel} {
		if strings.Contains(out, secret) {
			t.Errorf("logs carry %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "reason="+ReasonUnauthenticated) || !strings.Contains(out, "reason="+ReasonEpochChanged) {
		t.Errorf("gate failures not logged:\n%s", out)
	}
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Errorf("WARN lines = %d, want 1 per minute:\n%s", n, out)
	}
}

func TestGateFailureWarnsAtMostOncePerMinute(t *testing.T) {
	var logs syncBuffer
	clock := &fakeClock{t: baseTime}
	gl := newGateLog(debugLogger(&logs), clock.Now)
	ctx := context.Background()
	for range 5 {
		gl.reject(ctx, ReasonUnauthenticated, "Overview")
	}
	clock.Advance(59 * time.Second)
	gl.reject(ctx, ReasonProtocolMismatch, "Overview")
	clock.Advance(2 * time.Second)
	gl.reject(ctx, ReasonEpochChanged, "Hello")

	out := logs.String()
	if n := strings.Count(out, "level=WARN"); n != 2 {
		t.Fatalf("WARN lines = %d, want 2:\n%s", n, out)
	}
	if n := strings.Count(out, "level=DEBUG"); n != 7 {
		t.Errorf("DEBUG lines = %d, want 7:\n%s", n, out)
	}
	// The first WARN line counts its own rejection; the second counts the
	// six since, per reason.
	for _, want := range []string{
		`msg="historyd requests rejected" rejected.UNAUTHENTICATED=1` + "\n",
		`msg="historyd requests rejected" rejected.EPOCH_CHANGED=1 rejected.PROTOCOL_MISMATCH=1 rejected.UNAUTHENTICATED=4` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks WARN line %q:\n%s", want, out)
		}
	}
}
