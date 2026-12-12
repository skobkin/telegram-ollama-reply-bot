package web

import (
	"net/http"

	"telegram-ollama-reply-bot/internal/audit"
)

// recordAudit reports an administrative action the web layer performs itself,
// as made by the signed-in administrator. It is best-effort: a recorder
// failure is logged (action and reason only) and never fails the request. The
// interface comes from the request context, which the authenticated wrapper
// marks as the web UI.
func (s *Server) recordAudit(r *http.Request, event audit.Event) {
	audit.RecordBestEffort(r.Context(), s.deps.Audit, s.logger, adminID(r), event)
}
