package historyd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/state"
)

var clientScope = state.ConversationScope{ChatID: -10042, TopicID: 7}

// loseFirstResponse lets the daemon handle the next request and answers 503
// instead of its response.
func (d *testDaemon) loseFirstResponse() {
	d.resetCount()
	d.setHook(func(w http.ResponseWriter, r *http.Request, n int64) bool {
		if n != 1 {
			return false
		}
		d.mu.Lock()
		h := d.handler
		d.mu.Unlock()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			d.t.Errorf("the daemon answered %d to the request whose response is lost", rec.Code)
		}

		return reject503(w, r, n)
	})
}

func userMessage(id int, text string) state.Message {
	return state.Message{MessageID: id, Text: text, Name: "Alice", FromID: 1}
}

func appendOK(t *testing.T, c *Client, msg state.Message) state.AppendStatus {
	t.Helper()
	res, err := c.Conversations().AppendMessage(t.Context(), clientScope, msg)
	if err != nil {
		t.Fatalf("AppendMessage(id %d): %v", msg.MessageID, err)
	}

	return res.Status
}

func retainedCount(t *testing.T, c *Client) int {
	t.Helper()
	ov, err := c.Conversations().Overview(t.Context(), clientScope)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}

	return ov.Retained.Count
}

func TestClientAppendReportsAlreadyPresentOnlyOnFirstAttempt(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	d.loseFirstResponse()

	if got := appendOK(t, c, userMessage(1, "one")); got != state.AppendStored {
		t.Fatalf("append whose first response was lost = %v, want AppendStored", got)
	}
	if got := d.count(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
	if got := retainedCount(t, c); got != 1 {
		t.Fatalf("retained = %d, want 1", got)
	}
	if got := appendOK(t, c, userMessage(1, "one")); got != state.AppendAlreadyPresent {
		t.Fatalf("plain duplicate = %v, want AppendAlreadyPresent", got)
	}
}

func TestClientAppendWithoutIDIsNotRetried(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	d.loseFirstResponse()

	res, err := c.Conversations().AppendMessage(t.Context(), clientScope, userMessage(0, "no id"))
	if !errors.Is(err, state.ErrUnavailable) || res != (state.AppendResult{}) {
		t.Fatalf("append = %+v, %v; want ErrUnavailable", res, err)
	}
	if got := d.count(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	d.setHook(nil)
	if got := retainedCount(t, c); got != 1 {
		t.Fatalf("retained = %d, want 1", got)
	}

	d.swap("epoch-2")
	d.resetCount()
	if got := appendOK(t, c, userMessage(0, "no id")); got != state.AppendStored {
		t.Fatalf("append after a restart = %v, want AppendStored", got)
	}
	if got := d.count(); got != 2 {
		t.Fatalf("requests = %d, want the rejected one and the resend", got)
	}
	if got := retainedCount(t, c); got != 1 {
		t.Fatalf("retained in the new daemon = %d, want 1", got)
	}
}

// methodCall is one interface method with what its call kind makes it do.
type methodCall struct {
	name string
	call func(context.Context, *Client) error
	// attempts is the number of requests a failing daemon receives.
	attempts int64
	// binds says that a success binds the turn's pin.
	binds bool
	// checks says that a failed pin stops the call before it is sent.
	checks bool
}

func methodCalls() []methodCall {
	meta := &state.ImageMeta{FileID: "f"}
	read := methodCall{attempts: 3, binds: true, checks: true}
	idempotent := methodCall{attempts: 3, binds: true}
	once := methodCall{attempts: 1, binds: true}
	commit := methodCall{attempts: 1, checks: true}
	plainRead := methodCall{attempts: 3}
	plain := methodCall{attempts: 1}

	of := func(kind methodCall, name string, call func(context.Context, *Client) error) methodCall {
		kind.name, kind.call = name, call

		return kind
	}

	return []methodCall{
		of(idempotent, "AppendMessage", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().AppendMessage(ctx, clientScope, userMessage(1, "one"))

			return err
		}),
		of(once, "AppendMessage without ID", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().AppendMessage(ctx, clientScope, userMessage(0, "one"))

			return err
		}),
		of(read, "Overview", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().Overview(ctx, clientScope)

			return err
		}),
		of(read, "ReadTail", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().ReadTail(ctx, clientScope, state.TailQuery{})

			return err
		}),
		of(read, "ReadRange", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().ReadRange(ctx, clientScope, 0, 10)

			return err
		}),
		of(read, "GetMessages", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().GetMessages(ctx, clientScope, []int{1})

			return err
		}),
		of(read, "GetMessageWindow", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().GetMessageWindow(ctx, clientScope, 1, 1, 1)

			return err
		}),
		of(read, "ListReplies", func(ctx context.Context, c *Client) error {
			_, _, err := c.Conversations().ListReplies(ctx, clientScope, 1, nil, 3)

			return err
		}),
		of(read, "ScanBackward", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().ScanBackward(ctx, clientScope, state.ScanFilter{}, 0, 10)

			return err
		}),
		of(read, "Search", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().Search(ctx, clientScope, state.HistorySearchQuery{Keywords: []string{"one"}})

			return err
		}),
		of(commit, "SetEarlierSummary", func(ctx context.Context, c *Client) error {
			return c.Conversations().SetEarlierSummary(ctx, clientScope, state.SummaryCommit{Text: "s", FromSeq: 1, ThroughSeq: 1})
		}),
		of(idempotent, "SetMessageReactions", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().SetMessageReactions(ctx, clientScope.ChatID, 1, 2, 3, nil)

			return err
		}),
		of(idempotent, "SetBotReaction", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().SetBotReaction(ctx, clientScope, 1, state.Reaction{UserID: 9, Emoji: "👍"})

			return err
		}),
		of(once, "RememberSearchURLs", func(ctx context.Context, c *Client) error {
			return c.Conversations().RememberSearchURLs(ctx, clientScope, []string{"https://example.com/"})
		}),
		of(read, "SearchURLs", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().SearchURLs(ctx, clientScope)

			return err
		}),
		of(once, "Reset", func(ctx context.Context, c *Client) error {
			return c.Conversations().Reset(ctx, clientScope)
		}),
		of(once, "ResetChat", func(ctx context.Context, c *Client) error {
			return c.Conversations().ResetChat(ctx, clientScope.ChatID)
		}),
		of(plainRead, "Stats", func(ctx context.Context, c *Client) error {
			_, err := c.Conversations().Stats(ctx)

			return err
		}),
		of(plainRead, "ImageGet", func(ctx context.Context, c *Client) error {
			_, _, err := c.Images().Get(ctx, meta)

			return err
		}),
		of(plainRead, "ImageGetMany", func(ctx context.Context, c *Client) error {
			_, err := c.Images().GetMany(ctx, []*state.ImageMeta{meta})

			return err
		}),
		of(plain, "ImageSet", func(ctx context.Context, c *Client) error {
			return c.Images().Set(ctx, meta, "described")
		}),
		of(plainRead, "ImageStats", func(ctx context.Context, c *Client) error {
			_, err := c.Images().Stats(ctx)

			return err
		}),
	}
}

