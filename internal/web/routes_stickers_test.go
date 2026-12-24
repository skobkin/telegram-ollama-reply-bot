package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/stickers"
)

// memStickerStore serves a fixed catalog to a real sticker service. Writes are
// accepted and dropped: the service publishes the new state itself.
type memStickerStore struct {
	state      stickers.State
	replaceErr error
}

func (m *memStickerStore) LoadCatalog(context.Context) (stickers.State, error) { return m.state, nil }

func (m *memStickerStore) ReplaceSet(context.Context, *stickers.ImportPlan) error {
	return m.replaceErr
}

func (m *memStickerStore) SetEnabled(context.Context, string, bool, int64, time.Time) error {
	return nil
}

func (m *memStickerStore) DeleteSet(context.Context, string, int64) error { return nil }

// stickerFixtureSet adds a set to the state. Entries get their set, position,
// file ID and format.
func stickerFixtureSet(state *stickers.State, name, title string, enabled bool, entries ...stickers.Entry) {
	at := time.Date(2026, 11, 2, 10, 30, 0, 0, time.UTC)
	state.Sets = append(state.Sets, stickers.Set{Name: name, Title: title, Enabled: enabled, Revision: 1, SyncedAt: at, CreatedAt: at, UpdatedAt: at})
	for i, e := range entries {
		e.SetName, e.Position, e.FileID, e.Format = name, i+1, "file_id-secret-"+e.FileUniqueID, stickers.FormatStatic
		e.SyncedAt, e.UpdatedAt = at, at
		state.Entries = append(state.Entries, e)
	}
}

func fixtureSticker(unique, id, description string, tags ...string) stickers.Entry {
	return stickers.Entry{FileUniqueID: unique, SemanticID: id, Description: description, Tags: tags, Emoji: "🦊", Available: true, Enabled: true}
}

func newStickerService(t *testing.T, store stickers.Store) *stickers.Service {
	t.Helper()
	svc := stickers.NewService(store, nil, slog.New(slog.DiscardHandler))
	if err := svc.Load(context.Background()); err != nil {
		t.Fatalf("load stickers: %v", err)
	}

	return svc
}

// stickerState is a set "Foxes" with one sticker of every state, and the
// disabled set "Owls".
func stickerState() stickers.State {
	off := fixtureSticker("uq-off", "fox_off", "A sleeping fox")
	off.Enabled = false
	gone := fixtureSticker("uq-gone", "fox_gone", "A vanished fox")
	gone.Available = false
	var state stickers.State
	stickerFixtureSet(&state, "Foxes", "Kitsune pack", true,
		fixtureSticker("uq-wave", "fox_wave", "A fox <script>alert(1)</script> waving", "hello", "rock, paper"),
		fixtureSticker("uq-blank", "", ""),
		off, gone)
	stickerFixtureSet(&state, "Owls", "Owl pack", false, fixtureSticker("uq-owl", "owl_nod", "An owl"))

	return state
}

type stickerEnv struct {
	*settingsEnv

	stickers *stickers.Service
	store    *memStickerStore
	logs     *strings.Builder
}

func newStickerEnvWith(t *testing.T, state stickers.State, wrap func(*stickers.Service) StickerCatalog) *stickerEnv {
	t.Helper()
	store := &memStickerStore{state: state}
	svc := newStickerService(t, store)
	logs := &strings.Builder{}
	env := newSettingsEnv(t, func(d *Deps) {
		d.Stickers = svc
		if wrap != nil {
			d.Stickers = wrap(svc)
		}
		d.Logger = slog.New(slog.NewTextHandler(logs, nil))
	})

	return &stickerEnv{settingsEnv: env, stickers: svc, store: store, logs: logs}
}

func newStickerEnv(t *testing.T) *stickerEnv {
	t.Helper()

	return newStickerEnvWith(t, stickerState(), nil)
}

