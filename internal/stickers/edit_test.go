package stickers

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/audit"
)

// editCatalog is the Kitsu set with two annotated stickers, one blank one and
// one that left Telegram, plus a second set holding the id "other_id".
func editCatalog(t *testing.T) State {
	t.Helper()
	gone := annotated("gone", "id_gone", "Gone fox")
	gone.Available = false
	st := stateFrom(t,
		annotated("a", "id_a", "Fox a", "happy", "rock, paper"),
		annotated("b", "id_b", "Fox b"),
		Entry{FileUniqueID: "c", Emoji: "🦊", Available: true, Enabled: true, SyncedAt: testNow, UpdatedAt: testNow},
		gone,
	)
	st.Sets = append(st.Sets, Set{Name: "Other", Title: "OTHER", Enabled: true, Revision: 4, SyncedAt: testNow, CreatedAt: testNow, UpdatedAt: testNow})
	other := annotated("o", "other_id", "Other fox")
	other.SetName, other.FileID, other.Format, other.Position = "Other", "file-o", FormatStatic, 1
	st.Entries = append(st.Entries, other)

	return st
}

func newEditService(t *testing.T, store *fakeStore) (*Service, *auditSpy) {
	t.Helper()
	svc, spy := newAuditedService(t, store, kitsuFetcher())
	svc.now = func() time.Time { return testNow.Add(time.Hour) }

	return svc, spy
}

// entry reads one sticker of the Kitsu set.
func entry(t *testing.T, svc *Service, unique string) Entry {
	t.Helper()
	view, ok := svc.SetView("Kitsu")
	if !ok {
		t.Fatalf("no set")
	}
	for _, e := range view.Entries {
		if e.FileUniqueID == unique {
			return e
		}
	}
	t.Fatalf("no sticker %s", unique)

	return Entry{}
}

func editOf(e Entry) EntryEdit {
	return EntryEdit{SemanticID: e.SemanticID, Description: e.Description, Tags: e.Tags, Enabled: e.Enabled}
}

func TestSetViewIsACopyWithSummary(t *testing.T) {
	svc, _ := newEditService(t, &fakeStore{state: editCatalog(t)})

	if _, ok := svc.SetView("Nope"); ok {
		t.Fatalf("unknown set reported present")
	}
	view, ok := svc.SetView("Kitsu")
	if !ok {
		t.Fatalf("no view")
	}
	want := SetSummary{Name: "Kitsu", Title: "KITSU", Enabled: true, Total: 4, Active: 2, Incomplete: 1, Unavailable: 1}
	if view.Summary != want || !view.SyncedAt.Equal(testNow) || len(view.Entries) != 4 || view.Entries[0].FileUniqueID != "a" {
		t.Fatalf("view = %+v", view)
	}
	view.Entries[0].Description = "changed"
	view.Entries[0].Tags[0] = "changed"
	if got := entry(t, svc, "a"); got.Description != "Fox a" || got.Tags[0] != "happy" {
		t.Fatalf("a caller changed the published state: %+v", got)
	}
}

func TestEntryVersionFollowsEditableFieldsAndAvailability(t *testing.T) {
	base := annotated("a", "id_a", "Fox", "x", "y")
	same := base
	same.FileID, same.Position, same.UpdatedAt, same.Emoji = "new", 9, testNow.Add(time.Hour), "x"
	if base.Version() == "" || same.Version() != base.Version() {
		t.Fatalf("Telegram-derived fields must not change the version")
	}
	for name, mutate := range map[string]func(*Entry){
		"id":          func(e *Entry) { e.SemanticID = "id_z" },
		"description": func(e *Entry) { e.Description = "Other" },
		"tags":        func(e *Entry) { e.Tags = []string{"x, y"} },
		"enabled":     func(e *Entry) { e.Enabled = false },
		"available":   func(e *Entry) { e.Available = false },
	} {
		changed := base
		mutate(&changed)
		if changed.Version() == base.Version() {
			t.Errorf("%s did not change the version", name)
		}
	}
}

