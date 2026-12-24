package web

import (
	"context"
	"strings"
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
		`Availability</dt><dd>available</dd>`,
		`Since</dt><dd>2026-01-02 03:00:00 UTC</dd>`,
	} {
		requireContains(t, historyGroup(t, history, "Storage"), want)
	}

	// One figure per row, grouped by what it is about.
	for title, rows := range map[string][]string{
		"Conversations": {
			`Streams</dt><dd>4</dd>`, `Messages</dt><dd>120</dd>`, `Size</dt><dd>about 5 MiB</dd>`,
			`Messages trimmed</dt><dd>33</dd>`, `Streams evicted</dt><dd>6</dd>`,
			`Summaries committed</dt><dd>8</dd>`, `Summaries rejected</dt><dd>2</dd>`,
		},
		"Image cache": {
			`Entries</dt><dd>12</dd>`, `Size</dt><dd>about 3 KiB</dd>`, `Hits</dt><dd>40</dd>`,
			`Misses</dt><dd>7</dd>`, `Evictions</dt><dd>3</dd>`,
		},
		"Daemon": {
			`Version</dt><dd>v9.9.9</dd>`, `Uptime</dt><dd>3h</dd>`, `Epoch</dt><dd>deadbeef</dd>`,
			`Restarts seen</dt><dd>2</dd>`, `Failed calls</dt><dd>5</dd>`,
		},
		"Incoming updates": {
			`Pauses</dt><dd>3</dd>`, `Paused in total</dt><dd>2m0s</dd>`,
			`Released one by one after a pause</dt><dd>11</dd>`, `Old messages not answered</dt><dd>9</dd>`,
		},
		"Write outbox": {
			`Waiting</dt><dd>1 (256 B)</dd>`, `Queued</dt><dd>20</dd>`, `Flushed</dt><dd>15</dd>`,
			`Dropped</dt><dd>3</dd>`, `Lost</dt><dd>1</dd>`,
		},
	} {
		requireContains(t, historyGroup(t, history, title), rows...)
	}

	// The gate has closed before but is open now: not paused, and no "paused since".
	requireAbsent(t, history, "Paused since")
	requireTile(t, body, "History", "", "ok", "ok")

	for _, want := range []string{
		`<code>historyd.unavailable</code></th><td>2026-01-02 03:00:00 UTC</td><td>yes</td><td>resolving</td>`,
		`Raised</dt><dd>1</dd>`, `Resolved</dt><dd>2</dd>`, `Events</dt><dd>3</dd>`, `Messages sent</dt><dd>4</dd>`,
		`Failed sends</dt><dd>5</dd>`, `Reached no administrator</dt><dd>6</dd>`,
	} {
		requireContains(t, alerts, want)
	}
}

// historyGroup is the HTML of one titled group of the history card.
func historyGroup(t *testing.T, history, title string) string {
	t.Helper()

	_, rest, found := strings.Cut(history, "<h3>"+title+"</h3>")
	if !found {
		t.Fatalf("no history group %q in:\n%s", title, history)
	}

	group, _, _ := strings.Cut(rest, "</dl>")

	return group
}
