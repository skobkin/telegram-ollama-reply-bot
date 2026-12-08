package transport

import (
	"net/http"
	"time"

	"telegram-ollama-reply-bot/internal/support/httpclient"
)

// The HTTP/2 health check of the Telegram connection. Long polling brings a
// response every few seconds, so a ping is only sent on a silent connection.
// The two together stay below the polling deadline, so a dead connection is
// already gone when the next poll is made.
const (
	sendPingTimeout = 15 * time.Second
	pingTimeout     = 10 * time.Second
)

// NewHTTPClient builds the client for the Telegram Bot API.
//
// api.telegram.org speaks HTTP/2, so every call shares one connection. If it
// silently stops forwarding data, cancelling a request does not close it, and
// net/http sends no pings unless asked to: the connection would keep being
// reused. The health check drops it, failing whatever waits on it, and tells
// health.
func NewHTTPClient(health *PollingHealth) *http.Client {
	client := httpclient.New()
	withHTTP2HealthCheck(client, sendPingTimeout, pingTimeout, health.http2Error)

	return client
}

// withHTTP2HealthCheck enables ping-based health checks on a client whose
// transport is an *http.Transport. countError receives the HTTP/2 transport's
// error counter events.
func withHTTP2HealthCheck(client *http.Client, sendPing, ping time.Duration, countError func(string)) {
	transport := client.Transport.(*http.Transport)

	config := http.HTTP2Config{}
	if transport.HTTP2 != nil {
		config = *transport.HTTP2
	}
	config.SendPingTimeout = sendPing
	config.PingTimeout = ping
	config.CountError = countError
	transport.HTTP2 = &config
}
