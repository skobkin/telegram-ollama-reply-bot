package state

import (
	"errors"
	"testing"
)

func TestReactionResultResolved(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status ReactionStatus
		want   bool
	}{
		{"target missing", ReactionTargetMissing, false},
		{"applied", ReactionApplied, true},
		{"unchanged", ReactionUnchanged, true},
		{"stale", ReactionStale, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := (ReactionResult{Status: tc.status}).Resolved(); got != tc.want {
				t.Fatalf("Resolved() for %v = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

func TestStatusZeroValuesAreUnset(t *testing.T) {
	t.Parallel()

	if AppendStored == 0 || AppendAlreadyPresent == 0 || AppendStored == AppendAlreadyPresent {
		t.Fatalf("append statuses must be distinct and non-zero: %v %v", AppendStored, AppendAlreadyPresent)
	}
	seen := map[ReactionStatus]bool{}
	for _, status := range []ReactionStatus{ReactionTargetMissing, ReactionApplied, ReactionUnchanged, ReactionStale} {
		if status == 0 || seen[status] {
			t.Fatalf("reaction status %v is zero or duplicated", status)
		}
		seen[status] = true
	}
}

func TestSentinelErrorsAreDistinct(t *testing.T) {
	t.Parallel()

	sentinels := []error{ErrNotFound, ErrStale, ErrUnavailable, ErrIncompatible, ErrEpochChanged, ErrInvalid}
	for i, left := range sentinels {
		if left == nil {
			t.Fatalf("sentinel %d is nil", i)
		}
		for j, right := range sentinels {
			if got := errors.Is(left, right); got != (i == j) {
				t.Fatalf("errors.Is(sentinel %d, sentinel %d) = %v", i, j, got)
			}
		}
	}
}
