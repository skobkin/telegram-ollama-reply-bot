package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
	"telegram-ollama-reply-bot/internal/persistence/sqlite"
)

const (
	// Distinctive numbers, so that a leak into a page cannot hide in other
	// digits: three administrators (one with a catalog entry, one without and
	// one who is no longer configured) and a private chat.
	auditNamedAdmin   = int64(7777001)
	auditPlainAdmin   = int64(7777002)
	auditRetiredAdmin = int64(7777003)
	auditPrivateChat  = int64(5550001)
	auditUnseenGroup  = int64(-1009990001)
)

var standalone1001 = regexp.MustCompile(`(^|[^0-9])` + `1001` + `([^0-9]|$)`)

var auditIDs = []string{"7777001", "7777002", "7777003", "5550001"}

type auditEnv struct {
	*settingsEnv

	audit *audit.Service
	at    time.Time
}

func newAuditEnv(t *testing.T) *auditEnv {
	t.Helper()

	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "audit.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open audit store: %v", err)
	}

	t.Cleanup(func() { _ = store.Close() })

	svc := audit.NewService(store, nil)
	env := &auditEnv{audit: svc, at: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	env.settingsEnv = newChatEnvWith(t, func(d *Deps) {
		d.AdminIDs = []int64{testAdminID, auditNamedAdmin, auditPlainAdmin}
		d.AuditLog = svc
	})

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, entry := range []adminconfig.ChatCatalogEntry{
		{ChatID: auditNamedAdmin, ChatType: "private", DisplayName: "Alice <b>Admin</b>"},
		{ChatID: auditPrivateChat, ChatType: "private", DisplayName: "Carol Private", Username: "carol"},
	} {
		entry.FirstSeenAt, entry.LastSeenAt = now, now
		if err := env.service.RegisterChat(context.Background(), entry); err != nil {
			t.Fatalf("register chat: %v", err)
		}
	}

	return env
}

// record stores an event one minute after the previous one.
func (e *auditEnv) record(actor int64, source audit.Source, event audit.Event) {
	e.t.Helper()

	e.at = e.at.Add(time.Minute)
	event.At, event.ActorID, event.Source = e.at, actor, source

	if err := e.audit.Record(context.Background(), event); err != nil {
		e.t.Fatalf("record %s: %v", event.Action, err)
	}
}

func (e *auditEnv) page(path string) string {
	e.t.Helper()

	rec := e.getPage(path)
	if rec.Code != 200 {
		e.t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
	}

	return rec.Body.String()
}

// hrefOf returns the href of the link around marker (an attribute or text of
// the anchor).
func hrefOf(t *testing.T, body, marker string) string {
	t.Helper()

	at := strings.Index(body, marker)
	if at < 0 {
		t.Fatalf("page lacks %q", marker)
	}

	start := strings.LastIndex(body[:at], `href="`)
	if start < 0 {
		t.Fatalf("no link before %q", marker)
	}

	rest := body[start+len(`href="`):]

	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("unterminated link before %q", marker)
	}

	return html.UnescapeString(rest[:end])
}

var auditRowPattern = regexp.MustCompile(`<td class="audit-time">`)

// auditTable is the part of the page that lists the records, so that the
// filter's own option labels are not mistaken for records.
func auditTable(body string) string {
	if _, rows, ok := strings.Cut(body, `<section class="card">`); ok {
		return rows
	}

	return body
}

func auditRowCount(body string) int { return len(auditRowPattern.FindAllString(body, -1)) }

