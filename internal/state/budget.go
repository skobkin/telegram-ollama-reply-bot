package state

import "time"

// RecordBudget returns the time to give the history work that follows a
// confirmed send: base, or more for a store that bounds its own operations (the
// remote backend implements OperationTimeout). The work may take two of them in
// a row, as a quote lookup can run before the append. The caller's deadline
// must be later than both budgets: a backend that stalls then reports
// ErrUnavailable, not the caller's deadline, which is not reported as a
// failure.
func RecordBudget(store ConversationStore, base time.Duration) time.Duration {
	bounded, ok := store.(interface{ OperationTimeout() time.Duration })
	if !ok {
		return base
	}
	op := bounded.OperationTimeout()
	if op <= 0 {
		return base
	}

	return max(base, 2*op+time.Second)
}
