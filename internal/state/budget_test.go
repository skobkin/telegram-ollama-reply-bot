package state_test

import (
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

type boundedStore struct {
	state.ConversationStore
	timeout time.Duration
}

func (s boundedStore) OperationTimeout() time.Duration { return s.timeout }

func TestRecordBudget(t *testing.T) {
	t.Parallel()

	const base = 5 * time.Second
	for _, tc := range []struct {
		name  string
		store state.ConversationStore
		want  time.Duration
	}{
		{"no store", nil, base},
		{"store without an operation timeout", struct{ state.ConversationStore }{}, base},
		{"zero operation timeout", boundedStore{}, base},
		{"negative operation timeout", boundedStore{timeout: -time.Second}, base},
		{"two operations fit the base", boundedStore{timeout: time.Second}, base},
		{"operation timeout equal to the base", boundedStore{timeout: base}, 11 * time.Second},
		{"long operation timeout", boundedStore{timeout: 30 * time.Second}, 61 * time.Second},
	} {
		if got := state.RecordBudget(tc.store, base); got != tc.want {
			t.Errorf("%s: RecordBudget = %v, want %v", tc.name, got, tc.want)
		}
	}
}
