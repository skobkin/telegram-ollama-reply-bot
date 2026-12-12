package historyd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// observations collects what a client reports to its observer.
type observations struct {
	mu   sync.Mutex
	rpcs []string
	errs []error
}

func (o *observations) observe(rpc string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rpcs = append(o.rpcs, rpc)
	o.errs = append(o.errs, err)
}

func (o *observations) snapshot() ([]string, []error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	return slices.Clone(o.rpcs), slices.Clone(o.errs)
}

func observed(c *Client) *observations {
	o := &observations{}
	c.setObserver(o.observe)

	return o
}

func TestClientObserverSeesFinalOutcome(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	c.retryPauses = []time.Duration{time.Millisecond, time.Millisecond}
	o := observed(c)

	if err := overview(t.Context(), c); err != nil {
		t.Fatalf("Overview: %v", err)
	}
	rpcs, errs := o.snapshot()
	if !slices.Equal(rpcs, []string{"Overview"}) || errs[0] != nil {
		t.Fatalf("after a success: rpcs %v errs %v, want one nil observation", rpcs, errs)
	}

	d.setHook(reject503)
	d.resetCount()
	err := overview(t.Context(), c)
	if !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("Overview on a failing daemon: %v", err)
	}
	if got := d.count(); got != maxAttempts {
		t.Fatalf("requests = %d, want %d attempts", got, maxAttempts)
	}
	rpcs, errs = o.snapshot()
	if len(rpcs) != 2 || rpcs[1] != "Overview" || !errors.Is(errs[1], state.ErrUnavailable) {
		t.Fatalf("after a retried failure: rpcs %v errs %v, want one more ErrUnavailable observation", rpcs, errs)
	}
}

func TestClientObserverSeesStoppedServer(t *testing.T) {
	t.Parallel()

	hs := httptest.NewServer(http.NotFoundHandler())
	url := hs.URL
	hs.Close()
	c := newTestClient(t, url, nil)
	c.retryPauses = []time.Duration{time.Millisecond, time.Millisecond}
	o := observed(c)

	for range 2 {
		if err := overview(t.Context(), c); !errors.Is(err, state.ErrUnavailable) {
			t.Fatalf("Overview: %v", err)
		}
	}
	_, errs := o.snapshot()
	if len(errs) != 2 || !errors.Is(errs[0], state.ErrUnavailable) || !errors.Is(errs[1], state.ErrUnavailable) {
		t.Fatalf("observations = %v, want one ErrUnavailable per call", errs)
	}
}

func TestClientObserverSeesAnsweredAndIncompatibleErrors(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	o := observed(c)

	// An epoch rejection the client cannot resend because the daemon sent none.
	d.setHook(func(w http.ResponseWriter, _ *http.Request, _ int64) bool {
		http.Error(w, "nope", http.StatusUnauthorized)

		return true
	})
	err := overview(t.Context(), c)
	if !errors.Is(err, state.ErrIncompatible) {
		t.Fatalf("Overview: %v, want ErrIncompatible", err)
	}
	_, errs := o.snapshot()
	if len(errs) != 1 || !errors.Is(errs[0], state.ErrIncompatible) {
		t.Fatalf("observations = %v, want one ErrIncompatible", errs)
	}
}

func TestClientObserverSkipsProbesAndCallerCancel(t *testing.T) {
	t.Parallel()

	d := newTestDaemon(t)
	c := helloClient(t, d, nil)
	o := observed(c)

	if _, err := c.Hello(t.Context()); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if err := c.Health(t.Context()); err != nil {
		t.Fatalf("Health: %v", err)
	}
	d.setHook(reject503)
	if err := c.Health(t.Context()); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("Health on a failing daemon: %v", err)
	}
	if _, err := c.Hello(t.Context()); !errors.Is(err, state.ErrUnavailable) {
		t.Fatalf("Hello on a failing daemon: %v", err)
	}
	d.setHook(nil)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := overview(canceled, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("Overview with a canceled context: %v", err)
	}

	// The caller's own deadline ends a call the daemon is holding.
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	d.setHook(func(_ http.ResponseWriter, r *http.Request, _ int64) bool {
		select {
		case <-r.Context().Done():
		case <-release:
		}

		return true
	})
	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()
	if err := overview(short, c); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Overview past the caller's deadline: %v", err)
	}
	d.setHook(nil)

	// A pin that failed before the call stops it before it is sent.
	pinned, pin := state.WithEpochPin(t.Context())
	pin.Fail(errRemoteProtocol)
	if err := overview(pinned, c); !errors.Is(err, state.ErrIncompatible) {
		t.Fatalf("Overview on a failed pin: %v", err)
	}

	// A bound epoch that no longer matches also fails before sending.
	bound, pin := state.WithEpochPin(t.Context())
	if !pin.Bind("older-epoch") {
		t.Fatal("pin did not bind")
	}
	if err := overview(bound, c); !errors.Is(err, state.ErrEpochChanged) {
		t.Fatalf("Overview on a stale pin: %v", err)
	}

	if rpcs, errs := o.snapshot(); len(rpcs) != 0 {
		t.Fatalf("observations = %v %v, want none", rpcs, errs)
	}

	// The observer is still wired: an ordinary call is seen.
	if err := overview(t.Context(), c); err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if rpcs, _ := o.snapshot(); len(rpcs) != 1 {
		t.Fatalf("observations = %v, want the one ordinary call", rpcs)
	}
}

