package state

import (
	"context"
	"sync"
)

// EpochPin ties the history calls of one turn to one backend instance. The
// remote backend binds it to the epoch of the first call that may bind it,
// and fails it when a later call sees another epoch or is rejected; the turn
// then fails closed instead of mixing two histories. The memory backend never
// touches a pin.
//
// All methods are safe on a nil pin and for concurrent use.
type EpochPin struct {
	mu    sync.Mutex
	epoch string
	err   error
}

type epochPinKey struct{}

// WithEpochPin returns ctx carrying a pin and the pin. A pin already on ctx
// is reused, so nested callers share one.
func WithEpochPin(ctx context.Context) (context.Context, *EpochPin) {
	if p := EpochPinFrom(ctx); p != nil {
		return ctx, p
	}
	p := &EpochPin{}

	return context.WithValue(ctx, epochPinKey{}, p), p
}

// CarryEpochPin returns dst carrying src's pin, if src has one; otherwise dst
// unchanged. It lets work that outlives the request context (a detached task
// context) stay on the turn's pin.
func CarryEpochPin(dst, src context.Context) context.Context {
	p := EpochPinFrom(src)
	if p == nil {
		return dst
	}

	return context.WithValue(dst, epochPinKey{}, p)
}

// EpochPinFrom returns the pin on ctx, or nil when there is none.
func EpochPinFrom(ctx context.Context) *EpochPin {
	p, _ := ctx.Value(epochPinKey{}).(*EpochPin)

	return p
}

// Bind binds an unbound pin to epoch. The first non-empty epoch wins; an
// empty one changes nothing. It returns false only when the pin is bound to
// another epoch.
func (p *EpochPin) Bind(epoch string) bool {
	if p == nil || epoch == "" {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.epoch == "" {
		p.epoch = epoch

		return true
	}

	return p.epoch == epoch
}

// Epoch returns the bound epoch, or "" while unbound.
func (p *EpochPin) Epoch() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.epoch
}

// Fail records err as the pin's failure. The first error wins; nil is
// ignored.
func (p *EpochPin) Fail(err error) {
	if p == nil || err == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		p.err = err
	}
}

// Err returns the pin's failure, or nil.
func (p *EpochPin) Err() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.err
}