func TestAuditPageNeverPrintsAdminOrPrivateChatIDs(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	env.record(auditNamedAdmin, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "language", OldValue: "en", NewValue: "de"})
	env.record(auditPlainAdmin, audit.SourceTelegram, audit.Event{Action: audit.ActionSchedulePause, Scope: audit.ScopeChat, ChatID: auditPrivateChat, Target: "rem_1"})
	env.record(auditRetiredAdmin, audit.SourceUnknown, audit.Event{Action: audit.ActionAccessAllowlistAdd, Scope: audit.ScopeChat, ChatID: auditPrivateChat, Target: "allowlist"})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionStatsReset, Scope: audit.ScopeGlobal, Target: "interaction"})

	for _, path := range []string{
		"/audit",
		"/audit?admin=2",
		"/audit?admin=3&action=schedule.pause",
		"/audit?chat=" + itoa(auditPrivateChat),
		"/audit?chat=global",
	} {
		body := env.page(path)
		mustNotContain(t, body, auditIDs...)

		// The signed-in administrator's ID is short enough to sit inside other
		// numbers (group chat IDs), so look for it as a whole number.
		if standalone1001.MatchString(body) {
			t.Errorf("%s: the page prints the administrator's ID", path)
		}
	}

	body := env.page("/audit")
	mustContain(t, body, "Private chat", "Administrator #3", "Former administrator", "Administrator #1")
	mustNotContain(t, body, "Carol Private", "@carol", "chat "+itoa(auditPrivateChat))
}

func TestAuditAdminLabels(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	env.record(auditNamedAdmin, audit.SourceWeb, audit.Event{Action: audit.ActionBackupExport, Scope: audit.ScopeGlobal, Target: "configuration"})
	env.record(auditPlainAdmin, audit.SourceWeb, audit.Event{Action: audit.ActionBackupExport, Scope: audit.ScopeGlobal, Target: "configuration"})
	env.record(auditRetiredAdmin, audit.SourceWeb, audit.Event{Action: audit.ActionBackupExport, Scope: audit.ScopeGlobal, Target: "configuration"})

	body := env.page("/audit")

	// The display name wins (and is escaped); then the position in the
	// configured list; then the former administrator.
	mustContain(t, body, "Alice &lt;b&gt;Admin&lt;/b&gt;", "Administrator #3", "Former administrator")
	mustNotContain(t, body, "<b>Admin</b>")

	// The filter offers the configured administrators by the same labels, with
	// their position as the value.
	mustContain(t, body,
		`<option value="1">Administrator #1</option>`,
		`<option value="2">Alice &lt;b&gt;Admin&lt;/b&gt;</option>`,
		`<option value="3">Administrator #3</option>`,
	)
}

func TestAuditFiltersSelectRecords(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	env.record(auditNamedAdmin, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "language", OldValue: "en", NewValue: "de"})
	env.record(auditPlainAdmin, audit.SourceTelegram, audit.Event{Action: audit.ActionChatOverrideSet, Scope: audit.ScopeChat, ChatID: groupChatID, Target: "language", NewValue: "fr"})
	env.record(auditPlainAdmin, audit.SourceTelegram, audit.Event{Action: audit.ActionPromptSet, Scope: audit.ScopeChat, ChatID: superChatID, Target: "chat", NewValue: "sha256:abc"})

	tests := []struct {
		name, query string
		rows        int
		want, not   []string
	}{
		{"all", "", 3, nil, nil},
		{"admin", "?admin=2", 1, []string{"Setting changed"}, []string{"Chat override set"}},
		{"other admin", "?admin=3", 2, []string{"Chat override set", "Prompt changed"}, []string{"Setting changed"}},
		{"global", "?chat=global", 1, []string{"Setting changed"}, []string{"Chat override set"}},
		{"one chat", "?chat=" + itoa(groupChatID), 1, []string{"Chat override set"}, []string{"Prompt changed"}},
		{"action", "?action=prompt.set", 1, []string{"Prompt changed"}, []string{"Setting changed"}},
		{"combined", "?admin=3&chat=" + itoa(superChatID) + "&action=prompt.set", 1, []string{"Prompt changed"}, nil},
		{"combined without a match", "?admin=2&action=prompt.set", 0, []string{"No record matches."}, nil},
		// Malformed or unoffered filter values are ignored, as if unset.
		{"unknown admin", "?admin=9", 3, nil, nil},
		{"zero admin", "?admin=0", 3, nil, nil},
		{"garbage admin", "?admin=abc", 3, nil, nil},
		{"private chat", "?chat=" + itoa(auditPrivateChat), 3, nil, nil},
		{"unseen group", "?chat=" + itoa(auditUnseenGroup), 3, nil, nil},
		{"garbage chat", "?chat=xyz", 3, nil, nil},
		{"unknown action", "?action=bogus", 3, nil, nil},
		{"bad cursor", "?before=abc", 3, nil, nil},
		{"negative cursor", "?before=-5", 3, nil, nil},
		{"zero cursor", "?before=0", 3, nil, nil},
	}

	for _, tc := range tests {
		body := auditTable(env.page("/audit" + tc.query))

		if got := auditRowCount(body); got != tc.rows {
			t.Errorf("%s: %d rows, want %d", tc.name, got, tc.rows)
		}

		for _, want := range tc.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s: page lacks %q", tc.name, want)
			}
		}

		for _, not := range tc.not {
			if strings.Contains(body, not) {
				t.Errorf("%s: page has %q", tc.name, not)
			}
		}
	}
}