// TestClientMethodCallKinds tells the six call kinds apart by their retries,
// by whether they bind the turn's pin and by whether a failed pin stops them.
func TestClientMethodCallKinds(t *testing.T) {
	t.Parallel()

	for _, tc := range methodCalls() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newTestDaemon(t)
			c := helloClient(t, d, nil)
			c.retryPauses = []time.Duration{time.Millisecond, time.Millisecond}

			ctx, pin := state.WithEpochPin(t.Context())
			// A commit to a missing stream is stale, a success of the call
			// all the same.
			if err := tc.call(ctx, c); err != nil && !errors.Is(err, state.ErrStale) {
				t.Fatalf("call: %v", err)
			}
			want := ""
			if tc.binds {
				want = testEpoch
			}
			if got := pin.Epoch(); got != want {
				t.Errorf("pin bound to %q, want %q", got, want)
			}

			d.setHook(reject503)
			d.resetCount()
			if err := tc.call(t.Context(), c); !errors.Is(err, state.ErrUnavailable) {
				t.Errorf("call to a failing daemon = %v, want ErrUnavailable", err)
			}
			if got := d.count(); got != tc.attempts {
				t.Errorf("requests = %d, want %d", got, tc.attempts)
			}

			d.setHook(nil)
			d.resetCount()
			failed, brokenPin := state.WithEpochPin(t.Context())
			brokenPin.Fail(state.ErrEpochChanged)
			err := tc.call(failed, c)
			if tc.checks {
				if !errors.Is(err, state.ErrEpochChanged) || d.count() != 0 {
					t.Errorf("call with a failed pin = %v after %d requests, want ErrEpochChanged unsent", err, d.count())
				}
			} else if d.count() != 1 {
				t.Errorf("call with a failed pin sent %d requests, want 1", d.count())
			}
		})
	}
}

