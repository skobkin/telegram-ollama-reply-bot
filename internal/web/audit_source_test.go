package web

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/audit"
)

// auditSpy records the events configuration writes report, with the source
// their context carried.
type auditSpy struct {
	mu      sync.Mutex
	events  []audit.Event
	sources []audit.Source
	// err makes Record fail; the action must stand regardless.
	err error
}

func (s *auditSpy) Record(ctx context.Context, event audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err != nil {
		return s.err
	}

	source, _ := audit.SourceFrom(ctx)
	s.events = append(s.events, event)
	s.sources = append(s.sources, source)

	return nil
}

func (s *auditSpy) recorded() ([]audit.Event, []audit.Source) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]audit.Event(nil), s.events...), append([]audit.Source(nil), s.sources...)
}

func TestPolicyChangeIsAuditedWithSourceWeb(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)
	spy := &auditSpy{}
	env.service.SetAuditRecorder(spy)

	rec := env.postForm("/access/policy", url.Values{"policy": {"allow_all"}, "confirm": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("policy change = %d", rec.Code)
	}

	events, sources := spy.recorded()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1: %+v", len(events), events)
	}
	if events[0].Action != audit.ActionAccessPolicy || events[0].ActorID != testAdminID ||
		events[0].OldValue != "allowlist" || events[0].NewValue != "allow_all" {
		t.Fatalf("event = %+v", events[0])
	}
	if sources[0] != audit.SourceWeb {
		t.Fatalf("source = %q, want %q", sources[0], audit.SourceWeb)
	}
}

func TestSettingsSaveIsAuditedWithSourceWeb(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	spy := &auditSpy{}
	env.service.SetAuditRecorder(spy)

	form := browserForm(t, env.settingsPage().Body.String())
	form.Set("f.character_name", "Fox")
	review := env.postForm("/global/settings/review", form)
	save := env.postForm("/global/settings/save", reviewForm(t, review.Body.String()))
	if save.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", save.Code)
	}

	events, sources := spy.recorded()
	if len(events) != 1 || events[0].Target != "character_name" || events[0].NewValue != "Fox" || events[0].ActorID != testAdminID {
		t.Fatalf("events = %+v", events)
	}
	if sources[0] != audit.SourceWeb {
		t.Fatalf("source = %q, want %q", sources[0], audit.SourceWeb)
	}
}
