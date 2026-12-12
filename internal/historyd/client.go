package historyd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
	"telegram-ollama-reply-bot/internal/state"
)

// maxIdleConnsPerHost keeps enough idle connections for the concurrent calls
// of a few turns.
const maxIdleConnsPerHost = 16

// defaultRetryPauses are the pauses before the second and the third attempt
// of a retried call.
var defaultRetryPauses = []time.Duration{100 * time.Millisecond, 400 * time.Millisecond}

// ClientConfig configures a Client.
type ClientConfig struct {
	// BaseURL is the daemon's http or https base URL. Required.
	BaseURL string
	// Token is the bearer token. Required.
	Token string
	// Timeout is the budget of one operation, retries included. Required.
	Timeout time.Duration
	// Logger receives the client logs; nil means slog.Default().
	Logger *slog.Logger
	// OnEpochChange, when set, is called once per observed daemon restart.
	OnEpochChange func()
}

// HelloInfo is what Hello reports about the daemon.
type HelloInfo struct {
	BuildVersion string
	Epoch        string
	Uptime       time.Duration
}

// Client is the bot's ConnectRPC client of historyd. It sends the gate
// headers, tracks the daemon epoch, retries transient errors within its
// budget and enforces the epoch pin of the caller's context (state.EpochPin).
type Client struct {
	token         string
	timeout       time.Duration
	logger        *slog.Logger
	onEpochChange func()
	retryPauses   []time.Duration
	transport     *http.Transport

	history historydv1connect.HistoryServiceClient
	images  historydv1connect.ImageCacheServiceClient
	system  historydv1connect.SystemServiceClient

	mu    sync.Mutex
	epoch string

	observer atomic.Pointer[callObserver]
}

// callObserver receives the final outcome of a finished call (see observe).
type callObserver func(rpc string, err error)

// setObserver registers fn to be told the outcome of every client call, or
// clears it when fn is nil. The monitor is its one user. It returns the
// registration, which clearObserver takes to remove only that one; nil when fn
// is nil.
func (c *Client) setObserver(fn func(rpc string, err error)) *callObserver {
	if fn == nil {
		c.observer.Store(nil)

		return nil
	}
	obs := callObserver(fn)
	c.observer.Store(&obs)

	return &obs
}

// clearObserver removes the registration obs returned by setObserver, unless
// another has replaced it since: a later observer is not its predecessor's to
// remove.
func (c *Client) clearObserver(obs *callObserver) {
	c.observer.CompareAndSwap(obs, nil)
}

// observe reports the final outcome of one public call to the observer. The
// probes (Hello, Health) are the monitor's own and are not reported, nor is
// an error the caller's own context caused: neither says anything about the
// daemon.
func (c *Client) observe(rpc string, err error) {
	if rpc == helloRPC || rpc == healthRPC {
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if obs := c.observer.Load(); obs != nil {
		(*obs)(rpc, err)
	}
}

// NewClient returns a Client for cfg. It does no I/O. Its errors never carry
// the URL, which may hold a password.
func NewClient(cfg ClientConfig) (*Client, error) {
	switch {
	case cfg.BaseURL == "":
		return nil, errors.New("historyd: client needs a base URL")
	case cfg.Token == "":
		return nil, errors.New("historyd: client needs a token")
	case cfg.Timeout <= 0:
		return nil, errors.New("historyd: client timeout must be positive")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("historyd: client base URL must be an http or https URL")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = maxIdleConnsPerHost
	if u.Scheme == "http" {
		// The token and the history would cross the proxy in clear text.
		transport.Proxy = nil
	} else {
		transport.Proxy = http.ProxyFromEnvironment
	}
	hc := &http.Client{
		Transport: transport,
		// A redirect would carry the token to another address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	opts := []connect.ClientOption{connect.WithReadMaxBytes(MaxResponseBytes)}

	return &Client{
		token:         cfg.Token,
		timeout:       cfg.Timeout,
		logger:        logger,
		onEpochChange: cfg.OnEpochChange,
		retryPauses:   defaultRetryPauses,
		transport:     transport,
		history:       historydv1connect.NewHistoryServiceClient(hc, cfg.BaseURL, opts...),
		images:        historydv1connect.NewImageCacheServiceClient(hc, cfg.BaseURL, opts...),
		system:        historydv1connect.NewSystemServiceClient(hc, cfg.BaseURL, opts...),
	}, nil
}

// Epoch returns the daemon epoch the client last learned, or "" before any.
func (c *Client) Epoch() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.epoch
}

// adoptEpoch replaces the client's epoch with daemon's, but only while it is
// still sent, the one the observing request carried: a concurrent call may
// have adopted a newer one already. Replacing a known epoch is a restart: it
// logs one WARN and calls OnEpochChange.
func (c *Client) adoptEpoch(ctx context.Context, sent, daemon string) {
	c.mu.Lock()
	if daemon == "" || c.epoch != sent || c.epoch == daemon {
		c.mu.Unlock()

		return
	}
	previous := c.epoch
	c.epoch = daemon
	c.mu.Unlock()

	if previous == "" {
		return
	}
	c.logger.WarnContext(ctx, "historyd restarted", "previous_epoch", previous, "epoch", daemon)
	if c.onEpochChange != nil {
		c.onEpochChange()
	}
}

// errHelloProtocol reports a Hello answered with another protocol version.
var errHelloProtocol = fmt.Errorf("historyd: hello: protocol mismatch: %w", state.ErrIncompatible)

// Hello asks the daemon for its build, epoch and uptime, and adopts the
// epoch. Unlike other methods, its error names the Connect code and, on a
// transport failure, the cause ("connection refused", "no such host"), so the
// operator can tell why the bot cannot start.
func (c *Client) Hello(ctx context.Context) (HelloInfo, error) {
	sent := c.Epoch()
	res, _, err := call(ctx, c, helloRPC, callPlain, c.system.Hello, &historydv1.HelloRequest{})
	if err != nil {
		return HelloInfo{}, helloError(err)
	}
	if res.GetProtocolVersion() != ProtocolVersion {
		return HelloInfo{}, errHelloProtocol
	}
	c.adoptEpoch(ctx, sent, res.GetEpoch())

	return HelloInfo{
		BuildVersion: res.GetBuildVersion(),
		Epoch:        res.GetEpoch(),
		Uptime:       time.Duration(res.GetUptimeSeconds()) * time.Second,
	}, nil
}

// helloError adds the Connect code and the transport cause to err.
func helloError(err error) error {
	var ce *callError
	if !errors.As(err, &ce) {
		return err
	}
	if ce.cause != nil {
		// The cause is text only: a client deadline in it must not make the
		// error match context.DeadlineExceeded.
		return fmt.Errorf("historyd: hello failed (%s: %s): %w", ce.code, ce.cause.Error(), ce.err)
	}

	return fmt.Errorf("historyd: hello failed (%s): %w", ce.code, ce.err)
}

// Health is the daemon liveness check.
func (c *Client) Health(ctx context.Context) error {
	_, _, err := call(ctx, c, healthRPC, callPlain, c.system.Health, &historydv1.HealthRequest{})

	return err
}

// Close closes the idle connections.
func (c *Client) Close() {
	c.transport.CloseIdleConnections()
}

// protocolHeader is the x-historyd-protocol value.
var protocolHeader = strconv.Itoa(ProtocolVersion)