// TestClientUnknownStatusIsIncompatible answers every request with an empty
// message, whose status is UNSPECIFIED. The turn behind the call must fail
// closed, so each call fails its context's pin.
func TestClientUnknownStatusIsIncompatible(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	d.setHook(func(w http.ResponseWriter, _ *http.Request, _ int64) bool {
		w.Header().Set("Content-Type", "application/proto")

		return true
	})
	store := c.Conversations()
	check := func(name string, pin *state.EpochPin, err error) {
		t.Helper()

		if !errors.Is(err, state.ErrIncompatible) {
			t.Errorf("%s error = %v, want ErrIncompatible", name, err)
		}
		if !errors.Is(pin.Err(), state.ErrIncompatible) {
			t.Errorf("%s: pin.Err() = %v, want ErrIncompatible", name, pin.Err())
		}
	}

	ctx, pin := state.WithEpochPin(t.Context())
	appended, err := store.AppendMessage(ctx, clientScope, userMessage(1, "one"))
	check("AppendMessage", pin, err)
	ctx, pin = state.WithEpochPin(t.Context())
	user, err := store.SetMessageReactions(ctx, clientScope.ChatID, 1, 2, 3, nil)
	check("SetMessageReactions", pin, err)
	ctx, pin = state.WithEpochPin(t.Context())
	bot, err := store.SetBotReaction(ctx, clientScope, 1, state.Reaction{Emoji: "👍"})
	check("SetBotReaction", pin, err)

	if appended != (state.AppendResult{}) || user != (state.ReactionResult{}) || bot != (state.ReactionResult{}) {
		t.Errorf("results = %+v, %+v, %+v; want zero values", appended, user, bot)
	}
}

// Cutting a quoted message for the wire leaves the caller's own untouched.
func TestClientCutQuoteLeavesTheCallersReplyTo(t *testing.T) {
	t.Parallel()

	c := helloClient(t, newTestDaemon(t), nil)
	text := strings.Repeat("q", maxMessageTextBytes+10)
	quoted := userMessage(1, text)
	msg := userMessage(2, "answer")
	msg.ReplyTo = &quoted

	appendOK(t, c, msg)

	if msg.ReplyTo != &quoted || quoted.Text != text {
		t.Fatalf("the caller's ReplyTo was changed: %d bytes of text", len(msg.ReplyTo.Text))
	}
	stored, err := c.Conversations().GetMessages(t.Context(), clientScope, []int{2})
	if err != nil || len(stored) != 1 || stored[0].ReplyTo == nil {
		t.Fatalf("GetMessages = %+v, %v; want the message with its quote", stored, err)
	}
	if got := len(stored[0].ReplyTo.Text); got != maxMessageTextBytes {
		t.Fatalf("stored quote of %d bytes, want it cut to %d", got, maxMessageTextBytes)
	}
}

