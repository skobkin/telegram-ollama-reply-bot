package adminalert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	tg "github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

const (
	keyA Key = "test.a"
	keyB Key = "test.b"
	keyE Key = "test.event"
)

// incidentSpec is an incident with no grace and the default hold.
func incidentSpec(key Key, title string) Spec {
	return Spec{
		Key:         key,
		Kind:        KindIncident,
		Title:       title,
		Hint:        "Check the " + title + " service.",
		ResolveHold: DefaultResolveHold,
	}
}

func eventSpec(key Key, title string) Spec {
	return Spec{Key: key, Kind: KindEvent, Title: title}
}

// sendCall is one SendMessage call seen by fakeSender.
type sendCall struct {
	at     time.Time // when the call started
	chatID int64
	params *tg.SendMessageParams
	done   bool // the call returned
	err    error
}

// respondFunc programs fakeSender: n counts earlier calls to chatID. A hang
// result blocks until the send context is done.
type respondFunc func(chatID int64, n int, text string) (hang bool, err error)

// fakeSender records every call and returns programmed results. It never
// blocks on anything but the send context.
type fakeSender struct {
	mu      sync.Mutex
	calls   []sendCall
	perChat map[int64]int
	respond respondFunc
	nextID  int
}

func newFakeSender() *fakeSender {
	return &fakeSender{perChat: map[int64]int{}}
}

func (f *fakeSender) setRespond(r respondFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.respond = r
}

func (f *fakeSender) SendMessage(ctx context.Context, p *tg.SendMessageParams) (*tg.Message, error) {
	at := time.Now()
	f.mu.Lock()
	n := f.perChat[p.ChatID.ID]
	f.perChat[p.ChatID.ID]++
	respond := f.respond
	i := len(f.calls)
	f.calls = append(f.calls, sendCall{at: at, chatID: p.ChatID.ID, params: p})
	f.mu.Unlock()

	var (
		hang bool
		err  error
	)
	if respond != nil {
		hang, err = respond(p.ChatID.ID, n, p.Text)
	}
	if hang {
		<-ctx.Done()
		err = ctx.Err()
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[i].done = true
	f.calls[i].err = err
	if err != nil {
		return nil, err
	}
	f.nextID++

	return &tg.Message{MessageID: f.nextID, Chat: tg.Chat{ID: p.ChatID.ID}}, nil
}

func (f *fakeSender) all() []sendCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]sendCall(nil), f.calls...)
}

func (f *fakeSender) callsTo(chatID int64) []sendCall {
	var out []sendCall
	for _, c := range f.all() {
		if c.chatID == chatID {
			out = append(out, c)
		}
	}

	return out
}

// delivered returns the texts chatID received, in order.
func (f *fakeSender) delivered(chatID int64) []string {
	var out []string
	for _, c := range f.callsTo(chatID) {
		if c.done && c.err == nil {
			out = append(out, c.params.Text)
		}
	}

	return out
}

// apiErr builds a Telegram API error wrapped the way telego returns it.
func apiErr(code int, desc string, retryAfter int) error {
	e := &ta.Error{ErrorCode: code, Description: desc}
	if retryAfter > 0 {
		e.Parameters = &ta.ResponseParameters{RetryAfter: retryAfter}
	}

	return fmt.Errorf("telego: sendMessage: api: %w", e)
}

const fakeToken = "123456:SECRET-token"

// errTransport mimics a telego transport error, which embeds the token URL.
var errTransport = errors.New(`telego: sendMessage: request call: Post "https://api.telegram.org/bot` +
	fakeToken + `/sendMessage": dial tcp: connection refused`)

func errRefused() error {
	return apiErr(403, "Forbidden: bot can't initiate conversation with a user", 0)
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.String()
}

// records parses the JSON log lines.
func (s *syncBuffer) records(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(s.String()) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, r)
	}

	return out
}

// withMsg returns the records whose message is msg.
func (s *syncBuffer) withMsg(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range s.records(t) {
		if r["msg"] == msg {
			out = append(out, r)
		}
	}

	return out
}

// startAlerter starts an alerter that sends through f and logs JSON at DEBUG
// into the returned buffer. It must run inside a synctest bubble; the
// alerter is closed when the test ends.
func startAlerter(t *testing.T, f *fakeSender, cfg Config, specs ...Spec) (*Alerter, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	cfg.Sender = f
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(a.Close)
	for _, s := range specs {
		if err := a.Register(s); err != nil {
			t.Fatalf("Register(%s): %v", s.Key, err)
		}
	}

	return a, logs
}

func TestNewRejectsNilSender(t *testing.T) {
	a, err := New(Config{AdminIDs: []int64{7}})
	if err == nil || a != nil {
		t.Fatalf("New(nil sender) = %v, %v; want nil and an error", a, err)
	}
	synctest.Test(t, func(t *testing.T) {
		a, err := New(Config{Sender: newFakeSender()})
		if err != nil || a.logger != slog.Default() {
			t.Fatalf("New(nil logger) = %v, logger %v; want slog.Default()", err, a.logger)
		}
		a.Close()
	})
}