func TestAuditChatFilterOffersGroupsByName(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	body := env.page("/audit")

	mustContain(t, body,
		`<option value="global">Global (not tied to a chat)</option>`,
		fmt.Sprintf(`<option value="%d">Gophers Club</option>`, groupChatID),
		fmt.Sprintf(`<option value="%d">Rustaceans</option>`, superChatID),
	)
	mustNotContain(t, body, itoa(auditPrivateChat), itoa(privateChatID), "Alice Smith", "Carol Private")

	selected := env.page("/audit?chat=" + itoa(groupChatID))
	mustContain(t, selected, fmt.Sprintf(`<option value="%d" selected>Gophers Club</option>`, groupChatID))
}

func TestAuditFilterBarHasAnApplyButtonAndNoAutoSubmit(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	body := env.page("/audit")

	mustContain(t, body, `<button type="submit" class="button-primary">Apply</button>`)
	mustNotContain(t, body, "data-autosubmit")
}

func TestAuditChatColumn(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionChatResetAll, Scope: audit.ScopeChat, ChatID: groupChatID, Detail: "overrides cleared: 2"})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionChatResetAll, Scope: audit.ScopeChat, ChatID: auditUnseenGroup})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionScheduleRemove, Scope: audit.ScopeChat, ChatID: auditPrivateChat, Target: "rem_9"})

	body := env.page("/audit")

	mustContain(t, body,
		fmt.Sprintf(`<a href="/chats/%d">Gophers Club</a>`, groupChatID), "overrides cleared: 2",
		"chat "+itoa(auditUnseenGroup), "Private chat", "rem_9",
	)
	mustNotContain(t, body, itoa(auditPrivateChat), "/chats/"+itoa(auditPrivateChat))
}

