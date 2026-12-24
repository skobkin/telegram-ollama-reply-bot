package web

import (
	"context"
	"net/http"

	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/web/stats"
)

// statsPath is the prefix of every statistics view.
const statsPath = "/statistics"

func (s *Server) registerStatsRoutes() {
	s.handle("GET "+statsPath, s.statsOverview)
	s.handle("GET "+statsPath+"/participation", s.interactionView(statsPath+"/participation",
		func(snap statistics.InteractionSnapshot, q stats.Query, _ *http.Request) (stats.Page, map[string]string) {
			return stats.Participation(snap, q), nil
		}))
	s.handle("GET "+statsPath+"/scores", s.interactionView(statsPath+"/scores",
		func(snap statistics.InteractionSnapshot, q stats.Query, _ *http.Request) (stats.Page, map[string]string) {
			return stats.Scores(snap, q, stats.ThresholdsFrom(s.profileLookup())), nil
		}))
	s.handle("GET "+statsPath+"/latency", s.interactionView(statsPath+"/latency",
		func(snap statistics.InteractionSnapshot, q stats.Query, _ *http.Request) (stats.Page, map[string]string) {
			return stats.Latency(snap, q), nil
		}))
	s.handle("GET "+statsPath+"/compare", s.interactionView(statsPath+"/compare",
		func(snap statistics.InteractionSnapshot, q stats.Query, r *http.Request) (stats.Page, map[string]string) {
			by := stats.CompareQuery(r.URL.Query())

			return stats.Compare(snap, q, by), stats.CompareHidden(by)
		}))

	s.registerToolStatsRoutes()
	s.registerLLMStatsRoutes()

	s.handle("GET "+statsPath+"/export/interaction.json", s.exportInteraction)
	s.handle("GET "+statsPath+"/export/general.json", s.exportGeneral)

	s.handle("GET "+statsPath+"/reset/{dataset}", s.resetConfirm)
	s.handle("POST "+statsPath+"/reset/{dataset}", s.resetApply)
}

// statsUnavailable is the answer when the process has no statistics
// collector (a deployment without one, or a test).
func (s *Server) statsUnavailable(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusServiceUnavailable, "Statistics unavailable", "This bot is running without a statistics collector.")
}

// statsOverview is the general counters page; it has no scope bar, because
// the general dataset is not chat-keyed.
func (s *Server) statsOverview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	p := stats.Overview(s.deps.Stats.GeneralSnapshot(), s.now())
	p.Tabs = stats.TabsFor(p.Key, stats.Query{})
	p.Links = []stats.Link{
		{Label: "Download general statistics (JSON)", Href: statsPath + "/export/general.json"},
		{Label: "Reset general statistics…", Href: statsPath + "/reset/general"},
		{Label: "Reset interaction statistics…", Href: statsPath + "/reset/interaction"},
		{Label: "Reset tool statistics…", Href: statsPath + "/reset/tools"},
		{Label: "Reset LLM request statistics…", Href: statsPath + "/reset/llm"},
	}

	s.page(w, r, "stats_view", p)
}

// interactionBuild turns a snapshot of the selection into a page; the second
// result is the page's own form parameters, kept by the scope bar.
type interactionBuild func(snap statistics.InteractionSnapshot, q stats.Query, r *http.Request) (stats.Page, map[string]string)

// interactionView serves one of the views over the interaction dataset: it
// takes ONE snapshot under the selection in the query string (chat, profile,
// decision model), so the page and its numbers are one consistent copy.
func (s *Server) interactionView(path string, build interactionBuild) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Stats == nil {
			s.statsUnavailable(w, r)

			return
		}

		q := stats.ParseQuery(r.URL.Query())
		snap := s.deps.Stats.InteractionSnapshot(q.Scope(), q.Filters())

		// The scope bar's choices come from the whole dataset, not from the
		// selection (a filtered view would offer nothing to switch to).
		global := snap
		if q.Narrowed() {
			global = s.deps.Stats.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{})
		}

		p, hidden := build(snap, q, r)
		p.Tabs = stats.TabsFor(p.Key, q)
		p.Scope = stats.NewScopeBar(global, snap, q, path, hidden)
		p.Links = []stats.Link{
			{Label: "Download this selection (JSON)", Href: statsPath + "/export/interaction.json" + q.Suffix()},
			{Label: "Reset interaction statistics…", Href: statsPath + "/reset/interaction"},
		}

		s.page(w, r, "stats_view", p)
	}
}