func TestClientRecordsOversizedBotReply(t *testing.T) {
	t.Parallel()

	var logs syncBuffer
	d := newTestDaemon(t)
	c := helloClient(t, d, func(cfg *ClientConfig) { cfg.Logger = debugLogger(&logs) })
	// Three-byte runes: the bound falls inside one of them.
	text := strings.Repeat("€", 100<<10/3)
	msg := state.Message{MessageID: 5, Text: text, IsMe: true, Name: "Bot"}

	if got := appendOK(t, c, msg); got != state.AppendStored {
		t.Fatalf("append = %v, want AppendStored", got)
	}
	if msg.Text != text {
		t.Fatal("the caller's message was changed")
	}
	stored, err := c.Conversations().GetMessages(t.Context(), clientScope, []int{5})
	if err != nil || len(stored) != 1 {
		t.Fatalf("GetMessages = %d messages, %v", len(stored), err)
	}
	got := stored[0].Text
	if len(got) == 0 || len(got) > maxMessageTextBytes || !utf8.ValidString(got) || !strings.HasPrefix(text, got) {
		t.Fatalf("stored %d bytes, valid UTF-8 %t; want a cut prefix", len(got), utf8.ValidString(got))
	}

	out := logs.String()
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Fatalf("WARN records = %d, want 1:\n%s", n, out)
	}
	for _, want := range []string{"chat_id=-10042", "topic_id=7", "message_id=5"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "€") {
		t.Error("the log carries message text")
	}
}

func TestClientCutsAndDropsOversizedValues(t *testing.T) {
	t.Parallel()

	c := helloClient(t, newTestDaemon(t), nil)
	store := c.Conversations()
	appendOK(t, c, userMessage(1, "one"))

	t.Run("summary", func(t *testing.T) {
		ov, err := store.Overview(t.Context(), clientScope)
		if err != nil {
			t.Fatal(err)
		}
		err = store.SetEarlierSummary(t.Context(), clientScope, state.SummaryCommit{
			Text: strings.Repeat("s", maxSummaryBytes+10), FromSeq: 1, ThroughSeq: 1, Revision: ov.Revision,
		})
		if err != nil {
			t.Fatalf("SetEarlierSummary: %v", err)
		}
		tail, err := store.ReadTail(t.Context(), clientScope, state.TailQuery{})
		if err != nil || len(tail.Summary) != maxSummaryBytes {
			t.Fatalf("stored summary of %d bytes, %v; want %d", len(tail.Summary), err, maxSummaryBytes)
		}
	})

	t.Run("search urls", func(t *testing.T) {
		long := "https://example.com/" + strings.Repeat("a", maxURLBytes)
		urls := []string{long}
		for i := range maxURLs + 3 {
			urls = append(urls, "https://example.com/"+strings.Repeat("b", i+1))
		}
		if err := store.RememberSearchURLs(t.Context(), clientScope, urls); err != nil {
			t.Fatalf("RememberSearchURLs: %v", err)
		}
		got, err := store.SearchURLs(t.Context(), clientScope)
		if err != nil || !slices.Equal(got, urls[len(urls)-maxURLs:]) {
			t.Fatalf("SearchURLs = %d urls, %v; want the newest %d", len(got), err, maxURLs)
		}
	})

	t.Run("search keyword", func(t *testing.T) {
		_, err := store.Search(t.Context(), clientScope, state.HistorySearchQuery{
			Keywords: []string{strings.Repeat("k", maxKeywordBytes+1)},
		})
		if !errors.Is(err, state.ErrInvalid) {
			t.Fatalf("Search error = %v, want ErrInvalid", err)
		}
	})

	t.Run("image description", func(t *testing.T) {
		meta := &state.ImageMeta{FileID: "f"}
		if err := c.Images().Set(t.Context(), meta, strings.Repeat("d", maxImageDescriptionBytes+10)); err != nil {
			t.Fatalf("Set: %v", err)
		}
		got, found, err := c.Images().Get(t.Context(), meta)
		if err != nil || !found || len(got) != maxImageDescriptionBytes {
			t.Fatalf("Get = %d bytes, %t, %v; want %d", len(got), found, err, maxImageDescriptionBytes)
		}
	})

	t.Run("missing scope", func(t *testing.T) {
		_, err := store.Overview(t.Context(), state.ConversationScope{})
		if !errors.Is(err, state.ErrInvalid) {
			t.Fatalf("Overview error = %v, want the daemon's ErrInvalid", err)
		}
	})
}

