package memory

import (
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/state"
)

// The black-box rules of Overview, ReadTail and ReadRange live in the contract
// suite (statetest). AppendMessage always fills CreatedAt, so a retained
// message without a time is only reachable from inside the engine.

func TestRetainedInfoDropsBoundsWhenATimeIsMissing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if got := retainedInfo(nil); got != (state.RetainedInfo{}) {
		t.Fatalf("retainedInfo(nil) = %+v, want zero", got)
	}

	partial := retainedInfo([]state.Message{{CreatedAt: now}, {}})
	if partial.Count != 2 || !partial.Oldest.IsZero() || !partial.Newest.IsZero() {
		t.Fatalf("retainedInfo with a missing time = %+v, want count 2 without bounds", partial)
	}

	unordered := retainedInfo([]state.Message{{CreatedAt: now}, {CreatedAt: now.Add(-time.Hour)}, {CreatedAt: now.Add(-30 * time.Minute)}})
	if unordered.Count != 3 || !unordered.Oldest.Equal(now.Add(-time.Hour)) || !unordered.Newest.Equal(now) {
		t.Fatalf("retainedInfo out of order = %+v, want %v..%v", unordered, now.Add(-time.Hour), now)
	}

	local := time.FixedZone("local", 3*60*60)
	zoned := retainedInfo([]state.Message{{CreatedAt: now.In(local)}})
	if zoned.Oldest.Location() != time.UTC || zoned.Newest.Location() != time.UTC {
		t.Fatalf("retained bounds must be UTC, got %v and %v", zoned.Oldest.Location(), zoned.Newest.Location())
	}
}