const exportStampLayout = "20060102-150405"

// exportInteraction downloads the versioned JSON export of the selection,
// from the same exporter the Telegram menu uses.
func (s *Server) exportInteraction(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	q := stats.ParseQuery(r.URL.Query())

	payload, err := statistics.InteractionJSON(s.deps.Stats.InteractionSnapshot(q.Scope(), q.Filters()), q.Scope(), q.Filters())
	if err != nil {
		s.logger.Error("statistics export failed", "dataset", "interaction", "error", err)
		s.errorPage(w, r, http.StatusInternalServerError, "Export failed", "The export could not be produced.")

		return
	}

	s.download(w, "interaction-stats-"+s.now().UTC().Format(exportStampLayout)+".json", payload)
}

// exportGeneral downloads the general counters in the legacy JSON format.
func (s *Server) exportGeneral(w http.ResponseWriter, r *http.Request) {
	if s.deps.Stats == nil {
		s.statsUnavailable(w, r)

		return
	}

	s.download(w, "general-stats-"+s.now().UTC().Format(exportStampLayout)+".json",
		[]byte(statistics.GeneralJSON(s.deps.Stats.GeneralSnapshot())))
}

func (s *Server) download(w http.ResponseWriter, filename string, payload []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	_, _ = w.Write(payload) //nolint:gosec // G705: aggregate JSON from the statistics exporters, served as application/json attachment, never HTML
}

// resetDataset describes one resettable dataset: what the confirmation page
// says, and how the reset is applied. The texts follow the Telegram menu.
type resetDataset struct {
	title       string
	description string
	done        string
	// apply resets the dataset and returns its reset generation; persisted
	// is false for a dataset without persistence (nothing to acknowledge).
	apply   func(c *statistics.Collector) (generation uint64, persisted bool)
	dataset string
}

var resetDatasets = map[string]resetDataset{
	"interaction": {
		title: "Reset interaction statistics?",
		description: "The reset is GLOBAL: every chat's interaction observations (submissions, decisions, executions) are cleared, " +
			"regardless of the profile, model or chat selected on the pages. In-flight operations keep running; only their statistics land in the fresh period. " +
			"The saved copy in the database is replaced as well. This cannot be undone.",
		done:    "Interaction statistics reset — the observation period restarted.",
		dataset: statistics.InteractionDatasetName,
		apply:   func(c *statistics.Collector) (uint64, bool) { return c.ResetInteraction(), true },
	},
	"tools": {
		title: "Reset tool statistics?",
		description: "The reset is GLOBAL: advertisement, call, error, recovery and latency counters of every tool and chat restart " +
			"(registered tools stay listed with zero counters). Turns that are in flight keep running; only completed turns after the reset are counted. " +
			"General and interaction statistics are not touched. The saved copy in the database is replaced as well. This cannot be undone.",
		done:    "Tool statistics reset — the observation period restarted.",
		dataset: statistics.ToolDatasetName,
		apply:   func(c *statistics.Collector) (uint64, bool) { return c.ResetToolUsage(), true },
	},
	"llm": {
		title: "Reset LLM request statistics?",
		description: "The reset is GLOBAL: the request, outcome, latency and token counters of every kind, origin and model restart, " +
			"regardless of the kind and origin selected on the page. Requests that are in flight keep running; only those that finish after the reset are counted. " +
			"General, interaction and tool statistics are not touched. The saved copy in the database is replaced as well. This cannot be undone.",
		done:    "LLM request statistics reset — the observation period restarted.",
		dataset: statistics.LLMDatasetName,
		apply:   func(c *statistics.Collector) (uint64, bool) { return c.ResetLLM(), true },
	},
	"general": {
		title: "Reset general statistics?",
		description: "The reset is GLOBAL: request counters, token totals and costs restart. Process uptime is not reset. " +
			"General statistics are not saved to the database. This cannot be undone.",
		done: "General statistics reset — process uptime kept.",
		apply: func(c *statistics.Collector) (uint64, bool) {
			c.ResetGeneral()

			return 0, false
		},
	},
}

