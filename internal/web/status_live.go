package web

import (
	"context"
	"fmt"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/statistics"
)

// statusTimeFormat is how the live block shows an instant.
const statusTimeFormat = "2006-01-02 15:04:05 UTC"

// statusLive is the live history and alerts block of the status page, the
// same figures as the history and alerts blocks of /stats. It is computed per
// request and holds counters, states and error kinds only.
type statusLive struct {
	// HasHistory is false when the provider gave no history block.
	HasHistory bool
	// HistoryBackend and HistoryState (available, unavailable, incompatible)
	// are the structured state behind the summary tile; HistoryPaused is set
	// while the update gate is closed.
	HistoryBackend string
	HistoryState   string
	HistoryPaused  bool
	History        []statusGroup
	// HasAlerts is false when the provider gave no alerts block.
	HasAlerts  bool
	Alerts     []statusRow
	OpenAlerts []statusAlert
}

// statusGroup is a titled group of facts about one part of the history storage.
type statusGroup struct {
	Title string
	Rows  []statusRow
}

// statusAlert is one open admin alert.
type statusAlert struct {
	Key      string
	Since    string
	Notified string
	State    string
}

// buildStatusLive asks the live status provider for the current block; nil
// when no provider is wired in.
func (s *Server) buildStatusLive(ctx context.Context) *statusLive {
	if s.deps.LiveStatus == nil {
		return nil
	}

	live := s.deps.LiveStatus(ctx)
	view := &statusLive{}
	if live.History != nil {
		view.HasHistory = true
		view.HistoryBackend = live.History.Backend
		view.HistoryState = live.History.Availability.State
		view.HistoryPaused = live.History.Gate != nil && !live.History.Gate.ClosedSince.IsZero()
		view.History = statusHistoryGroups(*live.History)
	}
	if live.Alerts != nil {
		view.HasAlerts = true
		view.Alerts, view.OpenAlerts = statusAlertsView(*live.Alerts)
	}

	return view
}

// statusHistoryGroups lists the history figures one per row, grouped by the
// part they belong to; a part the backend does not have is left out.
func statusHistoryGroups(h statistics.HistoryStatus) []statusGroup {
	storage := []statusRow{
		{Label: "Backend", Value: h.Backend},
		{Label: "Availability", Value: h.Availability.State},
	}
	if !h.Availability.Since.IsZero() {
		storage = append(storage, statusRow{Label: "Since", Value: formatStatusTime(h.Availability.Since)})
	}

	groups := []statusGroup{{Title: "Storage", Rows: storage}}
	add := func(title string, rows []statusRow) {
		if len(rows) > 0 {
			groups = append(groups, statusGroup{Title: title, Rows: rows})
		}
	}

	add("Conversations", statusConversationRows(h.Conversations, h.ConversationsError))
	add("Image cache", statusImageCacheRows(h.ImageCache, h.ImageCacheError))
	add("Daemon", statusDaemonRows(h.Daemon))
	add("Incoming updates", append(statusGateRows(h.Gate), countRow("Old messages not answered", h.OldMessagesSkipped)))
	add("Write outbox", statusOutboxRows(h.Outbox))

	return groups
}

func statusConversationRows(c *statistics.ConversationTotals, readError string) []statusRow {
	if c == nil {
		return notReadRows(readError)
	}

	return []statusRow{
		countRow("Streams", c.Streams),
		countRow("Messages", c.Messages),
		{Label: "Size", Value: "about " + adminconfig.FormatBytes(c.ApproxBytes)},
		countRow("Messages trimmed", c.TrimmedMessages),
		countRow("Streams evicted", c.StreamEvictions),
		countRow("Summaries committed", c.SummaryCommits),
		countRow("Summaries rejected", c.SummaryRejections),
	}
}

func statusImageCacheRows(i *statistics.ImageCacheTotals, readError string) []statusRow {
	if i == nil {
		return notReadRows(readError)
	}

	return []statusRow{
		countRow("Entries", i.Entries),
		{Label: "Size", Value: "about " + adminconfig.FormatBytes(i.ApproxBytes)},
		countRow("Hits", i.Hits),
		countRow("Misses", i.Misses),
		countRow("Evictions", i.Evictions),
	}
}

func statusDaemonRows(d *statistics.DaemonStatus) []statusRow {
	if d == nil {
		return nil
	}

	rows := notReadRows(d.Error)
	if d.Error == "" {
		rows = []statusRow{
			{Label: "Version", Value: orUnknown(d.BuildVersion)},
			{Label: "Uptime", Value: orUnknown(d.Uptime)},
		}
	}

	return append(rows,
		statusRow{Label: "Epoch", Value: orUnknown(d.Epoch)},
		countRow("Restarts seen", d.EpochChanges),
		countRow("Failed calls", d.ObservedFailures),
	)
}

func statusGateRows(g *statistics.GateTotals) []statusRow {
	if g == nil {
		return nil
	}

	var rows []statusRow
	if !g.ClosedSince.IsZero() {
		rows = append(rows, statusRow{Label: "Paused since", Value: formatStatusTime(g.ClosedSince)})
	}

	return append(rows,
		countRow("Pauses", g.Closures),
		statusRow{Label: "Paused in total", Value: orUnknown(g.ClosedTotal)},
		countRow("Released one by one after a pause", g.CatchUpUpdates),
	)
}

func statusOutboxRows(o *statistics.OutboxTotals) []statusRow {
	if o == nil {
		return nil
	}

	return []statusRow{
		{Label: "Waiting", Value: fmt.Sprintf("%d (%s)", o.Depth, adminconfig.FormatBytes(o.Bytes))},
		countRow("Queued", o.Queued),
		countRow("Flushed", o.Flushed),
		countRow("Dropped", o.Dropped),
		countRow("Lost", o.Lost),
	}
}

// notReadRows says why a part could not be read; readError is an error kind,
// empty when the backend does not have the part at all.
func notReadRows(readError string) []statusRow {
	if readError == "" {
		return nil
	}

	return []statusRow{{Label: "State", Value: "not read: " + readError}}
}

func countRow[T int | int64 | uint64](label string, n T) statusRow {
	return statusRow{Label: label, Value: fmt.Sprintf("%d", n)}
}

func statusAlertsView(a statistics.AlertsStatus) ([]statusRow, []statusAlert) {
	rows := []statusRow{
		{Label: "Raised", Value: fmt.Sprintf("%d", a.Raised)},
		{Label: "Resolved", Value: fmt.Sprintf("%d", a.Resolved)},
		{Label: "Events", Value: fmt.Sprintf("%d", a.Events)},
		{Label: "Messages sent", Value: fmt.Sprintf("%d", a.Sent)},
		{Label: "Failed sends", Value: fmt.Sprintf("%d", a.SendFailures)},
		{Label: "Reached no administrator", Value: fmt.Sprintf("%d", a.Undelivered)},
	}

	open := make([]statusAlert, 0, len(a.Open))
	for _, alert := range a.Open {
		view := statusAlert{
			Key:      alert.Key,
			Since:    formatStatusTime(alert.Since),
			Notified: "no",
			State:    "open",
		}
		if alert.Notified {
			view.Notified = "yes"
		}
		if alert.Resolving {
			view.State = "resolving"
		}
		open = append(open, view)
	}

	return rows, open
}

func formatStatusTime(t time.Time) string {
	return t.UTC().Format(statusTimeFormat)
}

func orUnknown(value string) string {
	if value == "" {
		return "unknown"
	}

	return value
}