// A meta without a cache key never leaves the bot, so it behaves as in the
// memory store even while the daemon is down.
func TestClientKeylessImagesSendNothing(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	d.setHook(reject503)
	images := c.Images()

	for _, meta := range []*state.ImageMeta{nil, {}} {
		if err := images.Set(t.Context(), meta, "x"); err != nil {
			t.Errorf("Set: %v", err)
		}
		if got, found, err := images.Get(t.Context(), meta); err != nil || found || got != "" {
			t.Errorf("Get = %q, %t, %v; want a miss", got, found, err)
		}
	}
	got, err := images.GetMany(t.Context(), []*state.ImageMeta{nil, {}})
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("GetMany = %v, %v; want an empty map", got, err)
	}
	if got := d.count(); got != 0 {
		t.Errorf("requests = %d, want 0", got)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := images.Set(canceled, nil, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("Set on a canceled context = %v", err)
	}
	if _, _, err := images.Get(canceled, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Get on a canceled context = %v", err)
	}
	if _, err := images.GetMany(canceled, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("GetMany on a canceled context = %v", err)
	}
}

func TestClientRestartKeepsAndLosesHistory(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	first := helloClient(t, d, nil)
	appendOK(t, first, userMessage(1, "kept"))

	// A restarted bot is a new client of the same daemon.
	second := helloClient(t, d, nil)
	tail, err := second.Conversations().ReadTail(t.Context(), clientScope, state.TailQuery{})
	if err != nil || len(tail.Messages) != 1 || tail.Messages[0].Text != "kept" {
		t.Fatalf("ReadTail after a bot restart = %d messages, %v", len(tail.Messages), err)
	}

	d.swap("epoch-2")
	tail, err = second.Conversations().ReadTail(t.Context(), clientScope, state.TailQuery{})
	if err != nil || len(tail.Messages) != 0 || tail.Overview != (state.Overview{}) {
		t.Fatalf("ReadTail after a daemon restart = %d messages, %v; want nothing", len(tail.Messages), err)
	}
}

func TestClientSummaryCommitAcrossRestart(t *testing.T) {
	t.Parallel()

	// readThenRestart reads a range on ctx and restarts the daemon, returning
	// the commit rendered from that read.
	readThenRestart := func(ctx context.Context, t *testing.T, d *testDaemon, c *Client) state.SummaryCommit {
		t.Helper()
		appendOK(t, c, userMessage(1, "one"))
		appendOK(t, c, userMessage(2, "two"))
		got, err := c.Conversations().ReadRange(ctx, clientScope, 0, 10)
		if err != nil || len(got.Messages) != 2 {
			t.Fatalf("ReadRange = %d messages, %v", len(got.Messages), err)
		}
		d.swap("epoch-2")
		d.resetCount()

		return state.SummaryCommit{Text: "summary", FromSeq: 1, ThroughSeq: 2, Revision: got.Revision}
	}
	nothingCommitted := func(t *testing.T, c *Client) {
		t.Helper()
		ov, err := c.Conversations().Overview(t.Context(), clientScope)
		if err != nil || ov != (state.Overview{}) {
			t.Fatalf("Overview of the new daemon = %+v, %v; want nothing", ov, err)
		}
	}

	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		ctx, pin := state.WithEpochPin(t.Context())
		commit := readThenRestart(ctx, t, d, c)

		err := c.Conversations().SetEarlierSummary(ctx, clientScope, commit)
		if !errors.Is(err, state.ErrEpochChanged) || d.count() != 1 {
			t.Fatalf("commit = %v after %d requests, want ErrEpochChanged after 1", err, d.count())
		}
		if !errors.Is(pin.Err(), state.ErrEpochChanged) {
			t.Fatalf("pin.Err() = %v, want ErrEpochChanged", pin.Err())
		}
		nothingCommitted(t, c)
	})

	t.Run("unpinned", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		commit := readThenRestart(t.Context(), t, d, c)

		err := c.Conversations().SetEarlierSummary(t.Context(), clientScope, commit)
		if !errors.Is(err, state.ErrEpochChanged) || d.count() != 1 {
			t.Fatalf("first commit = %v after %d requests, want ErrEpochChanged after 1", err, d.count())
		}
		err = c.Conversations().SetEarlierSummary(t.Context(), clientScope, commit)
		if !errors.Is(err, state.ErrStale) {
			t.Fatalf("commit on the adopted epoch = %v, want ErrStale", err)
		}
		nothingCommitted(t, c)
	})
}