func TestAdminIDsFiltered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{0, -5, 7, 7, 9}}, incidentSpec(keyA, "Store down"))
		if fmt.Sprint(a.admins) != "[7 9]" {
			t.Fatalf("admins = %v, want [7 9]", a.admins)
		}
		a.Raise(keyA, Fields{})
		time.Sleep(time.Hour)
		synctest.Wait()

		perChat := map[int64]int{}
		for _, c := range f.all() {
			perChat[c.chatID]++
		}
		if len(perChat) != 2 || perChat[7] != 1 || perChat[9] != 1 {
			t.Fatalf("sends per chat = %v, want 7 and 9 once each", perChat)
		}
	})
}

func TestRegister(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _ := startAlerter(t, newFakeSender(), Config{AdminIDs: []int64{7}})
		if err := a.Register(Spec{Key: keyA, Kind: KindIncident}); err == nil {
			t.Fatal("Register(no title) = nil, want an error")
		}
		if err := a.Register(incidentSpec(keyA, "Store down")); err != nil {
			t.Fatalf("Register: %v", err)
		}
		if err := a.Register(eventSpec(keyA, "Other")); err == nil {
			t.Fatal("Register(duplicate key) = nil, want an error")
		}
	})
}

func TestUnknownKeyAndWrongKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7}},
			incidentSpec(keyA, "Store down"), eventSpec(keyE, "Restarted"))

		a.Raise("test.unknown", Fields{})
		a.Resolve("test.unknown")
		a.Notify("test.unknown")
		a.Notify(keyA)
		a.Raise(keyE, Fields{})
		a.Resolve(keyE)
		time.Sleep(time.Hour)
		synctest.Wait()

		if calls := f.all(); len(calls) != 0 {
			t.Fatalf("sent %d messages, want none", len(calls))
		}
		var warns int
		for _, r := range logs.records(t) {
			if r["level"] == "WARN" {
				warns++
				if r["key"] == nil {
					t.Errorf("warning without key: %v", r)
				}
			}
		}
		if warns != 6 {
			t.Fatalf("got %d warnings, want 6:\n%s", warns, logs)
		}
	})
}

func TestCallsNeverBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) { return true, nil })
		a, _ := startAlerter(t, f, Config{AdminIDs: []int64{7, 9}},
			incidentSpec(keyA, "Store down"), eventSpec(keyE, "Restarted"))
		a.Raise(keyA, Fields{})
		synctest.Wait() // the worker now hangs in a send
		if !a.mu.TryLock() {
			a.cancel() // abort the send so Close can take the lock
			t.Fatal("the lock is held while a send hangs")
		}
		a.mu.Unlock()

		took := make(chan time.Duration)
		go func() {
			start := time.Now()
			for i := range 1000 {
				switch i % 4 {
				case 0:
					a.Raise(keyA, Fields{})
				case 1:
					a.Resolve(keyA)
				case 2:
					a.Snapshot()
				default:
					a.Notify(keyE)
				}
			}
			took <- time.Since(start)
		}()
		if d := <-took; d != 0 {
			t.Fatalf("1000 calls took %v while a send hung, want 0", d)
		}
		if calls := f.all(); len(calls) != 1 || calls[0].done {
			t.Fatalf("%d sends, want only the first, still hanging", len(calls))
		}
	})
}

func TestOnSentHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(chatID int64, _ int, _ string) (bool, error) {
			if chatID == 9 {
				return false, errRefused()
			}

			return false, nil
		})
		type sent struct {
			chatID int64
			id     int
		}
		var (
			mu     sync.Mutex
			got    []sent
			locked bool // the alerter's lock was held during the hook
			a      *Alerter
		)
		a, _ = startAlerter(t, f, Config{
			AdminIDs: []int64{7, 9},
			OnSent: func(chatID int64, messageID int) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, sent{chatID, messageID})
				if a.mu.TryLock() {
					a.mu.Unlock()
				} else {
					locked = true
				}
			},
		}, incidentSpec(keyA, "Store down"), eventSpec(keyE, "Restarted"))
		a.Raise(keyA, Fields{})
		a.Notify(keyE)
		time.Sleep(time.Minute)
		synctest.Wait()

		mu.Lock()
		defer mu.Unlock()
		want := []sent{{7, 1}, {7, 2}}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("OnSent calls = %v, want %v", got, want)
		}
		if locked {
			t.Fatal("OnSent was called with the alerter's lock held")
		}
	})
}

func TestScrubApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		a, _ := startAlerter(t, f, Config{
			AdminIDs: []int64{7},
			Scrub:    func(s string) string { return strings.ReplaceAll(s, "Store", "[scrubbed]") },
		}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		synctest.Wait()

		got := f.delivered(7)
		if len(got) != 1 || strings.Contains(got[0], "Store") || !strings.Contains(got[0], "[scrubbed] down") {
			t.Fatalf("delivered %q, want the scrubbed open", got)
		}
	})
}

