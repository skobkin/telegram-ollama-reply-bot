package historyd

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Gate headers. A client sends both on every request (the epoch is not
// checked on SystemService/Hello); the daemon sends both back on every
// response to a caller that passed the token check, errors included, so a
// client can adopt a new epoch.
const (
	HeaderProtocol = "x-historyd-protocol"
	HeaderEpoch    = "x-historyd-epoch"
)

const (
	headerAuthorization = "Authorization"
	bearerPrefix        = "Bearer "
	// gateWarnInterval bounds the WARN lines about rejected requests.
	gateWarnInterval = time.Minute
)

// tokenChecker compares a presented bearer token with the configured one in
// constant time over SHA-256 digests, so neither the content nor the length
// of the token leaks through timing.
type tokenChecker struct {
	digest [sha256.Size]byte
}

func newTokenChecker(token string) tokenChecker {
	return tokenChecker{digest: sha256.Sum256([]byte(token))}
}

// ok reports whether h carries exactly one Authorization header of the form
// "Bearer <token>": case-sensitive scheme, one space, nothing else.
func (c tokenChecker) ok(h http.Header) bool {
	values := h.Values(headerAuthorization)
	var presented string
	if len(values) == 1 {
		presented = values[0]
	}
	token, hasScheme := strings.CutPrefix(presented, bearerPrefix)
	// The digest is compared even when the shape is wrong, so every
	// rejection does the same work.
	got := sha256.Sum256([]byte(token))
	match := subtle.ConstantTimeCompare(got[:], c.digest[:]) == 1

	return len(values) == 1 && hasScheme && token != "" && match
}

// gateLog logs rejected requests: each at DEBUG, and at most one WARN line
// per gateWarnInterval counting the rejections per reason since the last
// one. Neither line carries a header value.
type gateLog struct {
	logger *slog.Logger
	now    func() time.Time

	mu       sync.Mutex
	pending  map[string]int64
	warned   bool
	lastWarn time.Time
}

func newGateLog(logger *slog.Logger, now func() time.Time) *gateLog {
	return &gateLog{logger: logger, now: now, pending: map[string]int64{}}
}

// reject records one rejected request; rpc is a known method name or
// "unknown", never the raw path.
func (g *gateLog) reject(ctx context.Context, reason, rpc string) {
	g.logger.DebugContext(ctx, "historyd request rejected", "reason", reason, "rpc", rpc)

	g.mu.Lock()
	g.pending[reason]++
	now := g.now()
	if g.warned && now.Sub(g.lastWarn) < gateWarnInterval {
		g.mu.Unlock()

		return
	}
	counts := make([]any, 0, len(g.pending))
	for _, r := range slices.Sorted(maps.Keys(g.pending)) {
		counts = append(counts, slog.Int64(r, g.pending[r]))
	}
	clear(g.pending)
	g.warned = true
	g.lastWarn = now
	g.mu.Unlock()

	g.logger.WarnContext(ctx, "historyd requests rejected", slog.Group("rejected", counts...))
}
