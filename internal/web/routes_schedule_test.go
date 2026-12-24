package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/persistence/sqlite"
	"telegram-ollama-reply-bot/internal/reminders"
	"telegram-ollama-reply-bot/internal/state"
)

const (
	// Distinctive numbers, so that a leak into a page cannot hide in other
	// digits: a private chat (also its person's user ID), and a creator
	// the catalog does not know.
	schedPrivateID = int64(7300456)
	schedStrangeID = int64(9100123)
)

// scheduleEnv is a chat env whose schedule pages run over a real reminder
// service on its own SQLite store. The service is never started: the pages only
// read and change stored items.
type scheduleEnv struct {
	*settingsEnv

	store   *sqlite.Store
	service *reminders.Service
}

func newScheduleEnv(t *testing.T) *scheduleEnv {
	t.Helper()

	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "reminders.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open reminder store: %v", err)
	}

	t.Cleanup(func() { _ = store.Close() })

	service := reminders.NewService(store, nil, []int64{testAdminID}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	env := &scheduleEnv{store: store, service: service}
	env.settingsEnv = newChatEnvWith(t, func(d *Deps) { d.Schedule = service })

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := env.settingsEnv.service.RegisterChat(context.Background(), adminconfig.ChatCatalogEntry{
		ChatID: schedPrivateID, ChatType: "private", DisplayName: "Bob Builder", Username: "bob", FirstSeenAt: now, LastSeenAt: now,
	}); err != nil {
		t.Fatalf("register private chat: %v", err)
	}

	return env
}

// webNow is the web server's clock in these tests.
func (e *scheduleEnv) webNow() time.Time { return e.clock.now() }

func (e *scheduleEnv) add(r reminders.Reminder) {
	e.t.Helper()

	if r.State == "" {
		r.State = reminders.StateActive
	}

	if r.Schedule.Type == "" {
		r.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeOneShot}
	}

	if r.NextDueAt.IsZero() {
		r.NextDueAt = e.webNow().Add(time.Hour)
	}

	if r.CreatedAt.IsZero() {
		r.CreatedAt = e.webNow().Add(-48 * time.Hour)
		r.UpdatedAt = r.CreatedAt
	}

	if err := e.store.CreateReminder(context.Background(), r); err != nil {
		e.t.Fatalf("create reminder: %v", err)
	}
}

func (e *scheduleEnv) stored(id string) reminders.Reminder {
	e.t.Helper()

	r, ok, err := e.store.GetReminder(context.Background(), id)
	if err != nil || !ok {
		e.t.Fatalf("get reminder %s: %v %v", id, ok, err)
	}

	return r
}

func groupItem(id, text string) reminders.Reminder {
	return reminders.Reminder{ID: id, Scope: state.ConversationScope{ChatID: groupChatID}, CreatorUserID: schedStrangeID, Text: text}
}

func (e *scheduleEnv) page(path string) string {
	e.t.Helper()

	rec := e.getPage(path)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
	}

	return rec.Body.String()
}

// listsItem reports whether a list page links to the item's detail page, with
// or without the back parameter that carries the list's filter.
func listsItem(body, id string) bool {
	return strings.Contains(body, `href="/schedule/`+id+`"`) || strings.Contains(body, `href="/schedule/`+id+`?back=`)
}

func TestScheduleListShowsGroupItemsWithTrimmedText(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	long := strings.Repeat("water the plants ", 10)
	weekdays := reminders.WeekdayMask(0)
	weekdays.Add(time.Monday)

	env.add(reminders.Reminder{
		ID: "rem_a", Scope: state.ConversationScope{ChatID: groupChatID, TopicID: 7}, CreatorUserID: schedStrangeID, Text: long,
		Schedule:  reminders.Schedule{Type: reminders.ScheduleTypeWeekdays, Timezone: "Europe/Berlin", WeekdayMask: weekdays, TimeOfDayMinutes: 9 * 60},
		NextDueAt: time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC),
	})
	env.add(reminders.Reminder{
		ID: "rem_b", Scope: state.ConversationScope{ChatID: superChatID}, CreatorUserID: schedStrangeID, Text: "short",
		State: reminders.StatePaused,
	})

	body := env.page("/schedule")

	mustContain(t, body,
		"Gophers Club", `href="/chats/-1001000000001"`, "topic 7", "Rustaceans",
		"on Monday at 09:00 (Europe/Berlin)", "2026-01-05 08:00 UTC (2026-01-05 09:00 Europe/Berlin)",
		"Active", "pill--ok", "Paused", "pill--warn", "once", ">short<", `href="/schedule/rem_a"`,
		string([]rune(strings.Join(strings.Fields(long), " "))[:59])+"…",
	)
	mustNotContain(t, body, long, strings.TrimSpace(long))
}

