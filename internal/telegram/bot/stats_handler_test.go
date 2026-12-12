package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/statistics"
)

type statsTestCtxKey struct{}

// newStatsTestBot builds the fused harness with a fixed-clock collector, so
// the general snapshot (its uptime included) is reproducible.
func newStatsTestBot(t *testing.T) (*adminChainBot, *statistics.Collector) {
	t.Helper()

	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	stats := statistics.NewCollector(statistics.Config{Now: func() time.Time { return now }})
	c := newAdminChainBot(t, config.BotConfig{AdminIDs: []int64{fusedAdmin}}, &adminStoreStub{})
	c.bot.stats = stats

	return c, stats
}

// lastStatsReply returns the markdown of the last rich message sent.
func lastStatsReply(t *testing.T, c *adminChainBot) string {
	t.Helper()

	texts := c.api.richTexts()
	if len(texts) == 0 {
		t.Fatalf("/stats sent no rich message")
	}

	return texts[len(texts)-1]
}

func TestStatsCommandShowsLiveStatus(t *testing.T) {
	c, stats := newStatsTestBot(t)

	var calls int
	var gotValue any
	c.bot.SetLiveStatus(func(ctx context.Context) statistics.LiveStatus {
		calls++
		gotValue = ctx.Value(statsTestCtxKey{})

		return statistics.LiveStatus{
			History: &statistics.HistoryStatus{
				Backend:      "remote",
				Availability: statistics.AvailabilityStatus{State: "available"},
				Daemon:       &statistics.DaemonStatus{Uptime: "1m0s"},
			},
			Alerts: &statistics.AlertsStatus{},
		}
	})

	ctx := context.WithValue(context.Background(), statsTestCtxKey{}, "handler")
	if err := c.bh.BaseGroup().HandleUpdate(ctx, c.bot.api, fusedPrivate(fusedAdmin, "/stats")); err != nil {
		t.Fatalf("HandleUpdate: %v", err)
	}

	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1", calls)
	}
	if gotValue != "handler" {
		t.Fatalf("provider must get the handler's context, got value %v", gotValue)
	}

	reply := lastStatsReply(t, c)
	for _, want := range []string{`"history": {`, `"alerts": {`, `"uptime"`, `"open": []`} {
		if !strings.Contains(reply, want) {
			t.Errorf("/stats reply must contain %q:\n%s", want, reply)
		}
	}
	if !strings.HasPrefix(reply, "Current bot stats:\n```json\n") || !strings.HasSuffix(reply, "\n```") {
		t.Errorf("/stats reply must keep its frame:\n%s", reply)
	}
	general := statistics.GeneralJSON(stats.GeneralSnapshot())
	if !strings.Contains(reply, strings.TrimSuffix(general, "\n}")) {
		t.Errorf("/stats reply must keep the general keys first:\n%s", reply)
	}
}

func TestStatsCommandWithoutLiveStatus(t *testing.T) {
	c, stats := newStatsTestBot(t)

	c.deliver(t, fusedPrivate(fusedAdmin, "/stats"))

	want := "Current bot stats:\n```json\n" + statistics.GeneralJSON(stats.GeneralSnapshot()) + "\n```"
	if got := lastStatsReply(t, c); got != want {
		t.Fatalf("/stats without a provider must stay unchanged:\ngot:\n%s\nwant:\n%s", got, want)
	}
}
