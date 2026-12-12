package statistics

import (
	"encoding/json"
	"time"
)

// LiveStatus is the per-request live block appended to the /stats JSON: the
// history storage backend and the admin alert state. It is computed on each
// request and never persisted; it carries only counters, states and error
// kinds, never chat content, keys, URLs or error text.
type LiveStatus struct {
	History *HistoryStatus `json:"history,omitempty"`
	Alerts  *AlertsStatus  `json:"alerts,omitempty"`
}

// HistoryStatus describes the history backend. A section that could not be
// read carries its *_error kind (a fixed set: unavailable, incompatible,
// epoch_changed, timeout, error) instead of its totals.
type HistoryStatus struct {
	Backend            string              `json:"backend"`
	Availability       AvailabilityStatus  `json:"availability"`
	Conversations      *ConversationTotals `json:"conversations,omitempty"`
	ConversationsError string              `json:"conversations_error,omitempty"`
	ImageCache         *ImageCacheTotals   `json:"image_cache,omitempty"`
	ImageCacheError    string              `json:"image_cache_error,omitempty"`
	Daemon             *DaemonStatus       `json:"daemon,omitempty"`
	Gate               *GateTotals         `json:"gate,omitempty"`
	Outbox             *OutboxTotals       `json:"outbox,omitempty"`
	OldMessagesSkipped int64               `json:"old_messages_skipped"`
}

// AvailabilityStatus is the history availability state and the instant it
// was entered (omitted when unknown).
type AvailabilityStatus struct {
	State string    `json:"state"`
	Since time.Time `json:"since,omitzero"`
}

// ConversationTotals are the conversation-store totals.
type ConversationTotals struct {
	Streams           int   `json:"streams"`
	Messages          int   `json:"messages"`
	ApproxBytes       int64 `json:"approx_bytes"`
	StreamEvictions   int64 `json:"stream_evictions"`
	TrimmedMessages   int64 `json:"trimmed_messages"`
	SummaryCommits    int64 `json:"summary_commits"`
	SummaryRejections int64 `json:"summary_rejections"`
}

// ImageCacheTotals are the image description cache totals.
type ImageCacheTotals struct {
	Entries     int   `json:"entries"`
	ApproxBytes int64 `json:"approx_bytes"`
	Hits        int64 `json:"hits"`
	Misses      int64 `json:"misses"`
	Evictions   int64 `json:"evictions"`
}

// DaemonStatus describes the remote history daemon. Epoch is shown as its
// first 8 characters, Uptime as a duration string rounded to the second.
type DaemonStatus struct {
	BuildVersion     string `json:"build_version,omitempty"`
	Epoch            string `json:"epoch,omitempty"`
	Uptime           string `json:"uptime,omitempty"`
	Error            string `json:"error,omitempty"`
	EpochChanges     int64  `json:"epoch_changes"`
	ObservedFailures int64  `json:"observed_failures"`
}

// GateTotals are the update-gate counters.
type GateTotals struct {
	Closures       int64     `json:"closures"`
	ClosedTotal    string    `json:"closed_total"`
	ClosedSince    time.Time `json:"closed_since,omitzero"`
	CatchUpUpdates int64     `json:"catch_up_updates"`
}

// OutboxTotals are the write-outbox counters.
type OutboxTotals struct {
	Depth   int   `json:"depth"`
	Bytes   int64 `json:"bytes"`
	Queued  int64 `json:"queued"`
	Flushed int64 `json:"flushed"`
	Dropped int64 `json:"dropped"`
	Lost    int64 `json:"lost"`
}

// AlertsStatus is the admin alert state. Open renders as [] when empty.
type AlertsStatus struct {
	Open         []OpenAlert `json:"open"`
	Raised       uint64      `json:"raised"`
	Resolved     uint64      `json:"resolved"`
	Events       uint64      `json:"events"`
	Sent         uint64      `json:"sent"`
	SendFailures uint64      `json:"send_failures"`
	Undelivered  uint64      `json:"undelivered"`
}

// OpenAlert is one unresolved alert, identified by its fixed key.
type OpenAlert struct {
	Key       string    `json:"key"`
	Since     time.Time `json:"since"`
	Notified  bool      `json:"notified"`
	Resolving bool      `json:"resolving"`
}

// statusDocument flattens the general snapshot and the live block into one
// object: the embedded structs have no tag, so their keys appear in order.
type statusDocument struct {
	GeneralSnapshot
	LiveStatus
}

// StatusJSON renders the /stats and admin-screen document: the general keys
// exactly as GeneralJSON renders them (same order, indent and error
// fallback), then the history block, then the alerts block. A zero
// LiveStatus yields the GeneralJSON output unchanged.
func StatusJSON(general GeneralSnapshot, live LiveStatus) string {
	if live.Alerts != nil && live.Alerts.Open == nil {
		alerts := *live.Alerts
		alerts.Open = []OpenAlert{}
		live.Alerts = &alerts
	}

	data, err := json.MarshalIndent(statusDocument{GeneralSnapshot: general, LiveStatus: live}, "", "  ")
	if err != nil {
		return "{\"error\": \"cannot serialize stats\"}"
	}

	return string(data)
}

// LiveDuration renders a duration as a Go duration string rounded to the
// second.
func LiveDuration(d time.Duration) string {
	return d.Round(time.Second).String()
}

// LiveTime normalizes an instant for the live block: zero stays zero (so
// omitzero drops it), anything else is UTC at second precision.
func LiveTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}

	return t.UTC().Truncate(time.Second)
}