func TestAuditValuesAreShownAsTheSettingsPagesShowThem(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "show_reply_previews", OldValue: "false", NewValue: "true"})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionSettingClear, Scope: audit.ScopeGlobal, Target: "chat_model", OldValue: "some-model", NewValue: ""})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionChatOverrideSet, Scope: audit.ScopeChat, ChatID: groupChatID, Target: "language", NewValue: "fr"})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionChatOverrideClear, Scope: audit.ScopeChat, ChatID: groupChatID, Target: "language", OldValue: "fr"})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionPromptSet, Scope: audit.ScopeGlobal, Target: "chat", NewValue: audit.Summarize("secret prompt body")})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "retired_field", OldValue: "a", NewValue: "b"})
	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionBackupImport, Scope: audit.ScopeGlobal, Target: "configuration", Detail: "global fields changed: 3; snapshot holds 2 chats with overrides, 5 prompts, 4 allowlist entries"})

	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionProfileUpdate, Scope: audit.ScopeGlobal, Target: "custom:0a1b2c3d", OldValue: "Lively; react on, reply on; thresholds 0.35/0.45", NewValue: "Lively; react on, reply off; thresholds 0.35/0.45"})

	body := env.page("/audit")

	// A profile change is worded as such: never the stored ID, always the
	// summaries, and filterable by its own action.
	mustContain(t, body, "Interaction profile changed", "Interaction profile", "Lively; react on, reply off; thresholds 0.35/0.45")
	mustNotContain(t, body, "custom:0a1b2c3d")
	mustContain(t, env.page("/audit?action="+audit.ActionProfileUpdate), "Lively; react on, reply off")
	mustNotContain(t, env.page("/audit?action="+audit.ActionSettingSet), "Lively; react on, reply off")
	mustContain(t, body, "Interaction profile created", "Interaction profile deleted") // filter options

	mustContain(t, body,
		// A global bool shows as On/Off, the label is the setting's label.
		"Show reply previews", `<span class="audit-old">Off</span> &rarr; <span class="audit-new">On</span>`,
		// A cleared global setting is worded by DisplayValue.
		"Generation model", "some-model", "none selected",
		// An unset chat override reads "not set (inherited)", never an empty cell.
		`<span class="audit-old">not set (inherited)</span> &rarr; <span class="audit-new">fr</span>`,
		`<span class="audit-old">fr</span> &rarr; <span class="audit-new">not set (inherited)</span>`,
		// A prompt is its feature label and its fingerprint.
		"sha256:", "18 bytes, 1 lines", `<span class="audit-old">not set</span>`,
		// An unknown setting keeps its raw name and values.
		"retired_field", `<span class="audit-new">b</span>`,
		// Import counts say which are changed and which are the snapshot totals.
		"global fields changed: 3; snapshot holds 2 chats with overrides, 5 prompts, 4 allowlist entries",
	)
	mustNotContain(t, body, "secret prompt body")
}

func TestAuditPaginationUsesAKeysetAndStaysStable(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	for i := range 120 {
		env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "language", OldValue: fmt.Sprintf("old-%03d", i), NewValue: fmt.Sprintf("new-%03d", i)})
	}

	first := env.page("/audit")
	if got := auditRowCount(first); got != 50 {
		t.Fatalf("first page has %d rows, want 50", got)
	}

	mustContain(t, first, "new-119", "new-070", `rel="next"`)
	mustNotContain(t, first, "new-069", "&larr; Newest")

	olderHref := hrefOf(t, first, `rel="next"`)
	if !strings.HasPrefix(olderHref, "/audit?before=") {
		t.Fatalf("older link = %q", olderHref)
	}

	// New records arriving meanwhile do not shift the older page.
	for range 7 {
		env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "language", OldValue: "x", NewValue: "added-afterwards"})
	}

	second := env.page(olderHref)
	if got := auditRowCount(second); got != 50 {
		t.Fatalf("second page has %d rows, want 50", got)
	}

	mustContain(t, second, "new-069", "new-020", `&larr; Newest`)
	mustNotContain(t, second, "new-070", "added-afterwards")

	third := env.page(hrefOf(t, second, `rel="next"`))
	if got := auditRowCount(third); got != 20 {
		t.Fatalf("third page has %d rows, want 20", got)
	}

	mustContain(t, third, "new-019", "new-000")
	mustNotContain(t, third, `rel="next"`, "new-020")
}

func TestAuditPagingKeepsTheFilters(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	for range 60 {
		env.record(auditNamedAdmin, audit.SourceWeb, audit.Event{Action: audit.ActionSettingSet, Scope: audit.ScopeGlobal, Target: "language", OldValue: "a", NewValue: "b"})
	}

	body := env.page("/audit?admin=2&chat=global&action=setting.set")
	href := hrefOf(t, body, `rel="next"`)

	u, err := url.Parse(href)
	if err != nil {
		t.Fatalf("parse %q: %v", href, err)
	}

	q := u.Query()
	if q.Get("admin") != "2" || q.Get("chat") != "global" || q.Get("action") != "setting.set" || q.Get("before") == "" {
		t.Errorf("older link %q lost a filter", href)
	}

	older := env.page(href)
	if got := auditRowCount(older); got != 10 {
		t.Errorf("older page has %d rows, want 10", got)
	}

	// The link back to the newest page keeps the filters but drops the cursor.
	newest := hrefOf(t, older, "&larr; Newest")
	if strings.Contains(newest, "before=") || !strings.Contains(newest, "admin=2") {
		t.Errorf("newest link = %q", newest)
	}
}

