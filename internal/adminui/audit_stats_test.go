package adminui

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/audit"
)

func TestStatisticsResetsAreAuditedPerDatasetWithSourceTelegram(t *testing.T) {
	spy := &auditSpy{}
	c, _ := newTestController(t, WithAuditRecorder(spy, nil))
	session, _ := openStats(t, c)

	// Opening the confirmation and declining it record nothing.
	tap(t, c, session, VerbStatsResetI)
	tap(t, c, session, VerbConfirmNo)
	if events, _ := spy.recorded(); len(events) != 0 {
		t.Fatalf("a declined reset recorded events: %+v", events)
	}

	for i, step := range []struct{ verb, dataset string }{
		{VerbStatsResetI, "interaction"},
		{VerbStatsResetG, "general"},
	} {
		tap(t, c, session, step.verb)
		tap(t, c, session, VerbConfirmYes)

		events, sources := spy.recorded()
		if len(events) != i+1 {
			t.Fatalf("after %s: %d events, want %d: %+v", step.dataset, len(events), i+1, events)
		}

		got := events[i]
		if got.Action != audit.ActionStatsReset || got.Target != step.dataset || got.Scope != audit.ScopeGlobal ||
			got.ChatID != 0 || got.ActorID != testAdminID || got.OldValue != "" || got.NewValue != "" {
			t.Errorf("%s event = %+v", step.dataset, got)
		}
		if sources[i] != audit.SourceTelegram {
			t.Errorf("%s source = %q, want telegram", step.dataset, sources[i])
		}
	}

	toolSession, _ := openToolStats(t, c)
	tap(t, c, toolSession, VerbStatsResetT)
	tap(t, c, toolSession, VerbConfirmYes)

	events, sources := spy.recorded()
	if len(events) != 3 || events[2].Target != "tools" || events[2].Action != audit.ActionStatsReset || sources[2] != audit.SourceTelegram {
		t.Fatalf("tool reset events = %+v, sources %v", events, sources)
	}
}

func TestAStatisticsResetSurvivesARecorderFailure(t *testing.T) {
	var logs strings.Builder
	spy := &auditSpy{err: errors.New("audit store unavailable: secret-value-8")}
	c, _ := newTestController(t, WithAuditRecorder(spy, slog.New(slog.NewTextHandler(&logs, nil))))
	c.stats.GroupRequest()
	session, _ := openStats(t, c)

	tap(t, c, session, VerbStatsResetG)
	tap(t, c, session, VerbConfirmYes)

	if c.stats.GeneralSnapshot().GroupRequests != 0 {
		t.Fatal("the reset was undone by the audit failure")
	}

	logged := logs.String()
	if !strings.Contains(logged, "level=ERROR") || !strings.Contains(logged, "action=stats.reset") {
		t.Fatalf("expected an error log naming the action, got %q", logged)
	}
	for _, leaked := range []string{"secret-value-8", "general"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the audit failure log leaks %q: %q", leaked, logged)
		}
	}
}
