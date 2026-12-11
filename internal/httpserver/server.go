// Package httpserver is the bot's HTTP listener: the unauthenticated health
// endpoint and, mounted on top of it, the web admin UI.
package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Server limits. The listener is reachable from outside the container, so
// every phase of a request is bounded.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = 30 * time.Second
	WriteTimeout      = 60 * time.Second
	IdleTimeout       = 120 * time.Second
	MaxHeaderBytes    = 64 << 10
	// MaxBodyBytes caps every request body served by the mounted handler.
	MaxBodyBytes = 1 << 20
	// ShutdownTimeout bounds the graceful stop after the context is canceled.
	ShutdownTimeout = 5 * time.Second
)

// Server is the HTTP listener. GET /healthz is always served; every other
// path goes to the handler given to Mount, or answers 404 without one.
type Server struct {
	addr   string
	logger *slog.Logger
	http   *http.Server

	mounted atomic.Pointer[http.Handler]

	mu       sync.Mutex
	listener net.Listener
}

// New builds a server for addr. It does not listen until Listen or Run.
func New(addr string, health *Health, logger *slog.Logger) *Server {
	s := &Server{addr: addr, logger: logger}

	mux := http.NewServeMux()
	mux.Handle("/healthz", health.handler())
	mux.HandleFunc("/", s.serveMounted)

	s.http = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	return s
}

// Mount serves every path except /healthz with h. It is safe to call at any
// time, including while the server is running: until something is mounted,
// those paths answer 404. A later call replaces the handler.
func (s *Server) Mount(h http.Handler) { s.mounted.Store(&h) }

func (s *Server) serveMounted(w http.ResponseWriter, r *http.Request) {
	mounted := s.mounted.Load()
	if mounted == nil || *mounted == nil {
		refuse(w, http.StatusNotFound)

		return
	}

	// A declared oversize body is refused up front; an undeclared one
	// (chunked) is cut off by the reader, whose error the handler sees.
	if r.ContentLength > MaxBodyBytes {
		refuse(w, http.StatusRequestEntityTooLarge)

		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	(*mounted).ServeHTTP(w, r)
}

// refuse answers with the listener's own refusal. Like /healthz it is never
// cached, and nosniff keeps the plain text from being read as anything else
// (http.Error sets it too; stated here so that it does not depend on that).
func refuse(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.Error(w, http.StatusText(status), status)
}

// Listen binds the address, so that a bind failure (address in use, bad
// address) can be reported at startup rather than from the serving goroutine.
// Run calls it when it has not been called.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.listener != nil {
		return nil
	}

	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("http listener: %w", err)
	}
	s.listener = l

	return nil
}

// Addr returns the bound address, or "" before Listen.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.listener == nil {
		return ""
	}

	return s.listener.Addr().String()
}

// Run serves until ctx is canceled, then stops gracefully within
// ShutdownTimeout. It returns nil on a clean stop.
func (s *Server) Run(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	l := s.listener
	s.mu.Unlock()

	s.logger.Info("http listener started", "addr", l.Addr().String())

	serveErr := make(chan error, 1)
	go func() { serveErr <- s.http.Serve(l) }()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return fmt.Errorf("http listener: %w", err)
	case <-ctx.Done():
	}

	// The root context is already canceled: the stop needs its own budget.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ShutdownTimeout)
	defer cancel()

	if err := s.http.Shutdown(stopCtx); err != nil {
		_ = s.http.Close()
		s.awaitServe(serveErr)

		return fmt.Errorf("http listener shutdown: %w", err)
	}
	s.awaitServe(serveErr)
	s.logger.Info("http listener stopped")

	return nil
}

// awaitServe waits for Serve to return after a shutdown and logs anything
// but the expected closed-server result.
func (s *Server) awaitServe(serveErr <-chan error) {
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.logger.Warn("http listener serve error during shutdown", "error", err)
	}
}
