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
	History        []statusRow
	// HasAlerts is false when the provider gave no alerts block.
	HasAlerts  bool
	Alerts     []statusRow
	OpenAlerts []statusAlert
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
		view.History = statusHistoryRows(*live.History)
	}
	if live.Alerts != nil {
		view.HasAlerts = true
		view.Alerts, view.OpenAlerts = statusAlertsView(*live.Alerts)
	}

	return view
}

func statusHistoryRows(h statistics.HistoryStatus) []statusRow {
	rows := []statusRow{
		{Label: "Backend", Value: h.Backend},
		{Label: "Availability", Value: withSince(h.Availability.State, h.Availability.Since)},
	}

	switch {
	case h.Conversations != nil:
		c := h.Conversations
		rows = append(rows,
			statusRow{Label: "Conversations", Value: fmt.Sprintf("%d streams, %d messages, about %s",
				c.Streams, c.Messages, adminconfig.FormatBytes(c.ApproxBytes))},
			statusRow{Label: "Trimmed", Value: fmt.Sprintf("%d messages trimmed, %d streams evicted",
				c.TrimmedMessages, c.StreamEvictions)},
			statusRow{Label: "Summaries", Value: fmt.Sprintf("%d committed, %d rejected",
				c.SummaryCommits, c.SummaryRejections)},
		)
	case h.ConversationsError != "":
		rows = append(rows, statusRow{Label: "Conversations", Value: "not read: " + h.ConversationsError})
	}

	switch {
	case h.ImageCache != nil:
		i := h.ImageCache
		rows = append(rows, statusRow{Label: "Image cache", Value: fmt.Sprintf(
			"%d entries, about %s; %d hits, %d misses, %d evictions",
			i.Entries, adminconfig.FormatBytes(i.ApproxBytes), i.Hits, i.Misses, i.Evictions)})
	case h.ImageCacheError != "":
		rows = append(rows, statusRow{Label: "Image cache", Value: "not read: " + h.ImageCacheError})
	}

	if d := h.Daemon; d != nil {
		daemon := "not read: " + d.Error
		if d.Error == "" {
			daemon = fmt.Sprintf("version %s, up %s", orUnknown(d.BuildVersion), orUnknown(d.Uptime))
		}
		rows = append(rows,
			statusRow{Label: "Daemon", Value: daemon},
			statusRow{Label: "Daemon epoch", Value: orUnknown(d.Epoch)},
			statusRow{Label: "Daemon restarts seen", Value: fmt.Sprintf("%d", d.EpochChanges)},
			statusRow{Label: "Failed daemon calls", Value: fmt.Sprintf("%d", d.ObservedFailures)},
		)
	}

	if g := h.Gate; g != nil {
		pauses := fmt.Sprintf("%d, %s in total", g.Closures, g.ClosedTotal)
		if !g.ClosedSince.IsZero() {
			pauses += "; paused since " + g.ClosedSince.UTC().Format(statusTimeFormat)
		}
		rows = append(rows,
			statusRow{Label: "Pauses", Value: pauses},
			statusRow{Label: "Updates released one by one after a pause", Value: fmt.Sprintf("%d", g.CatchUpUpdates)},
		)
	}

	if o := h.Outbox; o != nil {
		rows = append(rows, statusRow{Label: "Write outbox", Value: fmt.Sprintf(
			"%d waiting (%s); %d queued, %d flushed, %d dropped, %d lost",
			o.Depth, adminconfig.FormatBytes(o.Bytes), o.Queued, o.Flushed, o.Dropped, o.Lost)})
	}

	return append(rows, statusRow{Label: "Old messages not answered", Value: fmt.Sprintf("%d", h.OldMessagesSkipped)})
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
			Since:    alert.Since.UTC().Format(statusTimeFormat),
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

func withSince(value string, since time.Time) string {
	if since.IsZero() {
		return value
	}

	return value + " since " + since.UTC().Format(statusTimeFormat)
}

func orUnknown(value string) string {
	if value == "" {
		return "unknown"
	}

	return value
}
