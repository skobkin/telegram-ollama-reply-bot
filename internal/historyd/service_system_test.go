package historyd

import (
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
)

// fakeClock is a settable clock safe for the handler goroutines.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestHelloReportsIdentityAndUptime(t *testing.T) {
	clock := &fakeClock{t: baseTime}
	_, c := serveMemory(t, ServiceOptions{Epoch: "epoch-1", BuildVersion: "v9.9.9", Now: clock.Now})
	clock.Advance(90*time.Second + 400*time.Millisecond)

	res, err := c.system.Hello(t.Context(), connect.NewRequest(&historydv1.HelloRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	got := res.Msg
	if got.GetProtocolVersion() != ProtocolVersion || got.GetBuildVersion() != "v9.9.9" ||
		got.GetEpoch() != "epoch-1" || got.GetUptimeSeconds() != 90 {
		t.Errorf("Hello = %v", got)
	}
}

func TestHealthIsEmpty(t *testing.T) {
	_, c := serveMemory(t, ServiceOptions{})
	if _, err := c.system.Health(t.Context(), connect.NewRequest(&historydv1.HealthRequest{})); err != nil {
		t.Fatal(err)
	}
}