// entry reads one sticker of the Foxes set.
func (e *stickerEnv) entry(unique string) stickers.Entry {
	e.t.Helper()
	view, ok := e.stickers.SetView("Foxes")
	if ok {
		for _, entry := range view.Entries {
			if entry.FileUniqueID == unique {
				return entry
			}
		}
	}
	e.t.Fatalf("no sticker %s", unique)

	return stickers.Entry{}
}

// form is what a browser posts for the unchanged editor of a sticker of the
// Foxes set.
func (e *stickerEnv) form(unique string, edit func(url.Values)) url.Values {
	e.t.Helper()
	entry := e.entry(unique)
	form := url.Values{
		"semantic_id": {entry.SemanticID}, "description": {entry.Description},
		"tags": {strings.Join(entry.Tags, ", ")}, "version": {entry.Version()},
		"state": {"all"}, "page": {"1"},
	}
	if entry.Enabled {
		form.Set("enabled", "1")
	}
	if edit != nil {
		edit(form)
	}

	return form
}

func (e *stickerEnv) page(path string) string {
	e.t.Helper()
	rec := e.getPage(path)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d: %.300s", path, rec.Code, rec.Body.String())
	}

	return rec.Body.String()
}

const (
	foxesPath = "/global/stickers/Foxes"
	wavePath  = foxesPath + "/uq-wave"
)

