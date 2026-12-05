package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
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
	health  *PollingHealth
}

// NewPollingCaller calls the Bot API through client, bounding each poll with
// timeout and reporting its outcome to health. The timeout must exceed the
// long-polling timeout sent to Telegram.
func NewPollingCaller(client *http.Client, timeout time.Duration, health *PollingHealth) ta.Caller {
	return &pollingCaller{
		client:  client,
		next:    ta.HTTPCaller{Client: client},
		timeout: timeout,
		health:  health,
	}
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

	c.health.pollStarted()
	response, err := c.next.Call(ctx, url, data)
	switch {
	case parent.Err() != nil:
		c.health.pollAbandoned()
	case err != nil:
		c.health.pollFailed(failureReason(err), 0)
		// Make the retry start clean. net/http keeps dialing after the
		// request that asked for the connection gave up, and a SOCKS5
		// handshake has no deadline of its own: without this, every retry
		// against a wedged proxy would leak a connection. This also drops a
		// pooled connection that has nothing else running on it.
		c.client.CloseIdleConnections()
	case !response.Ok:
		errorCode := 0
		if response.Error != nil {
			errorCode = response.ErrorCode
		}
		c.health.pollFailed(reasonAPIError, errorCode)
	default:
		c.health.pollSucceeded(countUpdates(response.Result))
	}

	return response, err
}

// failureReason tells a connection that did not deliver a response apart from
// a response that could not be used.
func failureReason(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return reasonPollTimeout
	case errors.As(err, &netErr), errors.Is(err, io.ErrUnexpectedEOF):
		return reasonTransportError
	default:
		return reasonAPIError
	}
}

// countUpdates returns how many updates a getUpdates result holds. telego
// decodes the result itself and reports what is wrong with it.
func countUpdates(result []byte) int {
	var updates []json.RawMessage
	if err := json.Unmarshal(result, &updates); err != nil {
		return 0
	}

	return len(updates)
}
