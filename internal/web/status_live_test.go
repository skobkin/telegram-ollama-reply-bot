package web

import (
	"context"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

// TestStatusShowsEveryHistoryAndAlertFigure pins that the redesigned page
// still renders each figure of #246 (history, alerts) for the remote backend
// with every store readable.
func TestStatusShowsEveryHistoryAndAlertFigure(t *testing.T) {
	t.Parallel()

	since := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	h := newStatusHarness(t, func(d *Deps) {
		d.LiveStatus = func(context.Context) statistics.LiveStatus {
			return statistics.LiveStatus{
				History: &statistics.HistoryStatus{
					Backend:      "remote",
					Availability: statistics.AvailabilityStatus{State: "available", Since: since},
					Conversations: &statistics.ConversationTotals{
						Streams: 4, Messages: 120, ApproxBytes: 5 << 20, TrimmedMessages: 33, StreamEvictions: 6,
						SummaryCommits: 8, SummaryRejections: 2,
					},
					ImageCache: &statistics.ImageCacheTotals{Entries: 12, ApproxBytes: 3 << 10, Hits: 40, Misses: 7, Evictions: 3},
					Daemon: &statistics.DaemonStatus{
						BuildVersion: "v9.9.9", Uptime: "3h", Epoch: "deadbeef", EpochChanges: 2, ObservedFailures: 5,
					},
					Gate: &statistics.GateTotals{Closures: 3, ClosedTotal: "2m0s", CatchUpUpdates: 11},
					Outbox: &statistics.OutboxTotals{
						Depth: 1, Bytes: 256, Queued: 20, Flushed: 15, Dropped: 3, Lost: 1,
					},
					OldMessagesSkipped: 9,
				},
				Alerts: &statistics.AlertsStatus{
					Open:   []statistics.OpenAlert{{Key: "historyd.unavailable", Since: since, Notified: true, Resolving: true}},
					Raised: 1, Resolved: 2, Events: 3, Sent: 4, SendFailures: 5, Undelivered: 6,
				},
			}
		}
	})

	body := h.statusBody()
	history := cardHTML(t, body, "status-history")
	alerts := cardHTML(t, body, "status-alerts")

	for _, want := range []string{
		`Backend</dt><dd>remote</dd>`,
		`Availability</dt><dd>available since 2026-01-02 03:00:00 UTC</dd>`,
		`Conversations</dt><dd>4 streams, 120 messages, about 5 MiB</dd>`,
		`Trimmed</dt><dd>33 messages trimmed, 6 streams evicted</dd>`,
		`Summaries</dt><dd>8 committed, 2 rejected</dd>`,
		`Image cache</dt><dd>12 entries, about 3 KiB; 40 hits, 7 misses, 3 evictions</dd>`,
		`Daemon</dt><dd>version v9.9.9, up 3h</dd>`,
		`Daemon epoch</dt><dd>deadbeef</dd>`,
		`Daemon restarts seen</dt><dd>2</dd>`,
		`Failed daemon calls</dt><dd>5</dd>`,
		`Pauses</dt><dd>3, 2m0s in total</dd>`,
		`Updates released one by one after a pause</dt><dd>11</dd>`,
		`Write outbox</dt><dd>1 waiting (256 B); 20 queued, 15 flushed, 3 dropped, 1 lost</dd>`,
		`Old messages not answered</dt><dd>9</dd>`,
	} {
		requireContains(t, history, want)
	}

	// The gate has closed before but is open now: not paused, and no "paused since".
	requireAbsent(t, history, "paused since")
	requireTile(t, body, "History", "", "ok", "ok")

	for _, want := range []string{
		`<code>historyd.unavailable</code></th><td>2026-01-02 03:00:00 UTC</td><td>yes</td><td>resolving</td>`,
		`Raised</dt><dd>1</dd>`, `Resolved</dt><dd>2</dd>`, `Events</dt><dd>3</dd>`, `Messages sent</dt><dd>4</dd>`,
		`Failed sends</dt><dd>5</dd>`, `Reached no administrator</dt><dd>6</dd>`,
	} {
		requireContains(t, alerts, want)
	}
}
