package historyd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state"
)

func TestRequestOverMaxIsRejected(t *testing.T) {
	rec, c := serveSpyServer(t, nil)
	req := gated(connect.NewRequest(&historydv1.AppendMessageRequest{
		Scope:   testScope,
		Message: &historydv1.Message{MessageId: 1, Text: strings.Repeat("a", 5<<20)},
	}))
	_, err := c.history.AppendMessage(t.Context(), req)
	assertWireError(t, err, connect.CodeResourceExhausted, ReasonRequestTooLarge)
	if calls := rec.takeCalls(); len(calls) != 0 {
		t.Errorf("store called with an over-limit request: %v", calls)
	}
}

// overMaxAppend returns an AppendMessage request that encodes past
// MaxRequestBytes.
func overMaxAppend() *historydv1.AppendMessageRequest {
	return &historydv1.AppendMessageRequest{
		Scope:   testScope,
		Message: &historydv1.Message{MessageId: 1, Text: strings.Repeat("a", MaxRequestBytes+1<<20)},
	}
}

// TestChunkedRequestOverMaxIsRejected sends a body without a declared length,
// which the gate cannot size: Connect's read limit must stop it.
func TestChunkedRequestOverMaxIsRejected(t *testing.T) {
	rec := &spyRecorder{}
	_, hs := serveServer(t, newTestServer(t, spyConversations{rec}, spyImages{rec}, nil))
	payload, err := proto.Marshal(overMaxAppend())
	if err != nil {
		t.Fatal(err)
	}
	// A reader of unknown length makes the transport send it chunked.
	body := struct{ io.Reader }{bytes.NewReader(payload)}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, hs.URL+historydv1connect.HistoryServiceAppendMessageProcedure, body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = -1
	setGoodHeaders(req.Header)
	req.Header.Set("Content-Type", "application/proto")
	req.Header.Set("Connect-Protocol-Version", "1")
	res, err := hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var wire struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(res.Body).Decode(&wire); err != nil {
		t.Fatal(err)
	}
	if wire.Code != connect.CodeResourceExhausted.String() {
		t.Errorf("code = %q (HTTP %d), want resource_exhausted", wire.Code, res.StatusCode)
	}
	if calls := rec.takeCalls(); len(calls) != 0 {
		t.Errorf("store called with an over-limit request: %v", calls)
	}
}

// TestGzipRequestOverMaxIsRejected sends a small compressed body that
// decompresses past the limit: the declared length passes the gate, Connect's
// read limit must stop it.
func TestGzipRequestOverMaxIsRejected(t *testing.T) {
	rec := &spyRecorder{}
	_, hs := serveServer(t, newTestServer(t, spyConversations{rec}, spyImages{rec}, nil))
	client := historydv1connect.NewHistoryServiceClient(hs.Client(), hs.URL, connect.WithSendGzip())
	_, err := client.AppendMessage(t.Context(), gated(connect.NewRequest(overMaxAppend())))
	if err == nil {
		t.Fatal("err = nil, want ResourceExhausted")
	}
	if got := connectError(t, err).Code(); got != connect.CodeResourceExhausted {
		t.Errorf("code = %v, want %v", got, connect.CodeResourceExhausted)
	}
	if calls := rec.takeCalls(); len(calls) != 0 {
		t.Errorf("store called with an over-limit request: %v", calls)
	}
}

// bigTail returns a tail larger than MaxResponseBytes from ReadTail.
type bigTail struct{ spyConversations }

func (b bigTail) ReadTail(context.Context, state.ConversationScope, state.TailQuery) (state.Tail, error) {
	msgs := make([]state.Message, 20)
	for i := range msgs {
		msgs[i] = state.Message{MessageID: i + 1, Text: strings.Repeat("m", 1<<20)}
	}

	return state.Tail{Messages: msgs}, b.hit("ReadTail")
}

func TestResponseOverMaxIsAnErrorNotATruncation(t *testing.T) {
	rec := &spyRecorder{}
	c, _ := serveServer(t, newTestServer(t, bigTail{spyConversations{rec}}, spyImages{rec}, nil))
	res, err := c.history.ReadTail(t.Context(), gated(connect.NewRequest(&historydv1.ReadTailRequest{Scope: testScope})))
	assertWireError(t, err, connect.CodeResourceExhausted, ReasonResponseTooLarge)
	if res != nil {
		t.Errorf("got a response next to the error: %d messages", len(res.Msg.GetTail().GetMessages()))
	}
	if calls := rec.takeCalls(); len(calls) != 1 {
		t.Errorf("store calls = %v, want one ReadTail", calls)
	}
}