func TestScheduleListMasksPrivateChatItems(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(reminders.Reminder{ID: "rem_p", Scope: state.ConversationScope{ChatID: schedPrivateID}, CreatorUserID: schedPrivateID, Text: "secret dentist visit"})
	env.add(groupItem("rem_g", "group standup"))

	body := env.page("/schedule")

	mustContain(t, body, "Private chat", "group standup", `href="/schedule/rem_p"`)
	mustNotContain(t, body, "secret dentist visit", "Bob Builder", "@bob", "7300456", "9100123", "/chats/7300456")
}

func TestScheduleListNeverPrintsUserOrPrivateChatIDs(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(reminders.Reminder{ID: "rem_p", Scope: state.ConversationScope{ChatID: schedPrivateID}, CreatorUserID: schedPrivateID, Text: "p"})
	env.add(groupItem("rem_g", "g"))

	for _, path := range []string{"/schedule", "/schedule?chat=" + itoa(schedPrivateID), "/schedule?chat=" + itoa(groupChatID) + "&status=active"} {
		mustNotContain(t, env.page(path), "7300456", "9100123")
	}
}

func TestScheduleListFilters(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_gactive", "gophers active"))
	env.add(reminders.Reminder{ID: "rem_gpaused", Scope: state.ConversationScope{ChatID: groupChatID}, Text: "gophers paused", State: reminders.StatePaused})
	env.add(reminders.Reminder{ID: "rem_ractive", Scope: state.ConversationScope{ChatID: superChatID}, Text: "rust active"})
	env.add(reminders.Reminder{ID: "rem_private", Scope: state.ConversationScope{ChatID: schedPrivateID}, Text: "mine"})
	env.add(reminders.Reminder{ID: "rem_removed", Scope: state.ConversationScope{ChatID: groupChatID}, Text: "gone", State: reminders.StateDone})

	for _, tc := range []struct {
		name, query string
		want, not   []string
	}{
		{"all", "", []string{"rem_gactive", "rem_gpaused", "rem_ractive", "rem_private"}, []string{"rem_removed"}},
		{"chat", "?chat=" + itoa(groupChatID), []string{"rem_gactive", "rem_gpaused"}, []string{"rem_ractive", "rem_private"}},
		{"status paused", "?status=paused", []string{"rem_gpaused"}, []string{"rem_gactive", "rem_ractive", "rem_private"}},
		{"status active", "?status=active", []string{"rem_gactive", "rem_ractive", "rem_private"}, []string{"rem_gpaused"}},
		{"both", "?chat=" + itoa(superChatID) + "&status=active", []string{"rem_ractive"}, []string{"rem_gactive", "rem_gpaused", "rem_private"}},
		{"private chat id is not a filter", "?chat=" + itoa(schedPrivateID), []string{"rem_gactive", "rem_private"}, nil},
		{"unknown status", "?status=bogus", []string{"rem_gactive", "rem_gpaused"}, nil},
		{"garbage chat", "?chat=abc", []string{"rem_gactive", "rem_ractive"}, nil},
		{"a group without items", "?chat=-5", []string{"rem_gactive", "rem_ractive"}, nil},
	} {
		body := env.page("/schedule" + tc.query)
		for _, want := range tc.want {
			if !listsItem(body, want) {
				t.Errorf("%s: list lacks %s", tc.name, want)
			}
		}

		for _, no := range tc.not {
			if listsItem(body, no) {
				t.Errorf("%s: list shows %s", tc.name, no)
			}
		}
	}
}

