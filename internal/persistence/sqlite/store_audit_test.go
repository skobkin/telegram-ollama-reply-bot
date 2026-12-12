package sqlite

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
)

var auditNow = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func newAuditService(t *testing.T) *audit.Service {
	t.Helper()

	store := openTestStore(t)

	return audit.NewService(store, func() time.Time { return auditNow })
}

func auditEvent(actor, chat int64, action string, at time.Time) audit.Event {
	scope := audit.ScopeGlobal
	if chat != 0 {
		scope = audit.ScopeChat
	}

	return audit.Event{
		At: at, ActorID: actor, Source: audit.SourceWeb, Action: action, Scope: scope, ChatID: chat,
		Target: "language", OldValue: "Russian", NewValue: "French", Detail: "n=1",
	}
}

func eventIDs(events []audit.Event) []int64 {
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}

	return ids
}

func TestAuditEventRoundTrip(t *testing.T) {
	ctx := context.Background()
	service := newAuditService(t)

	want := auditEvent(42, -1001, audit.ActionChatOverrideSet, auditNow)
	want.Source = audit.SourceTelegram
	if err := service.Record(ctx, want); err != nil {
		t.Fatalf("record: %v", err)
	}

	got, err := service.List(ctx, audit.Filter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("list = %v, %v", got, err)
	}
	want.ID = got[0].ID
	if got[0] != want {
		t.Fatalf("stored event differs:\n got %+v\nwant %+v", got[0], want)
	}
	if got[0].ID == 0 || !got[0].At.Equal(auditNow) || got[0].At.Location() != time.UTC {
		t.Fatalf("id and UTC time must round-trip: %+v", got[0])
	}
}

