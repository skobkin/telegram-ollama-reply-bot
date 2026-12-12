package historyd

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// The history work after a confirmed send runs on a context of
// state.RecordBudget: against a stalled daemon its quote lookup and its append
// must both report the daemon, not the caller's deadline.
func TestClientStalledDaemonUnderRecordBudgetIsUnavailable(t *testing.T) {
	t.Parallel()

	const timeout = 200 * time.Millisecond

	d := newTestDaemon(t)
	// Hello runs with the default budget; a loaded CPU may not fit it into
	// the short one.
	c := helloClient(t, d, nil)
	c.timeout = timeout

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	d.setHook(func(_ http.ResponseWriter, r *http.Request, _ int64) bool {
		select {
		case <-r.Context().Done():
		case <-release:
		}

		return true
	})

	store := c.Conversations()
	// The base equals the operation timeout, as with the default settings.
	ctx, cancel := context.WithTimeout(t.Context(), state.RecordBudget(store, timeout))
	defer cancel()

	scope := state.ConversationScope{ChatID: 1}
	_, lookupErr := store.GetMessages(ctx, scope, []int{1})
	_, appendErr := store.AppendMessage(ctx, scope, userMessage(2, "hi"))
	for name, err := range map[string]error{"GetMessages": lookupErr, "AppendMessage": appendErr} {
		if !errors.Is(err, state.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s error = %v, want ErrUnavailable and not DeadlineExceeded", name, err)
		}
	}
}