func TestScheduleChatFilterOffersGroupsWithItemsOnly(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_g", "g"))
	env.add(reminders.Reminder{ID: "rem_p", Scope: state.ConversationScope{ChatID: schedPrivateID}, Text: "p"})

	body := env.page("/schedule?chat=" + itoa(groupChatID))

	mustContain(t, body,
		`<option value="">All chats</option>`,
		`<option value="-1001000000001" selected>Gophers Club</option>`,
		`<button type="submit" class="button-primary">Apply</button>`,
	)
	// Rustaceans has no item and the private chat is never offered.
	mustNotContain(t, body, "Rustaceans", `value="7300456"`, "Alice Smith", "Bob Builder", "data-autosubmit")
}

func TestScheduleListPaging(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)

	for i := range 30 {
		item := groupItem(fmt.Sprintf("rem_%02d", i), fmt.Sprintf("item number %02d", i))
		item.NextDueAt = env.webNow().Add(time.Duration(i+1) * time.Minute)
		env.add(item)
	}

	first := env.page("/schedule?status=active")
	mustContain(t, first, "item number 00", "item number 24", "30 item(s), page 1 of 2", `rel="next"`, `href="/schedule?page=2&amp;status=active"`)
	mustNotContain(t, first, "item number 25", `rel="prev"`)

	second := env.page("/schedule?page=2&status=active")
	mustContain(t, second, "item number 25", "item number 29", "page 2 of 2", `rel="prev"`, `href="/schedule?page=1&amp;status=active"`)
	mustNotContain(t, second, "item number 24", `rel="next"`)

	// Out-of-range and junk pages clamp.
	mustContain(t, env.page("/schedule?page=99"), "page 2 of 2")
	mustContain(t, env.page("/schedule?page=-4"), "page 1 of 2")
	mustContain(t, env.page("/schedule?page=x"), "page 1 of 2")
}

func TestScheduleListEmptyStates(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)

	mustContain(t, env.page("/schedule"), "empty-state", "Nothing is scheduled")

	env.add(groupItem("rem_g", "g"))
	body := env.page("/schedule?status=paused")
	mustContain(t, body, "empty-state", "No scheduled item matches", `href="/schedule"`)
}

func TestScheduleDetailShowsEverythingForAGroupItem(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	text := "line one\nline two " + strings.Repeat("long ", 30)
	item := groupItem("rem_g", text)
	item.Scope.TopicID = 3
	item.CreatorUserID = privateChatID // Alice, known to the catalog
	item.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 2, Timezone: "Europe/Berlin"}
	item.NextDueAt = time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)
	item.LastDeliveredAt = time.Date(2026, 1, 3, 8, 0, 0, 0, time.UTC)
	env.add(item)

	body := env.page("/schedule/rem_g")

	mustContain(t, body,
		"Gophers Club", "topic 3", "Reminder", "Active", "Alice Smith", "every 2 day(s)", "Europe/Berlin",
		"2026-01-05 08:00 UTC (2026-01-05 09:00 Europe/Berlin)", "2026-01-03 08:00 UTC (2026-01-03 09:00 Europe/Berlin)",
		"2025-12-31 03:04 UTC", "line one\nline two", strings.TrimSpace(strings.Repeat("long ", 30)),
		`href="/schedule/rem_g/pause"`, `href="/schedule/rem_g/remove"`,
	)
	mustNotContain(t, body, `/schedule/rem_g/resume`, itoa(privateChatID))
}

func TestScheduleDetailNamesAnUnknownCreatorGenerically(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_g", "text"))

	body := env.page("/schedule/rem_g")
	mustContain(t, body, "Unknown user", "never")
	mustNotContain(t, body, "9100123")
}

func TestScheduleDetailOfAPrivateItemShowsTheFullTextButNoIDs(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(reminders.Reminder{ID: "rem_p", Scope: state.ConversationScope{ChatID: schedPrivateID}, CreatorUserID: schedPrivateID, Text: "secret dentist visit"})

	body := env.page("/schedule/rem_p")

	mustContain(t, body, "secret dentist visit", "Private chat with Bob Builder")
	mustNotContain(t, body, "7300456", `href="/chats/7`)
}