// closeWithoutAnswer reads the request and drops the connection.
func closeWithoutAnswer(w http.ResponseWriter, r *http.Request, _ int64) bool {
	_, _ = io.Copy(io.Discard, r.Body)
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}

	return true
}

func appendNoID(ctx context.Context, c *Client) error {
	_, err := c.Conversations().AppendMessage(ctx, clientScope, userMessage(0, "no id"))

	return err
}

func TestNotSent(t *testing.T) {
	t.Parallel()

	t.Run("connection refused", func(t *testing.T) {
		t.Parallel()
		hs := httptest.NewServer(http.NotFoundHandler())
		url := hs.URL
		hs.Close()
		c := newTestClient(t, url, nil)
		err := appendNoID(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) || !NotSent(err) {
			t.Fatalf("append to a closed port: %v, NotSent %v; want ErrUnavailable and true", err, NotSent(err))
		}
	})

	t.Run("unresolvable host", func(t *testing.T) {
		t.Parallel()
		c := newTestClient(t, "http://historyd.invalid:8080", nil)
		err := appendNoID(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) || !NotSent(err) {
			t.Fatalf("append to an unresolvable host: %v, NotSent %v; want ErrUnavailable and true", err, NotSent(err))
		}
	})

	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		c.timeout = 100 * time.Millisecond
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		d.setHook(func(_ http.ResponseWriter, r *http.Request, _ int64) bool {
			select {
			case <-r.Context().Done():
			case <-release:
			}

			return true
		})
		err := appendNoID(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) || NotSent(err) {
			t.Fatalf("append past the client timeout: %v, NotSent %v; want ErrUnavailable and false", err, NotSent(err))
		}
	})

	t.Run("closed without an answer", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		d.setHook(closeWithoutAnswer)
		err := appendNoID(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) || NotSent(err) {
			t.Fatalf("append the daemon dropped: %v, NotSent %v; want ErrUnavailable and false", err, NotSent(err))
		}
	})

	t.Run("reused connection dropped", func(t *testing.T) {
		t.Parallel()
		d := newTestDaemon(t)
		c := helloClient(t, d, nil)
		var mu sync.Mutex
		var addrs []string
		d.setHook(func(w http.ResponseWriter, r *http.Request, n int64) bool {
			mu.Lock()
			addrs = append(addrs, r.RemoteAddr)
			mu.Unlock()
			if n == 1 {
				return false
			}

			return closeWithoutAnswer(w, r, n)
		})
		if err := appendNoID(t.Context(), c); err != nil {
			t.Fatalf("first append: %v", err)
		}
		err := appendNoID(t.Context(), c)
		if !errors.Is(err, state.ErrUnavailable) || NotSent(err) {
			t.Fatalf("append on the dropped connection: %v, NotSent %v; want ErrUnavailable and false", err, NotSent(err))
		}
		mu.Lock()
		defer mu.Unlock()
		if len(addrs) != 2 || addrs[0] != addrs[1] {
			t.Fatalf("remote addresses %v: the second call did not reuse the connection", addrs)
		}
	})

	t.Run("hello error", func(t *testing.T) {
		t.Parallel()
		hs := httptest.NewServer(http.NotFoundHandler())
		url := hs.URL
		hs.Close()
		c := newTestClient(t, url, nil)
		_, err := c.Hello(t.Context())
		if !errors.Is(err, state.ErrUnavailable) || NotSent(err) {
			t.Fatalf("Hello on a closed port: %v, NotSent %v; want ErrUnavailable and false", err, NotSent(err))
		}
	})

	t.Run("foreign errors", func(t *testing.T) {
		t.Parallel()
		if NotSent(nil) || NotSent(errors.New("dial tcp: connection refused")) || NotSent(state.ErrUnavailable) {
			t.Fatal("NotSent is true for nil or an error that is not a failed client call")
		}
	})
}
