package stats

import (
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

func toolOK(name string, d time.Duration) statistics.ToolCallObservation {
	return statistics.ToolCallObservation{Name: name, Executed: true, Status: "ok", Duration: d}
}

func toolErr(name, code, class string) statistics.ToolCallObservation {
	return statistics.ToolCallObservation{
		Name: name, Executed: true, Status: "error", ErrorCode: code, ErrorClass: class, Duration: 30 * time.Millisecond,
	}
}

func toolRejected(name string, r statistics.ToolRejection) statistics.ToolCallObservation {
	return statistics.ToolCallObservation{
		Name: name, Rejection: r, Status: "error", ErrorCode: "tool_unavailable", ErrorClass: "unavailable",
	}
}

// toolCollector records a small, hand-countable tool history:
//
//	catalog: search, fetch, idle, never
//	turn 1  chat -100 m1 explicit  advertised search, fetch, idle: search ok, search error(bad_args), search ok
//	turn 2  chat -100 m1 explicit  advertised search, fetch, idle: fetch ok (900 ms)
//	turn 3  chat -200 m2 proactive advertised search: search rejected (unavailable), call to ghost (not registered)
//	turn 4  chat -100 m1 explicit  advertised legacy (not in the catalog), no calls
//
// search: advertised 3, attempts 4 = 2 succeeded + 1 failed + 1 rejected.
// fetch: advertised 2, attempts 1 succeeded. idle: advertised 2, never called.
// never: never advertised. legacy: advertised once, not registered any more.
func toolCollector(t *testing.T) *statistics.Collector {
	t.Helper()

	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }, RubricVersion: 3})
	c.SetToolCatalog([]string{"search", "fetch", "idle", "never"})

	turn := func(chat int64, model string, mode statistics.ToolMode, advertised []string, calls ...statistics.ToolCallObservation) {
		c.RecordToolTurn(statistics.ToolTurnObservation{
			Epoch: c.ToolEpoch(), ChatID: chat, Mode: mode, GenerationModel: model, Advertised: advertised, Calls: calls,
		})
	}

	turn(-100, "m1", statistics.ToolModeExplicit, []string{"search", "fetch", "idle"},
		toolOK("search", 80*time.Millisecond), toolErr("search", "bad_args", "invalid_arguments"), toolOK("search", 120*time.Millisecond))
	turn(-100, "m1", statistics.ToolModeExplicit, []string{"search", "fetch", "idle"}, toolOK("fetch", 900*time.Millisecond))
	turn(-200, "m2", statistics.ToolModeProactive, []string{"search"},
		toolRejected("search", statistics.ToolRejectedUnavailable), toolRejected("ghost", statistics.ToolRejectedNotRegistered))
	turn(-100, "m1", statistics.ToolModeExplicit, []string{"legacy"})

	// A private chat (its ID is the user's): it must never be printed.
	turn(555, "m1", statistics.ToolModeExplicit, []string{"fetch"}, toolOK("fetch", 50*time.Millisecond))

	return c
}

func toolSnap(t *testing.T) statistics.ToolSnapshot {
	t.Helper()

	return toolCollector(t).ToolSnapshot(statistics.GlobalScope())
}

func emptyToolSnap() statistics.ToolSnapshot {
	c := statistics.NewCollector(statistics.Config{Now: func() time.Time { return fixtureNow }})

	return c.ToolSnapshot(statistics.GlobalScope())
}