func TestScheduleDetailOffersResumeForAPausedItem(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	item := groupItem("rem_g", "text")
	item.State = reminders.StatePaused
	env.add(item)

	body := env.page("/schedule/rem_g")
	mustContain(t, body, "Paused", `href="/schedule/rem_g/resume"`, `href="/schedule/rem_g/remove"`)
	mustNotContain(t, body, `/schedule/rem_g/pause"`)
}

func TestScheduleUnknownItemIs404WithoutEchoingTheID(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	removed := groupItem("rem_gone", "x")
	removed.State = reminders.StateDone
	env.add(removed)

	const probe = "rem_probe_8f3a"

	for _, tc := range []struct {
		method, path string
	}{
		{"GET", "/schedule/" + probe},
		{"GET", "/schedule/" + probe + "/remove"},
		{"GET", "/schedule/" + probe + "/pause"},
		{"GET", "/schedule/" + probe + "/resume"},
		{"POST", "/schedule/" + probe + "/remove"},
		{"POST", "/schedule/" + probe + "/pause"},
		{"POST", "/schedule/" + probe + "/resume"},
		{"GET", "/schedule/rem_gone"},
	} {
		var rec *httpRecorder

		if tc.method == "GET" {
			rec = env.getPage(tc.path)
		} else {
			rec = env.postForm(tc.path, url.Values{"confirm": {"1"}})
		}

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", tc.method, tc.path, rec.Code)
		}

		mustNotContain(t, rec.Body.String(), probe, "rem_gone")
	}

	// An action word that does not exist is a 404 too, whoever the item is.
	env.add(groupItem("rem_g", "g"))

	if rec := env.getPage("/schedule/rem_g/explode"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown action = %d, want 404", rec.Code)
	}
}

func TestScheduleConfirmationPages(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_active", "water the plants"))
	paused := groupItem("rem_overdue", "overdue once")
	paused.State = reminders.StatePaused
	paused.NextDueAt = env.webNow().Add(-time.Hour)
	env.add(paused)
	future := groupItem("rem_future", "future once")
	future.State = reminders.StatePaused
	env.add(future)
	recurring := groupItem("rem_recurring", "every other day")
	recurring.State = reminders.StatePaused
	recurring.NextDueAt = env.webNow().Add(-48 * time.Hour)
	recurring.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 2, Timezone: "UTC"}
	env.add(recurring)
	env.add(reminders.Reminder{ID: "rem_private", Scope: state.ConversationScope{ChatID: schedPrivateID}, Text: "secret dentist visit"})

	remove := env.page("/schedule/rem_active/remove")
	mustContain(t, remove, "Remove this scheduled item?", "cannot be undone", "water the plants", "Gophers Club", `action="/schedule/rem_active/remove"`, `name="confirm" value="1"`, `name="csrf"`, "button-danger")

	pause := env.page("/schedule/rem_active/pause")
	mustContain(t, pause, "Pause this scheduled item?", "admin control over delivery", "creator can still remove or change it")
	mustNotContain(t, pause, "prevent", "cannot create", "locked")

	mustContain(t, env.page("/schedule/rem_overdue/resume"), "Resume this scheduled item?", "overdue", "delivered to the chat at once")
	mustContain(t, env.page("/schedule/rem_future/resume"), "delivered at its due time")
	recurringBody := env.page("/schedule/rem_recurring/resume")
	mustContain(t, recurringBody, "next occurrence", "skipped")
	mustNotContain(t, recurringBody, "at once")

	private := env.page("/schedule/rem_private/remove")
	mustContain(t, private, "Private chat")
	mustNotContain(t, private, "secret dentist visit", "Bob Builder", "7300456")
}

