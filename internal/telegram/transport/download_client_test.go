package transport

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/support/testsocks"
)

// File downloads have their own HTTP/2 connection, which has to be dropped
// when it silently stops forwarding, without that being reported as a polling
// outage. Not parallel: it captures the default logger.
func TestDownloadClientDropsBlackholedConnection(t *testing.T) {
	logs := &logRecorder{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	client := NewDownloadHTTPClient()
	proxy, base := testsocks.Reroute(t, client)

	testsocks.RequireRecovery(t, proxy, func(ctx context.Context) error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close() //nolint:errcheck // read-side cleanup
		_, err = io.ReadAll(response.Body)

		return err
	})

	output := logs.text()
	if !strings.Contains(output, lostPingErrorType) {
		t.Fatalf("the lost ping is not logged: %q", output)
	}
	if strings.Contains(output, `"level":"WARN"`) || strings.Contains(output, "polling") {
		t.Fatalf("a download failure must not look like a polling outage: %q", output)
	}
}
