package web

import (
	"net/http"

	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/web/stats"
)

// registerLLMStatsRoutes adds the LLM request statistics view: the
// persistent llm_requests dataset, with its own export and reset (the reset
// is registered with the others in routes_stats.go).
func (s *Server) registerLLMStatsRoutes() {
	s.handle("GET "+statsPath+"/llm", s.llmView)
	s.handle("GET "+statsPath+"/export/llm.json", s.exportLLM)
}

// llmView is the LLM request page under one snapshot of the selection.
func (s *Server) llmView(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	q := stats.ParseLLMQuery(r.URL.Query())

	p := stats.LLM(s.deps.Stats.LLMSnapshot(q.Filter()), q)
	p.Tabs = stats.TabsFor(p.Key, stats.Query{})
	p.Links = []stats.Link{
		{Label: "Download this selection (JSON)", Href: statsPath + "/export/llm.json" + q.Suffix()},
		{Label: "Reset LLM request statistics…", Href: statsPath + "/reset/llm"},
	}

	s.page(w, r, "stats_view", p)
}

// exportLLM downloads the versioned JSON export of the selection.
func (s *Server) exportLLM(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	q := stats.ParseLLMQuery(r.URL.Query())

	payload, err := statistics.LLMJSON(s.deps.Stats.LLMSnapshot(q.Filter()), q.Filter())
	if err != nil {
		s.logger.Error("statistics export failed", "dataset", "llm", "error", err)
		s.errorPage(w, r, http.StatusInternalServerError, "Export failed", "The export could not be produced.")

		return
	}

	s.download(w, "llm-stats-"+s.now().UTC().Format(exportStampLayout)+".json", payload)
}