func TestScheduleConfirmationOfANoOpRedirectsWithAMessage(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_active", "a"))
	paused := groupItem("rem_paused", "p")
	paused.State = reminders.StatePaused
	env.add(paused)
	done := groupItem("rem_done", "d")
	done.State = reminders.StateDone
	env.add(done)

	for _, tc := range []struct{ path, want string }{
		{"/schedule/rem_active/resume", "already active"},
		{"/schedule/rem_paused/pause", "already paused"},
		{"/schedule/rem_done/remove", "already removed"},
		{"/schedule/rem_done/pause", "already removed"},
	} {
		rec := env.getPage(tc.path)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
			t.Fatalf("GET %s = %d -> %q, want a redirect to /schedule", tc.path, rec.Code, rec.Header().Get("Location"))
		}

		mustContain(t, env.page("/schedule"), tc.want)
	}
}

func TestSchedulePostWithoutConfirmChangesNothing(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_a", "a"))

	for _, action := range []string{"remove", "pause", "resume"} {
		for _, form := range []url.Values{{}, {"confirm": {"0"}}, {"confirm": {"yes"}}} {
			rec := env.postForm("/schedule/rem_a/"+action, form)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule/rem_a/"+action {
				t.Errorf("%s %v = %d -> %q, want a redirect to the confirmation", action, form, rec.Code, rec.Header().Get("Location"))
			}
		}
	}

	if got := env.stored("rem_a"); got.State != reminders.StateActive {
		t.Errorf("state after unconfirmed posts = %s, want active", got.State)
	}
}

func TestSchedulePauseResumeRemoveRoundTrip(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_a", "a"))
	due := env.stored("rem_a").NextDueAt
	confirm := url.Values{"confirm": {"1"}}

	rec := env.postForm("/schedule/rem_a/pause", confirm)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
		t.Fatalf("pause = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	if got := env.stored("rem_a"); got.State != reminders.StatePaused || !got.NextDueAt.Equal(due) {
		t.Fatalf("after pause: %+v", got)
	}

	mustContain(t, env.page("/schedule"), "Scheduled item paused.", "Paused")

	env.postForm("/schedule/rem_a/resume", confirm)

	if got := env.stored("rem_a"); got.State != reminders.StateActive {
		t.Fatalf("after resume: %+v", got)
	}

	mustContain(t, env.page("/schedule"), "Scheduled item resumed.")

	env.postForm("/schedule/rem_a/remove", confirm)

	if got := env.stored("rem_a"); got.State != reminders.StateDone {
		t.Fatalf("after remove: %+v", got)
	}

	body := env.page("/schedule")
	mustContain(t, body, "Scheduled item removed.", "Nothing is scheduled")
	mustNotContain(t, body, `href="/schedule/rem_a"`)
}

func TestScheduleNoOpActionsSayWhatTheyDid(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_active", "a"))
	paused := groupItem("rem_paused", "p")
	paused.State = reminders.StatePaused
	env.add(paused)
	done := groupItem("rem_done", "d")
	done.State = reminders.StateDone
	done.UpdatedAt = done.CreatedAt
	env.add(done)

	confirm := url.Values{"confirm": {"1"}}

	for _, tc := range []struct{ path, want string }{
		{"/schedule/rem_active/resume", "already active"},
		{"/schedule/rem_paused/pause", "already paused"},
		{"/schedule/rem_done/remove", "already removed"},
		{"/schedule/rem_done/pause", "already removed"},
		{"/schedule/rem_done/resume", "already removed"},
	} {
		before := env.stored(strings.Split(tc.path, "/")[2])

		rec := env.postForm(tc.path, confirm)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/schedule" {
			t.Fatalf("POST %s = %d -> %q", tc.path, rec.Code, rec.Header().Get("Location"))
		}

		mustContain(t, env.page("/schedule"), tc.want)

		if after := env.stored(before.ID); after != before {
			t.Errorf("%s changed the item: %+v -> %+v", tc.path, before, after)
		}
	}
}

