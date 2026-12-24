package web

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/statistics"
)

// newAuditedStatsHarness is a statistics harness whose server reports to spy.
func newAuditedStatsHarness(t *testing.T, spy audit.Recorder, logger *slog.Logger) (*harness, *statistics.Collector) {
	t.Helper()

	auth := &fakeAuth{userID: testAdminID}
	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	c := statistics.NewCollector(statistics.Config{Now: clock.now, RubricVersion: 1})
	seedStats(c)

	srv, err := newServer(Deps{
		AdminIDs: []int64{testAdminID}, BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1"},
		Now: clock.now, Stats: c, Audit: spy, Logger: logger,
	}, Options{PublicURL: testPublicURL, Auth: auth})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	return &harness{t: t, srv: srv, auth: auth, clock: clock}, c
}

func TestStatisticsResetsAreAuditedPerDatasetWithSourceWeb(t *testing.T) {
	t.Parallel()

	spy := &auditSpy{}
	h, _ := newAuditedStatsHarness(t, spy, nil)
	session := h.signIn()

	// A confirmation page and a refused request record nothing.
	h.get("/statistics/reset/general", withCookies(session))
	if rec := h.post("/statistics/reset/general", url.Values{}, withCookies(session)); rec.Code != http.StatusForbidden {
		t.Fatalf("reset without a CSRF token = %d", rec.Code)
	}
	if rec := h.post("/statistics/reset/general", url.Values{"csrf": {h.csrfFor(session)}}, withCookies(session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("unconfirmed reset = %d", rec.Code)
	}
	if events, _ := spy.recorded(); len(events) != 0 {
		t.Fatalf("recorded events without a reset: %+v", events)
	}

	datasets := []string{"interaction", "tools", "general", "llm"}
	for i, dataset := range datasets {
		rec := h.post("/statistics/reset/"+dataset, url.Values{"csrf": {h.csrfFor(session)}, "confirm": {"1"}}, withCookies(session))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("reset %s = %d", dataset, rec.Code)
		}

		events, sources := spy.recorded()
		if len(events) != i+1 {
			t.Fatalf("after %s: %d events, want %d: %+v", dataset, len(events), i+1, events)
		}

		got := events[i]
		if got.Action != audit.ActionStatsReset || got.Target != dataset || got.Scope != audit.ScopeGlobal ||
			got.ChatID != 0 || got.ActorID != testAdminID || got.OldValue != "" || got.NewValue != "" {
			t.Errorf("%s event = %+v", dataset, got)
		}
		if sources[i] != audit.SourceWeb {
			t.Errorf("%s source = %q, want web", dataset, sources[i])
		}
	}

	// An unknown dataset is a 404 and records nothing.
	if rec := h.post("/statistics/reset/bogus", url.Values{"csrf": {h.csrfFor(session)}}, withCookies(session)); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown dataset = %d", rec.Code)
	}
	if events, _ := spy.recorded(); len(events) != len(datasets) {
		t.Fatalf("an unknown dataset recorded an event: %+v", events)
	}
}

func TestAStatisticsResetSurvivesARecorderFailure(t *testing.T) {
	t.Parallel()

	var logs strings.Builder
	spy := &auditSpy{err: errors.New("audit store unavailable: secret-value-5")}
	h, c := newAuditedStatsHarness(t, spy, slog.New(slog.NewTextHandler(&logs, nil)))
	session := h.signIn()

	rec := h.post("/statistics/reset/general", url.Values{"csrf": {h.csrfFor(session)}, "confirm": {"1"}}, withCookies(session))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/statistics" {
		t.Fatalf("reset = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	if c.GeneralSnapshot().GroupRequests != 0 {
		t.Fatal("the reset was undone by the audit failure")
	}

	logged := errorLines(logs.String())
	if !strings.Contains(logged, "action=stats.reset") {
		t.Fatalf("expected an error log naming the action, got %q", logged)
	}
	for _, leaked := range []string{"secret-value-5", "general"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the audit failure log leaks %q: %q", leaked, logged)
		}
	}
}

// newAuditedBackupEnv is a backup env whose server reports to spy.
func newAuditedBackupEnv(t *testing.T, spy audit.Recorder, logger *slog.Logger) *backupEnv {
	t.Helper()

	return &backupEnv{settingsEnv: newSettingsEnv(t, func(deps *Deps) {
		deps.Audit = spy
		if logger != nil {
			deps.Logger = logger
		}
	})}
}

func TestBackupExportIsAuditedWithoutValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		passphrase  string
		unencrypted bool
		detail      string
	}{
		{"encrypted", "correct horse battery", false, "encrypted: yes"},
		{"unencrypted", "", true, "encrypted: no"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			spy := &auditSpy{}
			env := newAuditedBackupEnv(t, spy, nil)
			env.seed("Klingon")

			rec := env.export(tc.passphrase, tc.unencrypted)
			if rec.Code != http.StatusOK {
				t.Fatalf("export = %d: %s", rec.Code, rec.Body.String())
			}

			events, sources := spy.recorded()
			if len(events) != 1 {
				t.Fatalf("recorded %d events, want 1: %+v", len(events), events)
			}

			got := events[0]
			if got.Action != audit.ActionBackupExport || got.Scope != audit.ScopeGlobal || got.ChatID != 0 ||
				got.Target != "configuration" || got.Detail != tc.detail || got.ActorID != testAdminID ||
				got.OldValue != "" || got.NewValue != "" || sources[0] != audit.SourceWeb {
				t.Fatalf("event = %+v, source %q", got, sources[0])
			}
		})
	}
}

func TestRefusedBackupExportRecordsNothing(t *testing.T) {
	t.Parallel()

	spy := &auditSpy{}
	env := newAuditedBackupEnv(t, spy, nil)

	// A passphrase that does not match its confirmation is refused.
	rec := env.postForm("/global/backup/export", url.Values{"passphrase": {"correct horse battery"}, "passphrase_confirm": {"other"}})
	if rec.Code == http.StatusOK {
		t.Fatalf("export = %d, want a refusal", rec.Code)
	}
	if events, _ := spy.recorded(); len(events) != 0 {
		t.Fatalf("a refused export was recorded: %+v", events)
	}
}

func TestABackupExportSurvivesARecorderFailure(t *testing.T) {
	t.Parallel()

	var logs strings.Builder
	spy := &auditSpy{err: errors.New("audit store unavailable: secret-value-6")}
	env := newAuditedBackupEnv(t, spy, slog.New(slog.NewTextHandler(&logs, nil)))
	env.seed("Klingon")

	rec := env.export("correct horse battery", false)
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("export = %d with %d bytes; an audit failure must not fail it", rec.Code, rec.Body.Len())
	}

	logged := errorLines(logs.String())
	if !strings.Contains(logged, "action=backup.export") {
		t.Fatalf("expected an error log naming the action, got %q", logged)
	}
	for _, leaked := range []string{"secret-value-6", "correct horse battery", "Klingon"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the audit failure log leaks %q: %q", leaked, logged)
		}
	}
}

func TestScheduleActionsAreAuditedWithSourceWeb(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	spy := &auditSpy{}
	env.service.SetAuditRecorder(spy)
	env.add(groupItem("rem_a", "a"))
	env.add(groupItem("rem_b", "b"))

	for _, step := range []struct{ id, action string }{
		{"rem_a", "pause"}, {"rem_a", "resume"}, {"rem_b", "remove"},
	} {
		rec := env.postForm("/schedule/"+step.id+"/"+step.action, url.Values{"confirm": {"1"}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s = %d", step.action, rec.Code)
		}
	}

	events, sources := spy.recorded()
	if len(events) != 3 {
		t.Fatalf("recorded %d events, want 3: %+v", len(events), events)
	}

	for i, want := range []struct{ action, target string }{
		{audit.ActionSchedulePause, "rem_a"}, {audit.ActionScheduleResume, "rem_a"}, {audit.ActionScheduleRemove, "rem_b"},
	} {
		got := events[i]
		if got.Action != want.action || got.Target != want.target || got.ActorID != testAdminID ||
			got.Scope != audit.ScopeChat || got.ChatID != groupChatID || sources[i] != audit.SourceWeb {
			t.Errorf("event %d = %+v, source %q", i, got, sources[i])
		}
	}

	// Repeating an action that has nothing left to do records nothing.
	env.postForm("/schedule/rem_b/remove", url.Values{"confirm": {"1"}})
	if events, _ := spy.recorded(); len(events) != 3 {
		t.Fatalf("a no-op recorded an event: %+v", events)
	}
}

// errorLines keeps the ERROR lines of a text log: the audit failure line is
// the one that must stay free of values, whatever the INFO lines say.
func errorLines(logs string) string {
	var kept []string

	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, "level=ERROR") {
			kept = append(kept, line)
		}
	}

	return strings.Join(kept, "\n")
}