func TestUpdateEntryCommitsOneEntryPublishesAndAudits(t *testing.T) {
	store := &fakeStore{state: editCatalog(t)}
	svc, spy := newEditService(t, store)
	ctx := audit.WithSource(context.Background(), audit.SourceWeb)
	old := entry(t, svc, "a")

	got, err := svc.UpdateEntry(ctx, "Kitsu", "a",
		EntryEdit{SemanticID: "  fox_new ", Description: " Waving fox ", Tags: []string{" wave ", "hi"}, Enabled: true},
		old.Version(), 42)
	if err != nil {
		t.Fatalf("UpdateEntry: %v", err)
	}
	if got.SemanticID != "fox_new" || got.Description != "Waving fox" || !reflect.DeepEqual(got.Tags, []string{"wave", "hi"}) ||
		!got.UpdatedAt.Equal(testNow.Add(time.Hour)) || !got.SyncedAt.Equal(testNow) || got.Version() == old.Version() {
		t.Fatalf("entry = %+v", got)
	}

	plan := store.lastPlan
	if plan == nil || len(plan.SetEntries) != 1 || plan.ExpectedRevision != 1 || plan.Set.Revision != 2 ||
		!plan.Set.UpdatedAt.Equal(testNow.Add(time.Hour)) || !plan.Set.SyncedAt.Equal(testNow) || plan.Set.Title != "KITSU" ||
		len(plan.Forgotten) != 0 || !reflect.DeepEqual(plan.Release, []string{"a"}) {
		t.Fatalf("plan = %+v", plan)
	}
	if _, ok := svc.Snapshot().Resolve("fox_new"); !ok {
		t.Fatalf("the index was not updated")
	}
	if _, ok := svc.Snapshot().Resolve("id_a"); ok {
		t.Fatalf("the old id is still indexed")
	}
	if len(svc.current().Entries) != 5 || svc.current().Sets[0].Revision != 2 {
		t.Fatalf("published state = %+v", svc.current())
	}

	want := audit.Event{
		ActorID: 42, Action: audit.ActionStickerEntryUpdate, Scope: audit.ScopeGlobal, Target: "Kitsu/fox_new",
		OldValue: "id id_a; description Fox a; tags happy, rock, paper",
		NewValue: "id fox_new; description Waving fox; tags wave, hi",
	}
	if len(spy.events) != 1 || spy.events[0] != want || spy.sources[0] != audit.SourceWeb {
		t.Fatalf("events = %+v", spy.events)
	}
}

func TestUpdateEntryBlankFieldsClearAndTargetFallsBack(t *testing.T) {
	store := &fakeStore{state: editCatalog(t)}
	svc, spy := newEditService(t, store)
	ctx := context.Background()

	got, err := svc.UpdateEntry(ctx, "Kitsu", "a", EntryEdit{SemanticID: " ", Tags: []string{}}, entry(t, svc, "a").Version(), 1)
	if err != nil {
		t.Fatalf("UpdateEntry: %v", err)
	}
	if got.SemanticID != "" || got.Description != "" || len(got.Tags) != 0 || got.Enabled {
		t.Fatalf("blank fields must clear: %+v", got)
	}
	if _, ok := svc.Snapshot().Resolve("id_a"); ok {
		t.Fatalf("a cleared sticker is still indexed")
	}
	if e := spy.events[0]; e.Target != "Kitsu/id_a" || e.OldValue != "id id_a; on; description Fox a; tags happy, rock, paper" ||
		e.NewValue != "id none; off; description none; tags none" {
		t.Errorf("event = %+v", e)
	}

	if _, err := svc.UpdateEntry(ctx, "Kitsu", "c", EntryEdit{Description: "Blank one", Enabled: true}, entry(t, svc, "c").Version(), 1); err != nil {
		t.Fatalf("UpdateEntry: %v", err)
	}
	if e := spy.events[1]; e.Target != "Kitsu/#3" || e.OldValue != "description none" || e.NewValue != "description Blank one" {
		t.Errorf("event = %+v", e)
	}
	if store.lastPlan.Release != nil {
		t.Errorf("an entry without an id releases nothing: %v", store.lastPlan.Release)
	}
}

func TestUpdateEntryAuditValuesListOnlyWhatChanged(t *testing.T) {
	long := strings.Repeat("\u00e9", MaxDescriptionRunes)
	for _, tt := range []struct {
		name     string
		edit     func(*EntryEdit)
		old, new string
	}{
		{"description", func(e *EntryEdit) { e.Description = long }, "description Fox a", "description " + long},
		{"id", func(e *EntryEdit) { e.SemanticID = "fox_new" }, "id id_a", "id fox_new"},
		{"enabled", func(e *EntryEdit) { e.Enabled = false }, "on", "off"},
		{"tags", func(e *EntryEdit) { e.Tags = []string{"sad"} }, "tags happy, rock, paper", "tags sad"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, spy := newEditService(t, &fakeStore{state: editCatalog(t)})
			old := entry(t, svc, "a")
			edit := editOf(old)
			tt.edit(&edit)

			if _, err := svc.UpdateEntry(context.Background(), "Kitsu", "a", edit, old.Version(), 1); err != nil {
				t.Fatalf("UpdateEntry: %v", err)
			}
			e := spy.events[0]
			if e.OldValue != tt.old || e.NewValue != tt.new {
				t.Fatalf("values = %q, %q; want %q, %q", e.OldValue, e.NewValue, tt.old, tt.new)
			}
			if audit.Truncate(e.NewValue) != e.NewValue {
				t.Errorf("the new value does not fit: %q", e.NewValue)
			}
		})
	}
}