// deadlineSpy records the context deadline Overview sees.
type deadlineSpy struct {
	spyConversations
	mu       *sync.Mutex
	deadline *time.Time
	ok       *bool
}

func (d deadlineSpy) Overview(ctx context.Context, scope state.ConversationScope) (state.Overview, error) {
	d.mu.Lock()
	*d.deadline, *d.ok = ctx.Deadline()
	d.mu.Unlock()

	return d.spyConversations.Overview(ctx, scope)
}

func serveDeadlineSpy(t *testing.T) (testClients, func() (time.Time, bool)) {
	t.Helper()
	var (
		mu       sync.Mutex
		deadline time.Time
		ok       bool
	)
	rec := &spyRecorder{}
	conv := deadlineSpy{spyConversations: spyConversations{rec}, mu: &mu, deadline: &deadline, ok: &ok}
	c, _ := serveServer(t, newTestServer(t, conv, spyImages{rec}, nil))

	return c, func() (time.Time, bool) {
		mu.Lock()
		defer mu.Unlock()

		return deadline, ok
	}
}

// assertDeadlineWithin checks that a deadline set during [start, end] is
// want after the moment it was set: no later than end+want, and not much
// earlier than start+want.
func assertDeadlineWithin(t *testing.T, deadline, start, end time.Time, want time.Duration) {
	t.Helper()
	if deadline.After(end.Add(want)) || deadline.Before(start.Add(want-3*time.Second)) {
		t.Errorf("deadline %v after the call started, want about %v", deadline.Sub(start), want)
	}
}

func TestStoreContextCeilingReachesTheEngine(t *testing.T) {
	c, seen := serveDeadlineSpy(t)
	start := time.Now()
	if _, err := c.history.Overview(context.Background(), gated(connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))); err != nil {
		t.Fatal(err)
	}
	deadline, ok := seen()
	if !ok {
		t.Fatal("the store saw no deadline")
	}
	assertDeadlineWithin(t, deadline, start, time.Now(), RequestTimeout)
}

func TestRequestContextCeiling(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client time.Duration
		want   time.Duration
	}{
		{"longer client deadline is capped", time.Hour, RequestTimeout},
		{"shorter client deadline stays", 5 * time.Second, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, seen := serveDeadlineSpy(t)
			ctx, cancel := context.WithTimeout(t.Context(), tc.client)
			defer cancel()
			start := time.Now()
			if _, err := c.history.Overview(ctx, gated(connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope}))); err != nil {
				t.Fatal(err)
			}
			deadline, ok := seen()
			if !ok {
				t.Fatal("the handler saw no deadline")
			}
			assertDeadlineWithin(t, deadline, start, time.Now(), tc.want)
		})
	}
}

// panicky panics in Overview with a value that carries content.
type panicky struct{ spyConversations }

func (panicky) Overview(context.Context, state.ConversationScope) (state.Overview, error) {
	panic("boom " + sentinel)
}

func TestPanicIsRecovered(t *testing.T) {
	var logs syncBuffer
	rec := &spyRecorder{}
	c, _ := serveServer(t, newTestServer(t, panicky{spyConversations{rec}}, spyImages{rec}, debugLogger(&logs)))
	for range 2 {
		_, err := c.history.Overview(t.Context(), gated(connect.NewRequest(&historydv1.OverviewRequest{Scope: testScope})))
		assertWireError(t, err, connect.CodeInternal, ReasonInternal)
		if msg := connectError(t, err).Message(); msg != reasonMessages[ReasonInternal] {
			t.Errorf("message = %q, want the constant", msg)
		}
	}
	// The server still serves after a panic.
	if _, err := c.system.Hello(t.Context(), gated(connect.NewRequest(&historydv1.HelloRequest{}))); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if strings.Contains(out, sentinel) || strings.Contains(out, "boom") {
		t.Errorf("logs carry the panic value:\n%s", out)
	}
	for _, want := range []string{"rpc=Overview", "panics=1", "panics=2"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}