func TestAuditListFilters(t *testing.T) {
	ctx := context.Background()
	service := newAuditService(t)

	for _, event := range []audit.Event{
		auditEvent(1, 0, audit.ActionSettingSet, auditNow),           // 1
		auditEvent(2, -100, audit.ActionChatOverrideSet, auditNow),   // 2
		auditEvent(1, -100, audit.ActionChatOverrideClear, auditNow), // 3
		auditEvent(2, -200, audit.ActionChatOverrideSet, auditNow),   // 4
		auditEvent(1, 0, audit.ActionSettingSet, auditNow),           // 5
	} {
		if err := service.Record(ctx, event); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	cases := map[string]struct {
		filter audit.Filter
		want   []int64
	}{
		"all, newest first": {audit.Filter{}, []int64{5, 4, 3, 2, 1}},
		"actor":             {audit.Filter{ActorID: 1}, []int64{5, 3, 1}},
		"chat":              {audit.Filter{ChatID: -100}, []int64{3, 2}},
		"action":            {audit.Filter{Action: audit.ActionChatOverrideSet}, []int64{4, 2}},
		"all three":         {audit.Filter{ActorID: 2, ChatID: -100, Action: audit.ActionChatOverrideSet}, []int64{2}},
		"no match":          {audit.Filter{ActorID: 99}, []int64{}},
		"before":            {audit.Filter{Before: 4}, []int64{3, 2, 1}},
		"before and actor":  {audit.Filter{Before: 5, ActorID: 1}, []int64{3, 1}},
		"limit":             {audit.Filter{Limit: 2}, []int64{5, 4}},
		"global only":       {audit.Filter{Scope: audit.ScopeGlobal}, []int64{5, 1}},
		"chat only":         {audit.Filter{Scope: audit.ScopeChat}, []int64{4, 3, 2}},
		"global and actor":  {audit.Filter{Scope: audit.ScopeGlobal, ActorID: 2}, []int64{}},
		"global and action": {audit.Filter{Scope: audit.ScopeGlobal, Action: audit.ActionSettingSet}, []int64{5, 1}},
		"chat and action":   {audit.Filter{Scope: audit.ScopeChat, Action: audit.ActionChatOverrideSet}, []int64{4, 2}},
		"chat and actor":    {audit.Filter{Scope: audit.ScopeChat, ActorID: 1}, []int64{3}},
		"global, paged":     {audit.Filter{Scope: audit.ScopeGlobal, Before: 5, Limit: 1}, []int64{1}},
		"global past end":   {audit.Filter{Scope: audit.ScopeGlobal, Before: 1}, []int64{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := service.List(ctx, tc.filter)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if ids := eventIDs(got); !slices.Equal(ids, tc.want) {
				t.Fatalf("ids = %v, want %v", ids, tc.want)
			}
		})
	}
}

// Paging by the last ID of the previous page visits every record once, in a
// stable order, even when records arrive between the pages.
func TestAuditKeysetPagingIsStable(t *testing.T) {
	ctx := context.Background()
	service := newAuditService(t)

	for range 7 {
		if err := service.Record(ctx, auditEvent(1, 0, audit.ActionSettingSet, auditNow)); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	first, err := service.List(ctx, audit.Filter{Limit: 3})
	if err != nil || !slices.Equal(eventIDs(first), []int64{7, 6, 5}) {
		t.Fatalf("first page = %v, %v", eventIDs(first), err)
	}

	// A new record between pages must not shift the next page.
	if err := service.Record(ctx, auditEvent(1, 0, audit.ActionSettingSet, auditNow)); err != nil {
		t.Fatalf("record: %v", err)
	}

	second, err := service.List(ctx, audit.Filter{Limit: 3, Before: first[len(first)-1].ID})
	if err != nil || !slices.Equal(eventIDs(second), []int64{4, 3, 2}) {
		t.Fatalf("second page = %v, %v", eventIDs(second), err)
	}
	last, err := service.List(ctx, audit.Filter{Limit: 3, Before: second[len(second)-1].ID})
	if err != nil || !slices.Equal(eventIDs(last), []int64{1}) {
		t.Fatalf("last page = %v, %v", eventIDs(last), err)
	}
	end, err := service.List(ctx, audit.Filter{Limit: 3, Before: 1})
	if err != nil || len(end) != 0 {
		t.Fatalf("past the end = %v, %v", eventIDs(end), err)
	}
}

func TestAuditRecordWithoutSourceIsStoredAsUnknown(t *testing.T) {
	ctx := context.Background()
	service := newAuditService(t)

	event := auditEvent(1, 0, audit.ActionSettingSet, auditNow)
	event.Source = ""
	if err := service.Record(ctx, event); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, err := service.List(ctx, audit.Filter{})
	if err != nil || len(got) != 1 || got[0].Source != audit.SourceUnknown {
		t.Fatalf("list = %+v, %v; want one record with source unknown", got, err)
	}
}

func TestAuditPruneBoundary(t *testing.T) {
	ctx := context.Background()
	service := newAuditService(t)

	const days = 30
	edge := auditNow.Add(-days * 24 * time.Hour)
	for _, at := range []time.Time{
		edge.Add(-time.Second),          // 1: one second past the edge, pruned
		edge,                            // 2: exactly at the edge, kept
		edge.Add(time.Second),           // 3: inside, kept
		auditNow,                        // 4: kept
		edge.Add(-365 * 24 * time.Hour), // 5: long past, pruned
	} {
		if err := service.Record(ctx, auditEvent(1, 0, audit.ActionSettingSet, at)); err != nil {
			t.Fatalf("record: %v", err)
		}
	}

	removed, err := service.Prune(ctx, auditNow, days)
	if err != nil || removed != 2 {
		t.Fatalf("prune removed %d, %v; want 2", removed, err)
	}
	left, _ := service.List(ctx, audit.Filter{})
	if ids := eventIDs(left); !slices.Equal(ids, []int64{4, 3, 2}) {
		t.Fatalf("left after prune = %v, want [4 3 2]", ids)
	}

	if removed, err := service.Prune(ctx, auditNow, days); err != nil || removed != 0 {
		t.Fatalf("a second prune must remove nothing, got %d, %v", removed, err)
	}
}

func TestAuditPruneWithZeroRetentionKeepsEverything(t *testing.T) {
	ctx := context.Background()
	service := newAuditService(t)

	if err := service.Record(ctx, auditEvent(1, 0, audit.ActionSettingSet, auditNow.Add(-10*365*24*time.Hour))); err != nil {
		t.Fatalf("record: %v", err)
	}
	if removed, err := service.Prune(ctx, auditNow, 0); err != nil || removed != 0 {
		t.Fatalf("prune with retention 0 removed %d, %v", removed, err)
	}
	if left, _ := service.List(ctx, audit.Filter{}); len(left) != 1 {
		t.Fatalf("retention 0 must keep every record, %d left", len(left))
	}
}

// Records survive closing and reopening the database: the log is durable.
func TestAuditEventsSurviveReopen(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/audit.sqlite"

	store, err := Open(ctx, path, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := audit.NewService(store, nil).Record(ctx, auditEvent(1, 0, audit.ActionSettingSet, auditNow)); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := Open(ctx, path, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	got, err := audit.NewService(reopened, nil).List(ctx, audit.Filter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("after reopen = %v, %v", got, err)
	}
}

// The retention setting is a global runtime field: it defaults to 180, accepts
// 0 (keep forever) up to 3650, rejects the rest, and goes through the settings
// service and the backup snapshot like every other runtime setting.
func TestAuditRetentionSettingRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	svc := adminconfig.NewService(store, adminconfig.BuiltinTemplates{}, nil)

	runtime, err := svc.ResolveRuntime(ctx)
	if err != nil || runtime.AuditRetentionDays != 180 {
		t.Fatalf("fresh retention = %d, %v; want 180", runtime.AuditRetentionDays, err)
	}

	for value, want := range map[string]int{"0": 0, "30": 30, "3650": 3650, "180": 180} {
		if err := svc.SetGlobalSetting(ctx, "audit_retention_days", value, 42); err != nil {
			t.Fatalf("set %s: %v", value, err)
		}
		runtime, err := svc.ResolveRuntime(ctx)
		if err != nil || runtime.AuditRetentionDays != want {
			t.Fatalf("retention after %s = %d, %v; want %d", value, runtime.AuditRetentionDays, err, want)
		}
	}

	for _, invalid := range []string{"-1", "3651", "abc", "", "1.5"} {
		if err := svc.SetGlobalSetting(ctx, "audit_retention_days", invalid, 42); err == nil {
			t.Errorf("audit_retention_days accepted %q", invalid)
		}
	}

	if err := svc.SetGlobalSetting(ctx, "audit_retention_days", "90", 42); err != nil {
		t.Fatalf("set 90: %v", err)
	}
	snapshot, err := svc.ExportSnapshot(ctx)
	if err != nil {
		t.Fatalf("export snapshot: %v", err)
	}
	if got := snapshot.Global["audit_retention_days"]; got != "90" {
		t.Fatalf("backup snapshot holds audit_retention_days = %q, want 90", got)
	}
}

func TestAuditRetentionIsInTheSettingsCatalogue(t *testing.T) {
	found := false
	for _, section := range adminconfig.Sections() {
		if slices.Contains(section.Global, "audit_retention_days") {
			found = true
		}
	}
	if !found {
		t.Fatal("audit_retention_days must be in a settings section, so both UIs offer it")
	}
	if !strings.Contains(adminconfig.GlobalFieldDefault(mustRuntimeSpec(t, "audit_retention_days")), "180") {
		t.Fatal("the backup default must be 180")
	}
}

func mustRuntimeSpec(t *testing.T, name string) adminconfig.FieldSpec {
	t.Helper()

	spec, ok := adminconfig.RuntimeFieldSpec(name)
	if !ok {
		t.Fatalf("%s is not a runtime field", name)
	}

	return spec
}
