package web

import (
	"net/http"

	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/web/stats"
)

// registerToolStatsRoutes adds the tool-usage statistics views to the
// statistics pages; the dataset is the persistent tool_usage one, with its own
// reset (registered with the others in routes_stats.go).
func (s *Server) registerToolStatsRoutes() {
	s.handle("GET "+statsPath+"/tools", s.toolsView)
	s.handle("GET "+statsPath+"/tools/{name}", s.toolDetailView)
	s.handle("GET "+statsPath+"/export/tools.json", s.exportTools)
}

// toolLinks are the links under the tool pages: the JSON export of the
// selection and the dataset's reset.
func toolLinks(q stats.ToolQuery) []stats.Link {
	return []stats.Link{
		{Label: "Download this selection (JSON)", Href: statsPath + "/export/tools.json" + q.ChatSuffix()},
		{Label: "Reset tool statistics…", Href: statsPath + "/reset/tools"},
	}
}

// toolsView is the table of every tool, or the model comparison, under one
// snapshot of the selected scope.
func (s *Server) toolsView(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	q := stats.ParseToolQuery(r.URL.Query())

	p := stats.Tools(s.deps.Stats.ToolSnapshot(q.Scope()), s.deps.Stats.ToolChats(), q)
	p.Tabs = stats.TabsFor(p.Key, stats.Query{})
	p.Links = toolLinks(q)

	s.page(w, r, "stats_view", p)
}

// toolDetailView is one tool's page. A tool that has neither a usage row
// nor a catalog entry is a 404; the name never appears in the error.
func (s *Server) toolDetailView(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	q := stats.ParseToolQuery(r.URL.Query())

	// Whether the tool exists is decided on the whole dataset; the selection
	// only narrows the numbers.
	global := s.deps.Stats.ToolSnapshot(statistics.GlobalScope())

	scoped := global
	if q.ChatSet {
		scoped = s.deps.Stats.ToolSnapshot(q.Scope())
	}

	p, ok := stats.ToolDetail(global, scoped, s.deps.Stats.ToolChats(), q, r.PathValue("name"))
	if !ok {
		s.errorPage(w, r, http.StatusNotFound, "Tool not found", "The statistics have no tool of that name: it was never registered or used in this period.")

		return
	}

	p.Tabs = stats.TabsFor(p.Key, stats.Query{})
	p.Links = append(p.Links, toolLinks(q)...)

	s.page(w, r, "stats_view", p)
}

// exportTools downloads the versioned JSON export of the selection, from the
// exporter the Telegram menu uses.
func (s *Server) exportTools(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	q := stats.ParseToolQuery(r.URL.Query())

	payload, err := statistics.ToolJSON(s.deps.Stats.ToolSnapshot(q.Scope()), q.Scope())
	if err != nil {
		s.logger.Error("statistics export failed", "dataset", "tools", "error", err)
		s.errorPage(w, r, http.StatusInternalServerError, "Export failed", "The export could not be produced.")

		return
	}

	s.download(w, "tool-stats-"+s.now().UTC().Format(exportStampLayout)+".json", payload)
}
