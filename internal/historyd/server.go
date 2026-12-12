package historyd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"

	"telegram-ollama-reply-bot/internal/config"
	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
)

// http.Server settings. ReadTimeout cuts a slow body, ReadHeaderTimeout slow
// headers; WriteTimeout leaves room for RequestTimeout plus the write.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 60 * time.Second
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 64 << 10
	shutdownTimeout   = 5 * time.Second
)

// ServerConfig configures a Server.
type ServerConfig struct {
	// Token is the bearer token every request must present. Required.
	Token string
	// Logger receives the server logs; nil means slog.Default().
	Logger *slog.Logger
}

// Server is the authenticated, bounded HTTP front of a Service.
//
// Every request passes a gate in HTTP middleware that wraps the whole mux, so
// it runs on headers only, before the body is read, and covers unknown paths:
// bearer token (Unauthenticated), then x-historyd-protocol
// (FailedPrecondition/PROTOCOL_MISMATCH), then x-historyd-epoch except on
// SystemService/Hello (FailedPrecondition/EPOCH_CHANGED), then a declared
// Content-Length over MaxRequestBytes (ResourceExhausted/REQUEST_TOO_LARGE).
// The request context then gets the RequestTimeout ceiling.
type Server struct {
	handler   http.Handler
	logger    *slog.Logger
	token     tokenChecker
	protocol  string
	epoch     string
	errWriter *connect.ErrorWriter
	gateLog   *gateLog
	panics    *panicRecovery
	// methods maps each known procedure path to its method name, so logs
	// never carry a raw request path.
	methods map[string]string
}

// NewServer returns a Server for svc. It fails on a nil service or a token
// that config.ValidateAuthToken refuses.
func NewServer(svc *Service, cfg ServerConfig) (*Server, error) {
	if svc == nil {
		return nil, errors.New("historyd: server needs a service")
	}
	if err := config.ValidateAuthToken(cfg.Token); err != nil {
		return nil, fmt.Errorf("historyd: server token: %w", err)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		logger:    logger,
		token:     newTokenChecker(cfg.Token),
		protocol:  strconv.Itoa(ProtocolVersion),
		epoch:     svc.Epoch(),
		errWriter: connect.NewErrorWriter(),
		gateLog:   newGateLog(logger, time.Now),
		panics:    &panicRecovery{logger: logger},
		methods:   knownMethods(),
	}

	mux := http.NewServeMux()
	for _, h := range svc.Handlers(
		connect.WithReadMaxBytes(MaxRequestBytes),
		connect.WithSendMaxBytes(MaxResponseBytes),
		connect.WithInterceptors(responseLimit()),
	) {
		mux.Handle(h.Path, h.Handler)
	}
	s.handler = s.gate(mux)

	return s, nil
}

// knownMethods lists the procedures of the historyd.v1 services.
func knownMethods() map[string]string {
	methods := map[string]string{}
	for _, fd := range []protoreflect.FileDescriptor{
		historydv1.File_historyd_v1_history_proto,
		historydv1.File_historyd_v1_image_cache_proto,
		historydv1.File_historyd_v1_system_proto,
	} {
		services := fd.Services()
		for i := range services.Len() {
			svc := services.Get(i)
			ms := svc.Methods()
			for j := range ms.Len() {
				name := string(ms.Get(j).Name())
				methods["/"+string(svc.FullName())+"/"+name] = name
			}
		}
	}

	return methods
}

// Handler returns the gated handler of all services.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// gate wraps next with the header checks, the request size check, the
// request context ceiling and panic recovery.
func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpc, ok := s.methods[r.URL.Path]
		if !ok {
			rpc = "unknown"
		}
		defer s.recoverHTTP(w, r, rpc)

		if !s.token.ok(r.Header) {
			s.reject(w, r, rpc, connect.CodeUnauthenticated, ReasonUnauthenticated)

			return
		}
		// Only a caller holding the token learns the protocol and epoch.
		w.Header().Set(HeaderProtocol, s.protocol)
		w.Header().Set(HeaderEpoch, s.epoch)
		if !singleValue(r.Header, HeaderProtocol, s.protocol) {
			s.reject(w, r, rpc, connect.CodeFailedPrecondition, ReasonProtocolMismatch)

			return
		}
		if r.URL.Path != historydv1connect.SystemServiceHelloProcedure && !singleValue(r.Header, HeaderEpoch, s.epoch) {
			s.reject(w, r, rpc, connect.CodeFailedPrecondition, ReasonEpochChanged)

			return
		}
		if r.ContentLength > MaxRequestBytes {
			s.reject(w, r, rpc, connect.CodeResourceExhausted, ReasonRequestTooLarge)

			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), RequestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// singleValue reports whether h carries key exactly once, equal to want.
func singleValue(h http.Header, key, want string) bool {
	values := h.Values(key)

	return len(values) == 1 && values[0] == want
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request, rpc string, code connect.Code, reason string) {
	s.gateLog.reject(r.Context(), reason, rpc)
	s.writeError(w, r, newReasonError(code, reason))
}

// writeError writes err in the wire form of the request's protocol. A write
// failure means the client is gone; there is nothing left to tell it.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err *connect.Error) {
	_ = s.errWriter.Write(w, r, err)
}

// recoverHTTP turns a panic anywhere below the gate, RPC handlers and the
// stores included, into Internal. It is the only recovery layer: connect's
// unary handlers write nothing before the handler returns, so the error
// reaches the client intact. Like net/http, it lets http.ErrAbortHandler
// through.
func (s *Server) recoverHTTP(w http.ResponseWriter, r *http.Request, rpc string) {
	v := recover()
	if v == nil {
		return
	}
	if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(v)
	}
	s.writeError(w, r, s.panics.record(r.Context(), rpc))
}

// newHTTPServer returns the http.Server for Serve: HTTP/1.1 and h2c, no TLS.
func (s *Server) newHTTPServer() *http.Server {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	return &http.Server{
		Handler:           s.handler,
		Protocols:         &protocols,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// net/http's own messages stay at DEBUG: they may name client
		// addresses and malformed input.
		ErrorLog: slog.NewLogLogger(s.logger.Handler(), slog.LevelDebug),
	}
}

// Serve serves on l until ctx is done, then shuts down gracefully within
// shutdownTimeout and closes what is left. It returns nil on a graceful stop.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	hs := s.newHTTPServer()
	served := make(chan error, 1)
	go func() { served <- hs.Serve(l) }()

	select {
	case err := <-served:
		return fmt.Errorf("historyd: serve: %w", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := hs.Shutdown(shutdownCtx); err != nil {
		_ = hs.Close()
		if serveErr := <-served; serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			err = errors.Join(err, serveErr)
		}

		return fmt.Errorf("historyd: shutdown: %w", err)
	}
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("historyd: serve: %w", err)
	}

	return nil
}