func (s *Server) resetConfirm(w http.ResponseWriter, r *http.Request) {
	ds, ok := resetDatasets[r.PathValue("dataset")]
	if !ok || s.deps.Stats == nil {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such statistics dataset.")

		return
	}

	s.page(w, r, "confirm", confirmData{
		Heading: ds.title,
		Lines:   []string{ds.description},
		Action:  statsPath + "/reset/" + r.PathValue("dataset"),
		Button:  "Reset",
		Danger:  true,
		Cancel:  statsPath,
	})
}

// resetApply performs a confirmed reset and reports whether the reset is
// durable, the way the Telegram menu does: through the persistence hook that
// acknowledges the reset generation.
func (s *Server) resetApply(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("dataset")

	ds, ok := resetDatasets[name]
	if !ok || s.deps.Stats == nil {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such statistics dataset.")

		return
	}

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		http.Redirect(w, r, statsPath+"/reset/"+name, http.StatusSeeOther)

		return
	}

	generation, persisted := ds.apply(s.deps.Stats)
	s.recordAudit(r, audit.Event{Action: audit.ActionStatsReset, Scope: audit.ScopeGlobal, Target: name})
	f := Flash{Kind: "ok", Text: ds.done}

	if persisted {
		f = s.resetFlash(r.Context(), ds, generation)
	}

	s.logger.Info("statistics reset", "dataset", name, "outcome", f.Kind)
	s.flash(r, f)
	http.Redirect(w, r, statsPath, http.StatusSeeOther)
}

// resetFlash completes the reset notice with the durability outcome. A
// temporary write failure promises a retry; disabled persistence promises
// none.
func (s *Server) resetFlash(ctx context.Context, ds resetDataset, generation uint64) Flash {
	if s.deps.StatsPersistence == nil {
		return Flash{Kind: "ok", Text: ds.done}
	}

	out := s.deps.StatsPersistence.EnsureDurable(ctx, ds.dataset, generation)

	switch {
	case out.Durable:
		return Flash{Kind: "ok", Text: ds.done + " Reset saved."}
	case out.State.Disabled():
		return Flash{Kind: "warn", Text: ds.done + " Applied in memory only: persistence for this dataset is disabled (" +
			persistenceReason(out.State) + "). The reset will not be saved. Previously stored data remains unchanged."}
	default:
		return Flash{Kind: "warn", Text: ds.done + " Applied, but saving it failed; it will be retried. If the bot stops abruptly " +
			"before it is saved, the previous statistics come back."}
	}
}

func persistenceReason(state statistics.PersistState) string {
	switch state {
	case statistics.PersistDisabledNewerFormat:
		return "the stored data uses a newer format"
	case statistics.PersistDisabledQuarantineFailed:
		return "the stored data was unreadable and could not be set aside"
	case statistics.PersistEnabled, statistics.PersistWriteFailing, statistics.PersistNotConfigured:
		return string(state)
	default:
		return string(state)
	}
}

// profileLookup is the catalog's Lookup for the statistics markers; nil
// (built-ins only) without a catalog.
func (s *Server) profileLookup() stats.ProfileLookup {
	if s.deps.Profiles == nil {
		return nil
	}

	return s.deps.Profiles.Lookup
}
