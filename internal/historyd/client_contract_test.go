package historyd

import (
	"net/http/httptest"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/state/statetest"
)

// newRemoteClient serves fresh memory stores built from cfg behind a real
// Server and returns a client of it that has said Hello.
func newRemoteClient(t *testing.T, cfg memory.Config) *Client {
	t.Helper()
	stores := memory.New(cfg, discardLogger())
	hs := httptest.NewServer(newTestServer(t, stores.Conversations(), stores.Images(), nil).Handler())
	t.Cleanup(hs.Close)

	// The budget is generous: the suite reads and writes hundreds of
	// messages under -race.
	return helloOnly(t, newTestClient(t, hs.URL, func(c *ClientConfig) { c.Timeout = 30 * time.Second }))
}

func helloOnly(t *testing.T, c *Client) *Client {
	t.Helper()
	if _, err := c.Hello(t.Context()); err != nil {
		t.Fatalf("Hello: %v", err)
	}

	return c
}

// TestClientConversationStoreContract runs the shared contract suite against
// the client over an in-process daemon.
func TestClientConversationStoreContract(t *testing.T) {
	t.Parallel()

	statetest.RunConversationStoreTests(t, func(t *testing.T, limits statetest.Limits) state.ConversationStore {
		t.Helper()

		return newRemoteClient(t, memory.Config{
			HistoryMaxBytes:   limits.HistoryMaxBytes,
			HistoryStreamsMax: limits.HistoryStreamsMax,
		}).Conversations()
	})
}

// TestClientImageStoreContract runs the shared image cache suite against the
// client over an in-process daemon.
func TestClientImageStoreContract(t *testing.T) {
	t.Parallel()

	statetest.RunImageStoreTests(t, func(t *testing.T) state.ImageStore {
		t.Helper()

		return newRemoteClient(t, memory.Config{}).Images()
	})
}