// echoRequest answers with the given status and a body that repeats the
// request body and the Authorization header, as a verbose proxy might. A JSON
// content type makes it a Connect error of the daemon's wire form.
func echoRequest(status int, code string) func(http.ResponseWriter, *http.Request, int64) bool {
	return func(w http.ResponseWriter, r *http.Request, _ int64) bool {
		body, _ := io.ReadAll(r.Body)
		echo := string(body) + " " + r.Header.Get("Authorization")
		if code != "" {
			w.Header().Set("Content-Type", "application/json")
			echo = `{"code":"` + code + `","message":` + quoteJSON(echo) + `}`
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(echo)) //nolint:gosec // a test double, no browser reads it

		return true
	}
}

// quoteJSON quotes s, keeping only its printable ASCII.
func quoteJSON(s string) string {
	var b bytes.Buffer
	b.WriteByte('"')
	for _, r := range s {
		if r >= ' ' && r <= '~' && r != '"' && r != '\\' {
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')

	return b.String()
}

func TestClientNeverPutsContentInErrors(t *testing.T) {
	t.Parallel()

	const (
		textMarker    = "MARKER-text-5f1c"
		keywordMarker = "MARKER-keyword-8a2d"
		summaryMarker = "MARKER-summary-3b9e"
	)
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d := newTestDaemon(t)
	c := helloClient(t, d, func(cfg *ClientConfig) {
		cfg.Logger = logger
		cfg.Timeout = time.Second
	})
	c.retryPauses = []time.Duration{time.Millisecond, time.Millisecond}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	unreachable := newTestClient(t, dead.URL, func(cfg *ClientConfig) { cfg.Logger = logger })

	var collected []error
	// run appends, searches and commits with the markers; scope and keyword
	// let the daemon itself reject them.
	run := func(c *Client, scope state.ConversationScope, keyword string) {
		t.Helper()
		store := c.Conversations()
		_, appendErr := store.AppendMessage(t.Context(), scope,
			userMessage(1, textMarker+strings.Repeat(" filler", maxMessageTextBytes/7+1)))
		_, searchErr := store.Search(t.Context(), scope, state.HistorySearchQuery{Keywords: []string{keyword}})
		commitErr := store.SetEarlierSummary(t.Context(), scope,
			state.SummaryCommit{Text: summaryMarker, FromSeq: 1, ThroughSeq: 1, Revision: 1})
		for _, err := range []error{appendErr, searchErr, commitErr} {
			if err != nil {
				collected = append(collected, err)
			}
		}
	}

	for _, hook := range []func(http.ResponseWriter, *http.Request, int64) bool{
		echoRequest(http.StatusServiceUnavailable, ""),
		echoRequest(http.StatusBadRequest, "invalid_argument"),
		echoRequest(http.StatusUnauthorized, "unauthenticated"),
		echoRequest(http.StatusOK, ""),
	} {
		d.setHook(hook)
		run(c, clientScope, keywordMarker)
	}
	d.setHook(nil)
	run(c, state.ConversationScope{}, keywordMarker)
	run(c, clientScope, keywordMarker+strings.Repeat("k", maxKeywordBytes))
	run(unreachable, clientScope, keywordMarker)

	// Four hooks and a dead daemon fail all three calls; a missing scope too;
	// the real daemon rejects the long keyword and the stale commit.
	if len(collected) != 4*3+3+2+3 {
		t.Fatalf("collected %d errors, want 20: %v", len(collected), collected)
	}
	out := logs.String()
	for _, err := range collected {
		out += "\n" + err.Error()
	}
	for _, secret := range []string{textMarker, keywordMarker, summaryMarker, testToken} {
		if strings.Contains(out, secret) {
			t.Errorf("an error or a log record contains %q", secret)
		}
	}
}