func TestAuditEmptyStates(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)

	mustContain(t, env.page("/audit"), "Nothing has been recorded yet", "empty-state")
	mustContain(t, env.page("/audit?action=prompt.set"), "No record matches.")

	env.record(testAdminID, audit.SourceWeb, audit.Event{Action: audit.ActionStatsReset, Scope: audit.ScopeGlobal, Target: "tools"})

	// A cursor past the oldest record has nothing left, and says so.
	body := env.page("/audit?before=1")
	mustContain(t, body, "There are no older records.", "Newest")
}

func TestAuditPageIsReadOnly(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	body := env.page("/audit")

	mustNotContain(t, body, "<script>", "<style")

	rec := env.postForm("/audit", url.Values{})
	if rec.Code == 200 {
		t.Errorf("POST /audit = %d, want it refused", rec.Code)
	}
}

func TestAuditNavEntryAndRouteNeedTheLog(t *testing.T) {
	t.Parallel()

	with := (&Server{deps: Deps{AuditLog: &audit.Service{}}}).navItems()
	without := (&Server{}).navItems()

	if key, label, group := activeNav(with, "/audit"); key != "audit" || label != "Audit log" || group != "audit" {
		t.Errorf("activeNav(/audit) = %q, %q, %q", key, label, group)
	}

	if key, _, _ := activeNav(without, "/audit"); key != "" {
		t.Errorf("activeNav(/audit) without the log = %q, want none", key)
	}

	h := newHarness(t)

	rec := h.get("/audit", withCookies(h.signIn()))
	if rec.Code != 404 {
		t.Errorf("GET /audit without the log = %d, want 404", rec.Code)
	}

	env := newAuditEnv(t)
	mustContain(t, env.page("/status"), `href="/audit"`, "Audit log")
}

type failingAuditLog struct{}

func (failingAuditLog) List(context.Context, audit.Filter) ([]audit.Event, error) {
	return nil, fmt.Errorf("database said secret-detail-77")
}

func TestAuditListFailureShowsTheErrorPageWithoutTheCause(t *testing.T) {
	t.Parallel()

	env := newChatEnvWith(t, func(d *Deps) { d.AuditLog = failingAuditLog{} })

	rec := env.getPage("/audit")
	if rec.Code != 500 {
		t.Fatalf("GET /audit = %d, want 500", rec.Code)
	}

	mustNotContain(t, rec.Body.String(), "secret-detail-77")
}

func TestAuditViewerShowsStickerCatalogRecords(t *testing.T) {
	t.Parallel()

	env := newAuditEnv(t)
	labels := map[string]string{
		audit.ActionStickerImport:     "Sticker template imported",
		audit.ActionStickerSetEnable:  "Sticker set enabled",
		audit.ActionStickerSetDisable: "Sticker set disabled",
		audit.ActionStickerSetRemove:  "Sticker set removed",
	}
	for action := range labels {
		env.record(testAdminID, audit.SourceTelegram, audit.Event{Action: action, Scope: audit.ScopeGlobal, Target: "Kitsu", Detail: "stickers: 3"})
	}

	env.record(testAdminID, audit.SourceWeb, audit.Event{
		Action: audit.ActionStickerEntryUpdate, Scope: audit.ScopeGlobal, Target: "Kitsu/fox_wave",
		OldValue: "id none; description none; tags none", NewValue: "id fox_wave; description Waving fox; tags wave",
	})

	body := env.page("/audit")
	mustContain(t, body, `<optgroup label="Stickers">`, "<td>Sticker set Kitsu</td>", "sticker catalog edits",
		`<option value="sticker.entry.update">Sticker edited</option>`, "<td>Sticker Kitsu/fox_wave</td>",
		"id fox_wave; description Waving fox; tags wave")
	for action, label := range labels {
		mustContain(t, body, `<option value="`+action+`">`+label+`</option>`, "<td>"+label+"</td>")
	}
}