func TestStickerPagesAndNavNeedTheCatalog(t *testing.T) {
	env := newSettingsEnv(t, nil)

	if strings.Contains(env.getPage("/status").Body.String(), `href="/global/stickers"`) {
		t.Errorf("the navigation offers Stickers without a catalog")
	}
	for _, path := range []string{"/global/stickers", foxesPath, wavePath} {
		if rec := env.getPage(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
	if rec := env.postForm(wavePath, url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("POST without a catalog = %d, want 404", rec.Code)
	}
}

func TestStickerNavEntryIsUnderSettingsAfterProfiles(t *testing.T) {
	env := newStickerEnv(t)

	for _, path := range []string{"/global/stickers", foxesPath, wavePath} {
		body := env.page(path)
		mustContain(t, body, `<a href="/global/stickers" aria-current="page">Stickers</a>`)
	}

	items := (&Server{deps: Deps{Stickers: env.stickers, Profiles: (*interactivity.Catalog)(nil)}}).navItems()
	var keys []string
	for _, it := range subNav(items, "settings") {
		keys = append(keys, it.Key)
	}
	if got := strings.Join(keys, " "); got != "global-settings global-prompts global-profiles global-stickers global-backup" {
		t.Errorf("settings entries = %s", got)
	}
}

func TestStickerSetList(t *testing.T) {
	env := newStickerEnv(t)
	body := env.page("/global/stickers")

	mustContain(t, body,
		`<a href="/global/stickers/Foxes">Kitsune pack</a>`, `<a href="/global/stickers/Owls">Owl pack</a>`,
		`<span class="pill pill--ok">Enabled</span>`, `<span class="pill pill--off">Disabled</span>`,
		"2 sets, 5 stickers", "1 active, 1 incomplete, 1 disabled, 1 no longer in Telegram",
		`<td class="num">1</td><td class="num">1</td><td class="num">1</td><td class="num">1</td><td class="num">4</td>`)
	mustNotContain(t, body, "file_id", "uq-wave")

	empty := newStickerEnvWith(t, stickers.State{}, nil).page("/global/stickers")
	mustContain(t, empty, "No sticker set yet", "Telegram admin menu", "Export YAML")
}

func TestStickerSetPageShowsStickersAndStates(t *testing.T) {
	env := newStickerEnv(t)
	body := env.page(foxesPath)

	mustContain(t, body,
		"Kitsune pack", `<a href="https://t.me/addstickers/Foxes" rel="noreferrer noopener">`,
		`method="get" action="/global/stickers/Foxes"`, `<button type="submit" class="button-primary">Apply</button>`,
		"fox_wave", "&lt;script&gt;alert(1)&lt;/script&gt;", "rock, paper", "🦊",
		`>Active</span>`, `>Incomplete</span>`, `>Disabled</span>`, `>Not in Telegram</span>`,
		`href="/global/stickers/Foxes/uq-wave"`,
		`aria-label="Edit sticker 1">Edit</a>`, `aria-label="View sticker 4">View</a>`)
	mustNotContain(t, body, `aria-label="Edit sticker 4"`)
	mustNotContain(t, body, "<script>alert", "data-autosubmit", "data-nojs-only", "file_id", "This set is disabled")

	owls := env.page("/global/stickers/Owls")
	mustContain(t, owls, "This set is disabled", "not offered to the model", ">Set disabled</span>")
	mustNotContain(t, owls, ">Active</span>")
}

func TestStickerSetPageFilters(t *testing.T) {
	env := newStickerEnv(t)
	all := []string{"fox_wave", "uq-blank", "fox_off", "fox_gone"}

	// want is the text only that sticker's row holds, unique its identity.
	for state, tc := range map[string]struct{ want, unique string }{
		"active": {"fox_wave", "uq-wave"}, "incomplete": {"uq-blank", "uq-blank"},
		"disabled": {"fox_off", "uq-off"}, "missing": {"fox_gone", "uq-gone"},
	} {
		body := env.page(foxesPath + "?state=" + state)
		mustContain(t, body, `<option value="`+state+`" selected>`, `href="/global/stickers/Foxes/`+tc.unique+`?state=`+state+`"`)
		for _, other := range all {
			if other != tc.want && strings.Contains(body, other) {
				t.Errorf("state=%s shows %s", state, other)
			}
		}
	}
	for _, query := range []string{"?state=bogus", "?page=bogus", "?page=-4", "?state=all"} {
		mustContain(t, env.page(foxesPath+query), all...)
	}
	mustContain(t, env.page("/global/stickers/Owls?state=active"), "No sticker matches")
}

func TestStickerSetPagePages(t *testing.T) {
	var state stickers.State
	entries := make([]stickers.Entry, 0, 120)
	for i := range 120 {
		entries = append(entries, fixtureSticker(fmt.Sprintf("u%03d", i), fmt.Sprintf("big_%03d", i), "d"))
	}
	stickerFixtureSet(&state, "Big", "Big pack", true, entries...)
	env := newStickerEnvWith(t, state, nil)

	first := env.page("/global/stickers/Big")
	mustContain(t, first, "big_000", "big_049", "120 sticker(s), page 1 of 3", `href="/global/stickers/Big?page=2" rel="next"`)
	mustNotContain(t, first, "big_050", `rel="prev"`)

	third := env.page("/global/stickers/Big?page=3&state=active")
	mustContain(t, third, "big_100", "big_119", `href="/global/stickers/Big?page=2&amp;state=active" rel="prev"`,
		`href="/global/stickers/Big/u100?page=3&amp;state=active"`)
	mustNotContain(t, third, "big_099", `rel="next"`)

	// Past the end shows the last page.
	mustContain(t, env.page("/global/stickers/Big?page=99"), "page 3 of 3")
}

func TestStickerUnknownSetAndStickerAre404WithoutEcho(t *testing.T) {
	env := newStickerEnv(t)

	for _, path := range []string{
		"/global/stickers/Zzqxset", foxesPath + "/zzqxsticker", "/global/stickers/Zzqxset/uq-wave",
		foxesPath + "/uq-owl",
	} {
		rec := env.getPage(path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
		mustNotContain(t, strings.ToLower(rec.Body.String()), "zzqx")
		if rec := env.postForm(path, env.form("uq-wave", nil)); strings.Count(path, "/") == 4 && rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestStickerEditorShowsValuesRulesAndTheWayBack(t *testing.T) {
	env := newStickerEnv(t)
	entry := env.entry("uq-wave")
	body := env.page(wavePath + "?state=active&page=1")

	mustContain(t, body,
		`action="/global/stickers/Foxes/uq-wave"`, `name="semantic_id" value="fox_wave"`,
		`name="tags" value="hello, rock, paper"`, `name="version" value="`+entry.Version()+`"`,
		`name="state" value="active"`, `name="page" value="1"`, `name="enabled" value="1" checked`,
		`<a href="/global/stickers/Foxes?state=active">Cancel</a>`,
		"3 to 48", "240 characters", "16 tags", "32 characters", "&lt;script&gt;", "Commas always separate tags")
	for _, field := range []string{"sticker-id", "sticker-description", "sticker-tags", "sticker-enabled"} {
		mustContain(t, body, `aria-describedby="`+field+`-help"`, `id="`+field+`-help"`)
	}
	mustNotContain(t, body, "file_id", "<script>alert")

	bad := env.page(wavePath + "?state=bogus&page=x")
	mustContain(t, bad, `name="state" value="all"`, `name="page" value="1"`, `<a href="/global/stickers/Foxes">Cancel</a>`)
}

func TestStickerNoLongerInTelegramIsReadOnly(t *testing.T) {
	env := newStickerEnv(t)
	body := env.page(foxesPath + "/uq-gone")

	mustContain(t, body, "no longer in Telegram", "fox_gone", "A vanished fox", "forget")
	mustNotContain(t, body, `name="semantic_id"`, `name="version"`)

	rec := env.postForm(foxesPath+"/uq-gone", env.form("uq-gone", func(f url.Values) { f.Set("description", "new") }))
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST = %d, want 409", rec.Code)
	}
	mustContain(t, rec.Body.String(), "no longer in Telegram")
	if env.entry("uq-gone").Description != "A vanished fox" {
		t.Errorf("an unavailable sticker was changed")
	}
	mustContain(t, env.logs.String(), "outcome=unavailable")
	mustNotContain(t, env.logs.String(), "outcome=conflict")
}

func TestStickerSaveRedirectsBackToTheList(t *testing.T) {
	env := newStickerEnv(t)

	rec := env.postForm(wavePath, env.form("uq-wave", func(f url.Values) {
		f.Set("semantic_id", " fox_hello ")
		f.Set("description", "Waving fox")
		f.Set("tags", " wave, , hi ,")
		f.Del("enabled")
		f.Set("state", "active")
	}))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != foxesPath+"?state=active" {
		t.Fatalf("save = %d, Location %q: %.300s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	got := env.entry("uq-wave")
	if got.SemanticID != "fox_hello" || got.Description != "Waving fox" || strings.Join(got.Tags, "|") != "wave|hi" || got.Enabled {
		t.Fatalf("entry = %+v", got)
	}
	mustContain(t, env.page(foxesPath), "Sticker saved.")

	logged := env.logs.String()
	mustContain(t, logged, "set=Foxes", "outcome=saved")
	mustNotContain(t, logged, "Waving fox", "fox_hello", "uq-wave", fmt.Sprint(testAdminID))
}

func TestStickerSaveWithoutChangesSaysSo(t *testing.T) {
	env := newStickerEnv(t)
	before := env.entry("uq-wave")

	// The stored tag "rock, paper" holds a comma: an untouched input keeps it.
	rec := env.postForm(wavePath, env.form("uq-wave", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != foxesPath {
		t.Fatalf("save = %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := env.entry("uq-wave"); got.Version() != before.Version() {
		t.Fatalf("entry changed: %+v", got)
	}
	mustContain(t, env.page(foxesPath), "Nothing changed.")

	// Editing another field keeps the tags too.
	env.postForm(wavePath, env.form("uq-wave", func(f url.Values) { f.Set("description", "Other") }))
	if got := env.entry("uq-wave"); len(got.Tags) != 2 || got.Tags[1] != "rock, paper" {
		t.Fatalf("tags = %q", got.Tags)
	}
}

func TestStickerSaveRefusedKeepsInput(t *testing.T) {
	env := newStickerEnv(t)
	before := env.entry("uq-wave")

	for _, tc := range []struct{ id, message string }{
		{"Bad <ID>", "The semantic ID needs 3 to 48 characters: lowercase letters, digits and underscores, starting with a letter."},
		{"owl_nod", "already used by a sticker in set Owls"},
	} {
		rec := env.postForm(wavePath, env.form("uq-wave", func(f url.Values) {
			f.Set("semantic_id", tc.id)
			f.Set("description", "typed text")
			f.Set("tags", "one, two")
			f.Del("enabled")
		}))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: save = %d, want 422", tc.id, rec.Code)
		}
		body := rec.Body.String()
		mustContain(t, body, tc.message, "typed text", `value="one, two"`, `name="version" value="`+before.Version()+`"`)
		mustNotContain(t, body, `value="1" checked`, "uq-owl", "<ID>", "[a-z]")
		if env.entry("uq-wave").Version() != before.Version() {
			t.Fatalf("a refused save changed the sticker")
		}
	}
}

func TestStickerSaveStaleShowsCurrentValues(t *testing.T) {
	env := newStickerEnv(t)
	stale := env.form("uq-wave", func(f url.Values) { f.Set("description", "my stale text") })
	env.postForm(wavePath, env.form("uq-wave", func(f url.Values) { f.Set("description", "saved first") }))

	rec := env.postForm(wavePath, stale)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale save = %d, want 409", rec.Code)
	}
	body := rec.Body.String()
	mustContain(t, body, "changed after you opened it", "saved first", `name="version" value="`+env.entry("uq-wave").Version()+`"`)
	mustNotContain(t, body, "my stale text")

	// A change to another sticker does not get in the way.
	mine := env.form("uq-wave", func(f url.Values) { f.Set("description", "mine") })
	env.postForm(foxesPath+"/uq-off", env.form("uq-off", func(f url.Values) { f.Set("description", "neighbour") }))
	if rec := env.postForm(wavePath, mine); rec.Code != http.StatusSeeOther {
		t.Fatalf("save after a neighbour's edit = %d", rec.Code)
	}
}

// refusingStickers is a catalog whose edits fail with err.
type refusingStickers struct {
	*stickers.Service

	err error
}

func (r refusingStickers) UpdateEntry(context.Context, string, string, stickers.EntryEdit, string, int64) (stickers.Entry, error) {
	return stickers.Entry{}, r.err
}

func TestStickerSaveBusyAndGone(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		want   string
	}{
		{stickers.ErrBusy, http.StatusConflict, "Try again"},
		{stickers.ErrUnknownSet, http.StatusNotFound, "no such sticker"},
		{stickers.ErrUnknownSticker, http.StatusNotFound, "no such sticker"},
		{errors.New("disk on fire"), http.StatusInternalServerError, "Something went wrong"},
	} {
		env := newStickerEnvWith(t, stickerState(), func(s *stickers.Service) StickerCatalog { return refusingStickers{s, tc.err} })
		rec := env.postForm(wavePath, env.form("uq-wave", func(f url.Values) { f.Set("description", "typed text") }))
		if rec.Code != tc.status {
			t.Errorf("%v: status = %d, want %d", tc.err, rec.Code, tc.status)
		}
		mustContain(t, rec.Body.String(), tc.want)
		if errors.Is(tc.err, stickers.ErrBusy) {
			mustContain(t, rec.Body.String(), "typed text")
		}
		mustNotContain(t, env.logs.String(), "typed text", "uq-wave")
		if tc.status == http.StatusInternalServerError {
			mustContain(t, env.logs.String(), "outcome=failed", `error="disk on fire"`)
		}
	}
}

func TestStickerSaveNeedsCSRF(t *testing.T) {
	env := newStickerEnv(t)
	form := env.form("uq-wave", func(f url.Values) { f.Set("description", "forged") })

	if rec := env.post(wavePath, form, withCookies(env.session)); rec.Code != http.StatusForbidden {
		t.Fatalf("POST without a token = %d, want 403", rec.Code)
	}
	if env.entry("uq-wave").Description == "forged" {
		t.Fatalf("the sticker was changed")
	}
}

func TestStickerPagesNeverShowAdminOrFileIDs(t *testing.T) {
	env := newStickerEnv(t)

	for _, path := range []string{"/global/stickers", foxesPath, wavePath, foxesPath + "/uq-gone"} {
		mustNotContain(t, env.page(path), "file_id", fmt.Sprint(testAdminID))
	}
}
