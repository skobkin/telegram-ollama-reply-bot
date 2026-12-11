package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/httpserver"
)

func TestServeHTTPServesUntilStopped(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	health := &httpserver.Health{}
	server := httpserver.New("127.0.0.1:0", health, logger)

	stop, err := serveHTTP(context.Background(), server, logger)
	if err != nil {
		t.Fatalf("serveHTTP: %v", err)
	}
	addr := server.Addr()

	resp, err := http.Get("http://" + addr + "/healthz") //nolint:gosec,noctx // loopback test server
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 while starting", resp.StatusCode)
	}

	stop()
	stop() // idempotent: it is deferred as well as called on the normal path

	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = conn.Close()
		t.Error("listener still accepts connections after stop")
	}
}

func TestServeHTTPReportsListenFailureAsStartupError(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()

	server := httpserver.New(taken.Addr().String(), &httpserver.Health{}, logger)
	stop, err := serveHTTP(context.Background(), server, logger)

	if err == nil {
		stop()
		t.Fatal("expected a startup error for an address in use")
	}
}