func TestUpdateEntryRefusals(t *testing.T) {
	keep := func(*EntryEdit) {}
	tests := []struct {
		name, set, unique, version string
		edit                       func(*EntryEdit)
		want                       error
		issue                      string
	}{
		{name: "unknown set", set: "Nope", unique: "a", want: ErrUnknownSet},
		{name: "unknown sticker", set: "Kitsu", unique: "zzz", want: ErrUnknownSticker},
		{name: "sticker of another set", set: "Kitsu", unique: "o", want: ErrUnknownSticker},
		{name: "gone from Telegram", set: "Kitsu", unique: "gone", want: ErrStickerUnavailable},
		{name: "stale version", set: "Kitsu", unique: "a", version: "stale", want: ErrConflict},
		{name: "bad id", set: "Kitsu", unique: "a", edit: func(e *EntryEdit) { e.SemanticID = "Bad ID" },
			issue: "semantic id must match"},
		{name: "duplicate in another set", set: "Kitsu", unique: "a", edit: func(e *EntryEdit) { e.SemanticID = "other_id" },
			issue: `semantic id "other_id" is already used by a sticker in set Other`},
		{name: "swap with a neighbour", set: "Kitsu", unique: "a", edit: func(e *EntryEdit) { e.SemanticID = "id_b" },
			issue: `semantic id "id_b" is already used by a sticker in set Kitsu`},
		{name: "id of a retained sticker", set: "Kitsu", unique: "a", edit: func(e *EntryEdit) { e.SemanticID = "id_gone" },
			issue: `semantic id "id_gone" is already used by a sticker in set Kitsu`},
		{name: "long description", set: "Kitsu", unique: "a", edit: func(e *EntryEdit) { e.Description = strings.Repeat("x", MaxDescriptionRunes+1) },
			issue: "description is longer than"},
		{name: "duplicate tag", set: "Kitsu", unique: "a", edit: func(e *EntryEdit) { e.Tags = []string{"a", "A"} },
			issue: "duplicate tag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{state: editCatalog(t)}
			svc, spy := newEditService(t, store)
			before := svc.Snapshot()
			version := tt.version
			if version == "" {
				for _, e := range svc.current().Entries {
					if e.FileUniqueID == tt.unique {
						version = e.Version()
					}
				}
			}
			edit := EntryEdit{SemanticID: "new_id", Description: "New", Enabled: true}
			mutate := tt.edit
			if mutate == nil {
				mutate = keep
			}
			mutate(&edit)

			_, err := svc.UpdateEntry(context.Background(), tt.set, tt.unique, edit, version, 1)
			if tt.issue == "" {
				if !errors.Is(err, tt.want) {
					t.Fatalf("err = %v, want %v", err, tt.want)
				}
			} else {
				var verr *ValidationError
				if !errors.As(err, &verr) || len(verr.Issues) != 1 || !strings.Contains(verr.Issues[0], tt.issue) {
					t.Fatalf("err = %v, want an issue containing %q", err, tt.issue)
				}
				if strings.Contains(err.Error(), "Kitsu/") || strings.Contains(err.Error(), "Other/") {
					t.Errorf("the error names a sticker identity: %v", err)
				}
			}
			if store.callCount() != 0 || svc.Snapshot() != before || len(spy.events) != 0 {
				t.Fatalf("a refused edit must change nothing: %v %+v", store.calls, spy.events)
			}
		})
	}
}

func TestUpdateEntryNoOpWritesAndRecordsNothing(t *testing.T) {
	store := &fakeStore{state: editCatalog(t)}
	svc, spy := newEditService(t, store)
	old := entry(t, svc, "a")
	edit := editOf(old)
	edit.Description = "  " + edit.Description + " "

	got, err := svc.UpdateEntry(context.Background(), "Kitsu", "a", edit, old.Version(), 1)
	if err != nil || got.Version() != old.Version() {
		t.Fatalf("UpdateEntry = %+v, %v", got, err)
	}
	if store.callCount() != 0 || len(spy.events) != 0 || svc.current().Sets[0].Revision != 1 {
		t.Fatalf("a no-op must write nothing: %v %+v", store.calls, spy.events)
	}
	got.Tags[0] = "changed"
	if tags := entry(t, svc, "a").Tags; tags[0] != "happy" {
		t.Fatalf("a caller changed the published state: %q", tags)
	}
}

func TestUpdateEntryFailedCommitKeepsTheSnapshot(t *testing.T) {
	for _, tt := range []struct {
		name         string
		storeErr     error
		wantConflict bool
	}{{"failure", errors.New("boom"), false}, {"conflict", ErrConflict, true}} {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeStore{state: editCatalog(t), replaceErr: tt.storeErr}
			svc, spy := newEditService(t, store)
			before := svc.Snapshot()
			old := entry(t, svc, "a")
			edit := editOf(old)
			edit.SemanticID = "fox_new"

			_, err := svc.UpdateEntry(context.Background(), "Kitsu", "a", edit, old.Version(), 1)
			if err == nil || errors.Is(err, ErrConflict) != tt.wantConflict {
				t.Fatalf("err = %v", err)
			}
			if svc.Snapshot() != before || entry(t, svc, "a").SemanticID != "id_a" || len(spy.events) != 0 {
				t.Fatalf("a failed commit must leave the catalog: %+v", spy.events)
			}
		})
	}
}

func TestUpdateEntryIsBusyDuringAnotherOperation(t *testing.T) {
	svc, _ := newEditService(t, &fakeStore{state: editCatalog(t)})
	svc.opMu.Lock()
	defer svc.opMu.Unlock()

	_, err := svc.UpdateEntry(context.Background(), "Kitsu", "a", EntryEdit{}, "", 1)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
}
