package transport

import (
	"context"
	"net/http"
	"strings"
	"time"

	ta "github.com/mymmrac/telego/telegoapi"
)

// pollingMethodSuffix identifies a long-polling request. telego hands the
// Caller only a URL, whose last path segment is the Bot API method. The URL
// also carries the bot token, so it must never be logged.
const pollingMethodSuffix = "/getUpdates"

// pollingCaller bounds every getUpdates request with a client-side deadline.
//
// The Timeout parameter of getUpdates is enforced by Telegram, so a connection
// that stops forwarding data without closing (a wedged SOCKS5 proxy, a lost
// NAT entry) would otherwise block the polling loop forever, with nothing
// logged. Other methods are passed through untouched: uploads and downloads
// may legitimately take long.
type pollingCaller struct {
	client  *http.Client
	next    ta.Caller
	timeout time.Duration
}

// NewPollingCaller calls the Bot API through client, bounding each poll with
// timeout. The timeout must exceed the long-polling timeout sent to Telegram.
func NewPollingCaller(client *http.Client, timeout time.Duration) ta.Caller {
	return &pollingCaller{client: client, next: ta.HTTPCaller{Client: client}, timeout: timeout}
}

// Call implements telegoapi.Caller. An expired deadline surfaces as
// context.DeadlineExceeded, which telego retries; the parent's cancellation
// stays context.Canceled, which stops polling.
func (c *pollingCaller) Call(parent context.Context, url string, data *ta.RequestData) (*ta.Response, error) {
	if !strings.HasSuffix(url, pollingMethodSuffix) {
		return c.next.Call(parent, url, data)
	}

	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()

	response, err := c.next.Call(ctx, url, data)
	if err != nil && parent.Err() == nil {
		// Make the retry start clean. net/http keeps dialing after the
		// request that asked for the connection gave up, and a SOCKS5
		// handshake has no deadline of its own: without this, every retry
		// against a wedged proxy would leak a connection. This also drops a
		// pooled connection that has nothing else running on it.
		c.client.CloseIdleConnections()
	}

	return response, err
}
