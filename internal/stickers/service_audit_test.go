package stickers

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/audit"
)

// auditSpy collects the recorded events with the source of their context.
type auditSpy struct {
	events  []audit.Event
	sources []audit.Source
	err     error
}

func (s *auditSpy) Record(ctx context.Context, event audit.Event) error {
	if s.err != nil {
		return s.err
	}
	source, _ := audit.SourceFrom(ctx)
	s.events = append(s.events, event)
	s.sources = append(s.sources, source)

	return nil
}

func newAuditedService(t *testing.T, store *fakeStore, fetcher *fakeFetcher) (*Service, *auditSpy) {
	t.Helper()
	svc := newTestService(t, store, fetcher)
	spy := &auditSpy{}
	svc.SetAuditRecorder(spy)

	return svc, spy
}

// catalogImport renders a template for Kitsu exported from the service's
// current catalog.
func catalogImport(t *testing.T, svc *Service, stickers []TemplateSticker, mutate func(*Template)) []byte {
	t.Helper()
	tmpl := tmplOf("Kitsu", stickers...)
	tmpl.CatalogVersion = AnnotationVersion(svc.current(), "Kitsu")
	if mutate != nil {
		mutate(tmpl)
	}
	raw, err := marshalForTest(tmpl)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	return raw
}

func listed(uniques ...string) []TemplateSticker {
	out := make([]TemplateSticker, len(uniques))
	for i, u := range uniques {
		out[i] = TemplateSticker{FileUniqueID: u}
	}

	return out
}

