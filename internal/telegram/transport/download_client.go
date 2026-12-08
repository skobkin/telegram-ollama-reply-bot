package transport

import (
	"log/slog"
	"net/http"

	"telegram-ollama-reply-bot/internal/support/httpclient"
)

// NewDownloadHTTPClient builds a client for Telegram file downloads, which use
// connections of their own. It has the same health check as the Bot API
// client, but a lost ping here is not a polling outage: the request waiting on
// the connection fails and its caller reports that.
func NewDownloadHTTPClient() *http.Client {
	client := httpclient.New()
	withHTTP2HealthCheck(client, sendPingTimeout, pingTimeout, logDownloadHTTP2Error)

	return client
}

// logDownloadHTTP2Error looks the default logger up at call time: a client may
// be built before logging is configured.
func logDownloadHTTP2Error(errorType string) {
	slog.Default().Debug("telegram file download http2 error", "type", errorType)
}
