package web

import "fmt"

// Pill states of a status tile; they name the .pill--<state> modifiers.
const (
	pillOK    = "ok"
	pillWarn  = "warn"
	pillError = "error"
	pillOff   = "off"
)

// statusTile is one cell of the summary strip: a label, a big value and/or a
// state pill, and a muted line. Href, when set, makes the tile a link to its
// detail card or settings page.
type statusTile struct {
	Label string
	Value string
	// PillText and PillState (one of the pill* constants) are empty when the
	// tile has no state.
	PillText  string
	PillState string
	Sub       string
	// Title is the tooltip.
	Title string
	Href  string
}

// buildTiles builds the summary strip from the view's data. A tile is
// present only when its data exists: history and alerts need the live block,
// warnings, access and web search need the settings.
func (v statusView) buildTiles() []statusTile {
	tiles := []statusTile{{
		Label: "Version", Value: v.Version, Sub: v.AppName,
		Title: v.AppName + " " + v.Version,
	}}

	if v.Uptime != "" {
		tiles = append(tiles, statusTile{Label: "Uptime", Value: v.Uptime})
	}

	if v.HasSettings {
		tiles = append(tiles, v.warningsTile())
	}

	if v.Live != nil {
		if v.Live.HasHistory {
			tiles = append(tiles, v.Live.historyTile())
		}

		if v.Live.HasAlerts {
			tiles = append(tiles, v.Live.alertsTile())
		}
	}

	if v.HasSettings {
		tiles = append(tiles,
			statusTile{Label: "Access", Value: v.AccessPolicy, Sub: v.AllowlistCount, Href: "/access"},
			v.searchTile())
	}

	return tiles
}

func (v statusView) warningsTile() statusTile {
	tile := statusTile{Label: "Warnings", PillText: "none", PillState: pillOK}

	switch n := v.WarningCount(); n {
	case 0:
	case 1:
		tile.PillText, tile.PillState, tile.Href = "1 warning", pillWarn, "#status-warnings"
	default:
		tile.PillText, tile.PillState, tile.Href = fmt.Sprintf("%d warnings", n), pillWarn, "#status-warnings"
	}

	return tile
}

func (v statusView) searchTile() statusTile {
	tile := statusTile{Label: "Web search", Href: "/global/settings#" + fieldAnchor("search_providers")}

	switch {
	case v.Search.NoProvider:
		tile.PillText, tile.PillState, tile.Sub, tile.Href = "no provider", pillOff, "none configured", "#status-search"
	case v.Search.IsEnabled:
		selected, usable, working := v.Search.selected()
		tile.PillText, tile.PillState = "On", pillOK
		tile.Sub = fmt.Sprintf("%d selected, %d available", selected, usable)

		// Enabled but nothing selected can run: searches would find no provider.
		if working == 0 {
			tile.PillState = pillWarn
		}
	default:
		tile.PillText, tile.PillState = "Off", pillOff
	}

	return tile
}

// historyTile shows the history availability. A closed update gate (the bot
// is paused) is the important signal, so it wins over the backend state as
// the pill text; when the history is also not available the pill is an error
// and the state joins the muted line.
func (l *statusLive) historyTile() statusTile {
	tile := statusTile{Label: "History", Sub: l.HistoryBackend, Href: "#status-history"}

	switch {
	case l.HistoryPaused && l.HistoryState == "available":
		tile.PillText, tile.PillState = "paused", pillWarn
	case l.HistoryPaused:
		tile.PillText, tile.PillState = "paused", pillError
		tile.Sub += " · " + orUnknown(l.HistoryState)
	case l.HistoryState == "available":
		tile.PillText, tile.PillState = "ok", pillOK
	case l.HistoryState == "unavailable" || l.HistoryState == "incompatible":
		tile.PillText, tile.PillState = l.HistoryState, pillError
	default:
		tile.PillText, tile.PillState = orUnknown(l.HistoryState), pillOff
	}

	return tile
}

// alertsTile counts the open admin alerts: an error while any of them is not
// yet resolving, a warning when all are on their way out.
func (l *statusLive) alertsTile() statusTile {
	tile := statusTile{
		Label: "Alerts", PillText: fmt.Sprintf("%d open", len(l.OpenAlerts)), PillState: pillOK, Href: "#status-alerts",
	}

	for _, alert := range l.OpenAlerts {
		if alert.State != "resolving" {
			tile.PillState = pillError

			return tile
		}

		tile.PillState = pillWarn
	}

	return tile
}