// Every write of the catalog service is listed here and records exactly one
// event. A new write method must be audited and added to the list.
func TestEveryCatalogWriteIsAudited(t *testing.T) {
	svc, spy := newAuditedService(t, &fakeStore{state: baseCatalog(t)}, kitsuFetcher())
	ctx := audit.WithSource(context.Background(), audit.SourceWeb)

	raw := catalogImport(t, svc, listed("a", "b", "c"), func(tm *Template) {
		tm.Stickers[2].ID, tm.Stickers[2].Description = "secret_id", "secret description"
	})
	steps := []struct {
		name   string
		call   func() error
		action string
		detail string
	}{
		{"Import", func() error {
			_, err := svc.Import(ctx, raw, 42)

			return err
		},
			audit.ActionStickerImport, "added: 0, updated: 1, reset: 0, forgotten: 0, no longer in Telegram: 0"},
		{"UpdateEntry", func() error {
			view, _ := svc.SetView("Kitsu")
			e := view.Entries[2]
			_, err := svc.UpdateEntry(ctx, "Kitsu", e.FileUniqueID,
				EntryEdit{SemanticID: e.SemanticID, Description: "new", Enabled: e.Enabled}, e.Version(), 42)

			return err
		},
			audit.ActionStickerEntryUpdate, ""},
		{"SetEnabled(false)", func() error { return svc.SetEnabled(ctx, "Kitsu", false, 42) }, audit.ActionStickerSetDisable, ""},
		{"SetEnabled(true)", func() error { return svc.SetEnabled(ctx, "Kitsu", true, 42) }, audit.ActionStickerSetEnable, ""},
		{"RemoveSet", func() error { return svc.RemoveSet(ctx, "Kitsu", 42) }, audit.ActionStickerSetRemove, "stickers: 3"},
	}
	for i, step := range steps {
		if err := step.call(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if len(spy.events) != i+1 {
			t.Fatalf("after %s: %d events, want %d: %+v", step.name, len(spy.events), i+1, spy.events)
		}
		want := audit.Event{ActorID: 42, Action: step.action, Scope: audit.ScopeGlobal, Target: "Kitsu", Detail: step.detail}
		got := spy.events[i]
		if step.name == "UpdateEntry" {
			// Only this write carries values; edit_test.go pins them.
			want.Target, want.OldValue, want.NewValue = got.Target, got.OldValue, got.NewValue
		}
		if got != want {
			t.Errorf("%s event = %+v, want %+v", step.name, got, want)
		}
		if spy.sources[i] != audit.SourceWeb {
			t.Errorf("%s source = %q, want web", step.name, spy.sources[i])
		}
	}
}

func TestAnImportIsRecordedOnlyWhenItChangedTheCatalog(t *testing.T) {
	gone := func() State {
		st := baseCatalog(t)
		st.Entries[1].Available = false // "b" was missing and is back

		return st
	}
	tests := []struct {
		name    string
		state   State
		remote  []string
		mutate  func(*Template)
		records bool
	}{
		{"same content", baseCatalog(t), []string{"a", "b", "c"}, nil, false},
		{"new set", State{}, []string{"a", "b", "c"}, nil, true},
		{"new sticker", baseCatalog(t), []string{"a", "b", "c", "d"}, nil, true},
		{"id", baseCatalog(t), []string{"a", "b", "c"}, func(tm *Template) { tm.Stickers[0].ID = "id_z" }, true},
		{"description", baseCatalog(t), []string{"a", "b", "c"}, func(tm *Template) { tm.Stickers[0].Description = "Other" }, true},
		{"tags", baseCatalog(t), []string{"a", "b", "c"}, func(tm *Template) { tm.Stickers[0].Tags = []string{"other"} }, true},
		{"disabled", baseCatalog(t), []string{"a", "b", "c"}, func(tm *Template) { tm.Stickers[0].Enabled = boolp(false) }, true},
		{"reset", baseCatalog(t), []string{"a", "b", "c"}, func(tm *Template) { tm.Stickers[0].Reset = boolp(true) }, true},
		{"gone from Telegram", baseCatalog(t), []string{"a", "c"}, func(tm *Template) {
			tm.Stickers = listed("a", "c")
		}, true},
		{"restored", gone(), []string{"a", "b", "c"}, nil, true},
		{"forgotten", gone(), []string{"a", "c"}, func(tm *Template) {
			tm.Stickers = listed("a", "c")
			tm.Missing = []TemplateMissing{{FileUniqueID: "b", Forget: boolp(true)}}
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{state: tt.state}
			fetcher := &fakeFetcher{sets: map[string]RemoteSet{"Kitsu": remoteSet("Kitsu", tt.remote...)}}
			svc, spy := newAuditedService(t, store, fetcher)
			// Where nothing is to be recorded, make the stored file IDs
			// stale: the import refreshes them and still records nothing.
			if !tt.records {
				for i := range svc.state.Entries {
					svc.state.Entries[i].FileID = "old-file-id"
				}
			}

			if _, err := svc.Import(context.Background(), catalogImport(t, svc, listed("a", "b", "c"), tt.mutate), 1); err != nil {
				t.Fatalf("Import: %v", err)
			}
			if store.callCount() != 1 {
				t.Fatalf("an import always commits: %v", store.calls)
			}
			want := 0
			if tt.records {
				want = 1
			}
			if len(spy.events) != want {
				t.Fatalf("recorded %d events, want %d: %+v", len(spy.events), want, spy.events)
			}
		})
	}
}

func TestSetEnabledWithTheStoredValueWritesAndRecordsNothing(t *testing.T) {
	store := &fakeStore{state: baseCatalog(t)}
	svc, spy := newAuditedService(t, store, kitsuFetcher())
	before := svc.Snapshot()

	if err := svc.SetEnabled(context.Background(), "Kitsu", true, 1); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	if store.callCount() != 0 || svc.Snapshot() != before || svc.current().Sets[0].Revision != 1 {
		t.Fatalf("a no-op must write nothing: %v %+v", store.calls, svc.current().Sets[0])
	}
	if len(spy.events) != 0 {
		t.Fatalf("a no-op recorded %+v", spy.events)
	}
}

func TestRefusedAndFailedCatalogWritesRecordNothing(t *testing.T) {
	store := &fakeStore{
		state: baseCatalog(t), replaceErr: errors.New("boom"), enableErr: errors.New("boom"), deleteErr: ErrConflict,
	}
	svc, spy := newAuditedService(t, store, kitsuFetcher())
	ctx := context.Background()

	raw := catalogImport(t, svc, listed("a", "b", "c"), func(tm *Template) { tm.Stickers[0].ID = "id_z" })
	invalid := catalogImport(t, svc, listed("a", "b", "c"), func(tm *Template) { tm.Stickers[0].ID = "Bad ID" })
	for name, call := range map[string]func() error{
		"failed import": func() error {
			_, err := svc.Import(ctx, raw, 1)

			return err
		},
		"refused import": func() error {
			_, err := svc.Import(ctx, invalid, 1)

			return err
		},
		"failed disable": func() error { return svc.SetEnabled(ctx, "Kitsu", false, 1) },
		"failed removal": func() error { return svc.RemoveSet(ctx, "Kitsu", 1) },
		"unknown toggle": func() error { return svc.SetEnabled(ctx, "Nope", false, 1) },
		"unknown remove": func() error { return svc.RemoveSet(ctx, "Nope", 1) },
	} {
		if err := call(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if len(spy.events) != 0 {
		t.Fatalf("recorded %+v", spy.events)
	}
}

func TestARecorderFailureDoesNotFailTheCatalogEdit(t *testing.T) {
	var logs strings.Builder
	svc := newTestService(t, &fakeStore{state: baseCatalog(t)}, kitsuFetcher())
	svc.logger = slog.New(slog.NewTextHandler(&logs, nil))
	svc.SetAuditRecorder(&auditSpy{err: errors.New("audit store unavailable: secret-value")})

	if err := svc.SetEnabled(context.Background(), "Kitsu", false, 424242); err != nil {
		t.Fatalf("an audit failure must not fail the edit: %v", err)
	}
	if svc.current().Sets[0].Enabled {
		t.Fatalf("the edit must stand")
	}
	logged := logs.String()
	if !strings.Contains(logged, "action=sticker.set.disable") || !strings.Contains(logged, "reason=store_error") {
		t.Fatalf("expected an error log naming the action and reason, got %q", logged)
	}
	for _, leaked := range []string{"424242", "secret-value"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the log leaks %q: %q", leaked, logged)
		}
	}
}