func TestTransitionLogs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		admins []int64
		level  string
	}{
		{"with recipients", []int64{7}, "INFO"},
		{"without recipients", nil, "WARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFakeSender()
				a, logs := startAlerter(t, f, Config{AdminIDs: tc.admins},
					incidentSpec(keyA, "Store down"), eventSpec(keyE, "Restarted"))
				a.Raise(keyA, Fields{})
				time.Sleep(time.Minute)
				a.Resolve(keyA) // hold starts
				time.Sleep(time.Minute)
				a.Raise(keyA, Fields{}) // hold cancelled
				time.Sleep(time.Minute)
				a.Resolve(keyA)
				time.Sleep(DefaultResolveHold) // resolved after 3m
				a.Notify(keyE)
				synctest.Wait()

				for _, msg := range []string{"alert raised", "alert resolving", "alert hold cancelled", "alert resolved", "alert event"} {
					recs := logs.withMsg(t, msg)
					if len(recs) == 0 {
						t.Errorf("no %q log:\n%s", msg, logs)

						continue
					}
					for _, r := range recs {
						if r["level"] != tc.level {
							t.Errorf("%q logged at %v, want %s", msg, r["level"], tc.level)
						}
					}
				}
				if recs := logs.withMsg(t, "alert resolved"); len(recs) == 1 && recs[0]["duration"] != float64(3*time.Minute) {
					t.Errorf("resolved duration = %v, want 3m", recs[0]["duration"])
				}
				if len(tc.admins) == 0 && len(f.all()) != 0 {
					t.Errorf("sent %d messages with no recipients", len(f.all()))
				}
			})
		})
	}
}

func TestNoTextOrTokenInLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(_ int64, n int, _ string) (bool, error) {
			switch n {
			case 0:
				return false, errTransport
			case 1:
				return false, apiErr(400, "Bad Request: DESC-MARK", 0)
			case 2:
				return false, apiErr(429, "Too Many Requests: DESC-MARK", 5)
			case 3:
				return false, apiErr(403, "Forbidden: DESC-MARK", 0)
			}

			return false, nil
		})
		spec := incidentSpec(keyA, "Vault sealed TITLE-MARK")
		spec.Hint = "HINT-MARK unseal it"
		spec.ResolveHold = 0
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7}}, spec, eventSpec(keyE, "Event TITLE-MARK"))
		a.Raise(keyA, Fields{})
		time.Sleep(time.Hour)
		a.Notify(keyE)
		a.Resolve(keyA)
		time.Sleep(time.Hour)
		synctest.Wait()

		if got := len(f.delivered(7)); got != 3 {
			t.Fatalf("delivered %d messages, want open, event and resolved", got)
		}
		out := logs.String()
		for _, secret := range []string{"TITLE-MARK", "HINT-MARK", "DESC-MARK", fakeToken, "api.telegram.org"} {
			if strings.Contains(out, secret) {
				t.Errorf("logs contain %q:\n%s", secret, out)
			}
		}
		failed := logs.withMsg(t, "alert delivery failed")
		if len(failed) != 3 {
			t.Fatalf("got %d delivery failures, want 3:\n%s", len(failed), out)
		}
		if failed[0]["error_code"] != nil || failed[0]["error"] == nil {
			t.Errorf("transport failure log = %v, want a sanitized error and no code", failed[0])
		}
		for i, code := range []float64{400, 429} {
			if r := failed[i+1]; r["error_code"] != code || r["retry_in"] == nil || r["attempt"] == nil {
				t.Errorf("failure %d = %v, want error_code %v, retry_in and attempt", i+1, r, code)
			}
		}
		if refused := logs.withMsg(t, "alert recipient refused"); len(refused) != 1 || refused[0]["admin_id"] != float64(7) {
			t.Errorf("refused logs = %v, want one for admin 7", refused)
		}
	})
}

func TestCloseStopsWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFakeSender()
		f.setRespond(func(int64, int, string) (bool, error) { return true, nil })
		a, logs := startAlerter(t, f, Config{AdminIDs: []int64{7}}, incidentSpec(keyA, "Store down"))
		a.Raise(keyA, Fields{})
		synctest.Wait()

		start := time.Now()
		a.Close()
		if d := time.Since(start); d >= sendTimeout {
			t.Fatalf("Close took %v, want the hanging send aborted", d)
		}
		a.Close()
		a.Raise(keyA, Fields{})
		a.Resolve(keyA)
		a.Notify(keyE)
		if err := a.Register(incidentSpec(keyB, "Cache down")); err != nil {
			t.Fatalf("Register after Close = %v, want a no-op", err)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := len(f.all()); n != 1 {
			t.Fatalf("%d sends, want only the aborted one", n)
		}
		if failed := logs.withMsg(t, "alert delivery failed"); len(failed) != 0 {
			t.Fatalf("aborted send logged as a failure: %v", failed)
		}
	})
}
