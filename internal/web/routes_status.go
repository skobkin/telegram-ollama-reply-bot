package web

import "net/http"

func (s *Server) registerStatusRoutes() {
	s.handle("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/status", http.StatusSeeOther)
	})

	s.handle("GET /status", func(w http.ResponseWriter, r *http.Request) {
		// REBASE(#231): the history and alerts blocks, and the `paused`
		// health state, plug into the status view here.
		s.page(w, r, "status", s.buildStatusView(r.Context()))
	})
}