func TestScheduleResumeSaysWhenAnOverdueOneShotIsDeliveredAtOnce(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	overdue := groupItem("rem_o", "o")
	overdue.State = reminders.StatePaused
	overdue.NextDueAt = env.webNow().Add(-time.Hour)
	env.add(overdue)

	recurring := groupItem("rem_r", "r")
	recurring.State = reminders.StatePaused
	recurring.Schedule = reminders.Schedule{Type: reminders.ScheduleTypeIntervalDays, IntervalValue: 1, Timezone: "UTC"}
	recurring.NextDueAt = env.webNow().Add(-72 * time.Hour)
	env.add(recurring)

	confirm := url.Values{"confirm": {"1"}}
	env.postForm("/schedule/rem_o/resume", confirm)
	mustContain(t, env.page("/schedule"), "delivered at once")

	if got := env.stored("rem_o"); got.State != reminders.StateActive || !got.NextDueAt.Equal(overdue.NextDueAt) {
		t.Errorf("overdue one-shot after resume = %+v", got)
	}

	env.postForm("/schedule/rem_r/resume", confirm)
	body := env.page("/schedule")
	mustContain(t, body, "Scheduled item resumed.")
	mustNotContain(t, body, "delivered at once")

	if got := env.stored("rem_r"); !got.NextDueAt.After(env.webNow()) {
		t.Errorf("recurring item resumed with a past due time: %s", got.NextDueAt)
	}
}

func TestSchedulePostsNeedTheCSRFTokenAndTheSameOrigin(t *testing.T) {
	t.Parallel()

	env := newScheduleEnv(t)
	env.add(groupItem("rem_a", "a"))

	// No CSRF token.
	rec := env.post("/schedule/rem_a/remove", url.Values{"confirm": {"1"}}, withCookies(env.session))
	if rec.Code != http.StatusForbidden {
		t.Errorf("POST without a CSRF token = %d, want 403", rec.Code)
	}

	// A wrong token.
	rec = env.post("/schedule/rem_a/remove", url.Values{"confirm": {"1"}, "csrf": {"wrong"}}, withCookies(env.session))
	if rec.Code != http.StatusForbidden {
		t.Errorf("POST with a wrong CSRF token = %d, want 403", rec.Code)
	}

	// A foreign origin with a valid token.
	rec = env.post("/schedule/rem_a/remove", url.Values{"confirm": {"1"}, "csrf": {env.csrf}}, withCookies(env.session), withHeader("Origin", "https://evil.example.test"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("POST from another origin = %d, want 403", rec.Code)
	}

	// Signed out: redirected to sign-in.
	rec = env.post("/schedule/rem_a/remove", url.Values{"confirm": {"1"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
		t.Errorf("POST without a session = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}

	if got := env.stored("rem_a"); got.State != reminders.StateActive {
		t.Errorf("a refused request changed the item: %+v", got)
	}

	for _, path := range []string{"/schedule", "/schedule/rem_a", "/schedule/rem_a/remove"} {
		if rec := env.get(path); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
			t.Errorf("GET %s without a session = %d -> %q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestScheduleNavEntryAndRoutesNeedTheDependency(t *testing.T) {
	t.Parallel()

	without := newChatEnv(t)
	body := without.getPage("/chats").Body.String()
	mustNotContain(t, body, `href="/schedule"`)

	for _, path := range []string{"/schedule", "/schedule/rem_a", "/schedule/rem_a/remove"} {
		if rec := without.getPage(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without ScheduleAdmin = %d, want 404", path, rec.Code)
		}
	}

	if rec := without.postForm("/schedule/rem_a/remove", url.Values{"confirm": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("POST without ScheduleAdmin = %d, want 404", rec.Code)
	}

	with := newScheduleEnv(t)
	body = with.page("/chats")
	mustContain(t, body, `<a href="/schedule">Schedule</a>`)

	// The entry sits in the Chats section, after Overrides, and its pages keep
	// that section active.
	list := with.page("/schedule")
	if i, j := strings.Index(list, `href="/chats/overrides"`), strings.Index(list, `<a href="/schedule" aria-current="page">Schedule</a>`); i < 0 || j < i {
		t.Errorf("Schedule is not marked current after Overrides in the Chats section (overrides %d, schedule %d)", i, j)
	}

	with.add(groupItem("rem_a", "a"))
	mustContain(t, with.page("/schedule/rem_a"), `aria-current="page">Schedule</a>`)
}
