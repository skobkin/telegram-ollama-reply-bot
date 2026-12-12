package adminui

import (
	"context"
	"sync"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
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

func newAuditedController(t *testing.T) (*Controller, *auditSpy) {
	t.Helper()

	c, _ := newTestController(t)
	spy := &auditSpy{}
	c.service.SetAuditRecorder(spy)

	return c, spy
}

func requireTelegramEvent(t *testing.T, spy *auditSpy, action, target string) audit.Event {
	t.Helper()

	events, sources := spy.recorded()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1: %+v", len(events), events)
	}
	if events[0].Action != action || events[0].Target != target || events[0].ActorID != testAdminID {
		t.Fatalf("event = %+v, want action %q target %q actor %d", events[0], action, target, testAdminID)
	}
	if sources[0] != audit.SourceTelegram {
		t.Fatalf("source = %q, want %q", sources[0], audit.SourceTelegram)
	}

	return events[0]
}

// A menu button writes through the controller: the change is audited as made
// from Telegram, by the administrator who pressed it.
func TestCallbackWriteIsAuditedWithSourceTelegram(t *testing.T) {
	c, spy := newAuditedController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	tap(t, c, session, VerbField, "rp")
	tap(t, c, session, VerbValue, "rp", "on")

	event := requireTelegramEvent(t, spy, audit.ActionSettingSet, "show_reply_previews")
	if event.OldValue != "false" || event.NewValue != "true" {
		t.Fatalf("event values = %q -> %q", event.OldValue, event.NewValue)
	}

	// Pressing the same value again changes nothing and records nothing.
	tap(t, c, session, VerbValue, "rp", "on")
	if events, _ := spy.recorded(); len(events) != 1 {
		t.Fatalf("a no-op write recorded events: %+v", events)
	}
}

func TestTextReplyWriteIsAuditedWithSourceTelegram(t *testing.T) {
	c, spy := newAuditedController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	tap(t, c, session, VerbField, "lg")
	tap(t, c, session, VerbString, "lg")
	armPending(t, c, 60)
	if _, err := c.HandleReply(context.Background(), testAdminID, ReplyInput{
		ReplyToMsgID: 60, TextAvailable: true, Text: "Deutsch", ReplyMsgID: 201,
	}); err != nil {
		t.Fatalf("handle reply: %v", err)
	}

	event := requireTelegramEvent(t, spy, audit.ActionSettingSet, "language")
	if event.NewValue != "Deutsch" {
		t.Fatalf("new value = %q", event.NewValue)
	}
}

func TestChatAddWriteIsAuditedWithSourceTelegram(t *testing.T) {
	c, spy := newAuditedController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbCatalog, "a")
	armPending(t, c, 90)
	if _, err := c.HandleReply(context.Background(), testAdminID, ReplyInput{
		ReplyToMsgID: 90, TextAvailable: true, Text: "-100888", ReplyMsgID: 500,
	}); err != nil {
		t.Fatalf("manual id reply: %v", err)
	}
	if _, err := c.CompleteChatAdd(context.Background(), testAdminID, adminconfig.ChatCatalogEntry{
		ChatID: -100888, ChatType: "unknown",
	}, false); err != nil {
		t.Fatalf("complete chat add: %v", err)
	}

	event := requireTelegramEvent(t, spy, audit.ActionAccessAllowlistAdd, "allowlist")
	if event.ChatID != -100888 || event.Scope != audit.ScopeChat {
		t.Fatalf("event = %+v", event)
	}
}
