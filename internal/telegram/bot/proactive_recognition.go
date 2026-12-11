package bot

import (
	"context"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/llmcontext"
)

// recognitionBudget is the one deadline of the image recognition a proactive
// operation runs before its decision, when "Describe images before
// deciding" is on. Two call sites share it — the target preparation and the
// decision history read — so the whole pre-decision recognition is bounded
// once, by the processing timeout of the operation's snapshot, and not
// once per image or per call site. It is independent of the decision
// timeout, which stays about the decision backend.
//
// The clock starts at the first use, so an operation that never recognizes
// anything (switch off, no uncached image) never starts it. The deadline
// derives from the operation's own context: shutdown still cancels it.
type recognitionBudget struct {
	parent  context.Context
	timeout time.Duration
	derive  func(context.Context, time.Duration) (context.Context, context.CancelFunc)

	once   sync.Once
	ctx    context.Context
	cancel context.CancelFunc
}

// newRecognitionBudget builds the budget of one operation. A non-positive
// timeout means no deadline, like the processing deadline itself.
func (b *Bot) newRecognitionBudget(parent context.Context, timeout time.Duration) *recognitionBudget {
	return &recognitionBudget{parent: parent, timeout: timeout, derive: b.withProcessingDeadline}
}

// context returns the shared recognition context, starting its deadline on
// the first call.
func (r *recognitionBudget) context() context.Context {
	r.once.Do(func() {
		r.ctx, r.cancel = r.derive(r.parent, r.timeout)
	})

	return r.ctx
}

// contextFor returns the context an image hydration should run under: the
// shared recognition deadline when images may be recognized, else the
// fallback (cache lookups and placeholders need no recognition clock).
func (r *recognitionBudget) contextFor(fallback context.Context, images llmcontext.ImageRecognition) context.Context {
	if r == nil || !images.Enabled || images.CachedOnly {
		return fallback
	}

	return r.context()
}

// release frees the budget's timer. It is safe to call without any use.
func (r *recognitionBudget) release() {
	r.once.Do(func() {
		// Never used: make the later context() calls return a cancelled
		// context instead of starting a clock nobody releases.
		r.ctx, r.cancel = context.WithCancel(r.parent)
	})
	r.cancel()
}
