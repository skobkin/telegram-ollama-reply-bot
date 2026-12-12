package historyd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state"
)

// NewEpoch returns a fresh daemon epoch: 16 random bytes as 32 hex
// characters.
func NewEpoch() string {
	var b [16]byte
	// crypto/rand.Read never returns an error; it crashes the program when
	// the system source fails.
	_, _ = rand.Read(b[:])

	return hex.EncodeToString(b[:])
}

// ServiceOptions configures a Service.
type ServiceOptions struct {
	// Epoch identifies this daemon instance; empty means NewEpoch().
	Epoch string
	// BuildVersion is reported by Hello.
	BuildVersion string
	// Now is the clock for uptime and durations; nil means time.Now.
	Now func() time.Time
	// Logger receives the handler logs; nil means slog.Default().
	Logger *slog.Logger
}

// Service serves the storage contract over ConnectRPC. Its handlers are thin:
// validate, call the store with the request context, convert, return. Every
// error goes through ToConnectError, so no error text reaches the wire.
// Authentication, size limits and the HTTP server are the caller's.
type Service struct {
	conv         state.ConversationStore
	images       state.ImageStore
	epoch        string
	buildVersion string
	now          func() time.Time
	started      time.Time
	logger       *slog.Logger
}

// Handler is one service mounted at its Connect path.
type Handler struct {
	Path    string
	Handler http.Handler
}

// NewService returns a Service over the given stores; uptime is measured from
// this call.
func NewService(conv state.ConversationStore, images state.ImageStore, opts ServiceOptions) *Service {
	if opts.Epoch == "" {
		opts.Epoch = NewEpoch()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	return &Service{
		conv:         conv,
		images:       images,
		epoch:        opts.Epoch,
		buildVersion: opts.BuildVersion,
		now:          opts.Now,
		started:      opts.Now(),
		logger:       opts.Logger,
	}
}

// Epoch returns the daemon epoch reported by Hello.
func (s *Service) Epoch() string {
	return s.epoch
}

// Handlers returns the History, ImageCache and System service handlers, each
// built with opts.
func (s *Service) Handlers(opts ...connect.HandlerOption) []Handler {
	var out []Handler
	add := func(path string, h http.Handler) {
		out = append(out, Handler{Path: path, Handler: h})
	}
	add(historydv1connect.NewHistoryServiceHandler(historyServer{s}, opts...))
	add(historydv1connect.NewImageCacheServiceHandler(imageServer{s}, opts...))
	add(historydv1connect.NewSystemServiceHandler(systemServer{s}, opts...))

	return out
}

// rpcCall carries the content-free identity of one call for its logs.
type rpcCall struct {
	rpc     string
	chatID  int64
	topicID int64
	start   time.Time
}

func (s *Service) begin(rpc string, scope *historydv1.Scope) rpcCall {
	return rpcCall{rpc: rpc, chatID: scope.GetChatId(), topicID: scope.GetTopicId(), start: s.now()}
}

// fail maps err to the wire. Only an Internal error is logged, at WARN, with
// the error's Go type as its class: its text may carry request content.
func (s *Service) fail(ctx context.Context, c rpcCall, err error) error {
	ce := ToConnectError(err)
	if ce.Code() == connect.CodeInternal {
		s.logger.WarnContext(ctx, "historyd rpc failed",
			"rpc", c.rpc,
			"chat_id", c.chatID,
			"topic_id", c.topicID,
			"error_class", fmt.Sprintf("%T", err),
		)
	}

	return ce
}

// done logs a served call at DEBUG; attrs are counts only.
func (s *Service) done(ctx context.Context, c rpcCall, attrs ...any) {
	if !s.logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	args := append([]any{
		"rpc", c.rpc,
		"chat_id", c.chatID,
		"topic_id", c.topicID,
		"duration", s.now().Sub(c.start),
	}, attrs...)
	s.logger.DebugContext(ctx, "historyd rpc served", args...)
}

// validScope converts the scope of a request its validator accepted.
func validScope(s *historydv1.Scope) state.ConversationScope {
	scope, _ := scopeFromProto(s)

	return scope
}
