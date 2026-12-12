package web

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/reminders"
)

func TestActiveNavSchedule(t *testing.T) {
	t.Parallel()

	with := (&Server{deps: Deps{Schedule: &reminders.Service{}}}).navItems()
	without := (&Server{}).navItems()

	for _, path := range []string{"/schedule", "/schedule/rem_1", "/schedule/rem_1/remove"} {
		if key, label, group := activeNav(with, path); key != "chats-schedule" || label != "Schedule" || group != "chats" {
			t.Errorf("activeNav(%q) = %q, %q, %q; want chats-schedule, Schedule, chats", path, key, label, group)
		}

		if key, _, _ := activeNav(without, path); key != "" {
			t.Errorf("activeNav(%q) without the schedule = %q, want none", path, key)
		}
	}

	if key, _, _ := activeNav(with, "/scheduled"); key != "" {
		t.Errorf("activeNav(/scheduled) = %q, want none", key)
	}
}

func TestActiveNav(t *testing.T) {
	t.Parallel()

	items := (&Server{}).navItems()

	for _, tc := range []struct {
		path, key, label, group string
	}{
		{"/status", "status", "Status", "status"},
		{"/global/settings", "global-settings", "Global settings", "settings"},
		{"/global/prompts", "global-prompts", "Prompts", "settings"},
		{"/global/prompts/foo", "global-prompts", "Prompts", "settings"},
		{"/global/backup", "global-backup", "Backup", "settings"},
		{"/global/backup/import", "global-backup", "Backup", "settings"},
		{"/chats", "chats-list", "List", "chats"},
		{"/chats/5", "chats-list", "List", "chats"},
		{"/chats/5/settings", "chats-list", "List", "chats"},
		{"/chats/overrides", "chats-overrides", "Overrides", "chats"},
		{"/access", "access", "Access", "access"},
		{"/access/allowlist", "access", "Access", "access"},
		{"/statistics", "statistics", "Statistics", "statistics"},
		{"/statistics/tools/x", "statistics", "Statistics", "statistics"},
		{"/chatsx", "", "", ""},
		{"/global", "", "", ""},
		{"/nowhere", "", "", ""},
	} {
		key, label, group := activeNav(items, tc.path)
		if key != tc.key || label != tc.label || group != tc.group {
			t.Errorf("activeNav(%q) = %q, %q, %q; want %q, %q, %q", tc.path, key, label, group, tc.key, tc.label, tc.group)
		}
	}
}

func TestNavSectionLinksToItsFirstChild(t *testing.T) {
	t.Parallel()

	hrefs := map[string]string{}
	for _, it := range (&Server{}).navItems() {
		hrefs[it.Key] = it.Href
	}

	for key, want := range map[string]string{
		"status": "/status", "settings": "/global/settings", "chats": "/chats", "access": "/access", "statistics": "/statistics",
	} {
		if hrefs[key] != want {
			t.Errorf("section %q links to %q, want %q", key, hrefs[key], want)
		}
	}
}

// A section with children takes its link from the first child; an Href set on
// the section itself is overwritten only when empty and never matches a path.
func TestSectionOwnHrefNeverMatches(t *testing.T) {
	t.Parallel()

	items := buildNav([]NavItem{
		{Key: "a", Label: "A", Href: "/own", Children: []NavItem{{Key: "a1", Label: "A1", Href: "/a1"}}},
		{Key: "b", Label: "B", Children: []NavItem{{Key: "b1", Label: "B1", Href: "/b1"}}},
	})

	if items[0].Href != "/own" || items[1].Href != "/b1" {
		t.Errorf("section links = %q, %q; want /own, /b1", items[0].Href, items[1].Href)
	}

	if key, _, group := activeNav(items, "/own"); key != "" || group != "" {
		t.Errorf("activeNav(/own) = %q, %q; a section's own Href must not match", key, group)
	}

	if key, _, group := activeNav(items, "/b1"); key != "b1" || group != "b" {
		t.Errorf("activeNav(/b1) = %q, %q; want b1, b", key, group)
	}
}

func TestSubNav(t *testing.T) {
	t.Parallel()

	items := (&Server{}).navItems()

	if got := subNav(items, "chats"); len(got) != 2 || got[0].Key != "chats-list" || got[1].Key != "chats-overrides" {
		t.Errorf("subNav(chats) = %+v", got)
	}

	for _, group := range []string{"status", "access", "statistics", "", "unknown"} {
		if got := subNav(items, group); len(got) != 0 {
			t.Errorf("subNav(%q) = %+v, want none", group, got)
		}
	}
}

// navRows returns the HTML of the primary and the secondary navigation row of
// a rendered page; secondary is empty when the page has no such row.
func navRows(t *testing.T, body string) (primary, secondary string) {
	t.Helper()

	cut := func(open string) string {
		start := strings.Index(body, open)
		if start < 0 {
			return ""
		}

		end := strings.Index(body[start:], "</ul>")
		if end < 0 {
			t.Fatalf("unterminated %s row", open)
		}

		return body[start : start+end]
	}

	return cut(`<ul class="nav">`), cut(`<ul class="subnav">`)
}

func TestNavigationRowsPerPath(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	session := h.signIn()

	// Probes under real nav entries, so they do not collide with real pages.
	paths := []string{
		"/chats/777/probe", "/chats/overrides/probe", "/statistics/tools/x/probe",
		"/global/prompts/foo/probe", "/global/settings/probe", "/access/probe", "/status/probe",
	}
	for _, p := range paths {
		h.srv.handle("GET "+p, func(w http.ResponseWriter, r *http.Request) {
			h.srv.page(w, r, "status", statusView{AppName: "x", Version: "y"})
		})
	}

	for _, tc := range []struct {
		path string
		// primary is the label marked in the primary row and primaryCurrent
		// its aria-current value ("page" when the entry's own link is this
		// page, "true" when another page of the section is); secondary the
		// label marked in the secondary row, empty when the row is absent.
		primary, primaryCurrent, secondary string
	}{
		{"/chats/777/probe", "Chats", "page", "List"},
		{"/chats/overrides/probe", "Chats", "true", "Overrides"},
		{"/statistics/tools/x/probe", "Statistics", "page", ""},
		{"/global/prompts/foo/probe", "Settings", "true", "Prompts"},
		{"/global/settings/probe", "Settings", "page", "Global settings"},
		{"/access/probe", "Access", "page", ""},
		{"/status/probe", "Status", "page", ""},
	} {
		body := h.get(tc.path, withCookies(session)).Body.String()
		primary, secondary := navRows(t, body)

		if got := strings.Count(primary, `aria-current=`); got != 1 {
			t.Errorf("%s: primary row has %d aria-current, want 1: %s", tc.path, got, primary)
		}

		if !strings.Contains(primary, `aria-current="`+tc.primaryCurrent+`">`+tc.primary+`</a>`) {
			t.Errorf("%s: primary row does not mark %q as %q: %s", tc.path, tc.primary, tc.primaryCurrent, primary)
		}

		if tc.secondary == "" {
			if secondary != "" {
				t.Errorf("%s: unexpected secondary row: %s", tc.path, secondary)
			}

			continue
		}

		if got := strings.Count(secondary, `aria-current="page"`); got != 1 {
			t.Errorf("%s: secondary row has %d aria-current, want 1: %s", tc.path, got, secondary)
		}

		if !strings.Contains(secondary, `aria-current="page">`+tc.secondary+`</a>`) {
			t.Errorf("%s: secondary row does not mark %q: %s", tc.path, tc.secondary, secondary)
		}
	}
}

func TestChatsSecondaryRowListsBothChildren(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.srv.handle("GET /chats/777/probe", func(w http.ResponseWriter, r *http.Request) {
		h.srv.page(w, r, "status", statusView{AppName: "x", Version: "y"})
	})

	_, secondary := navRows(t, h.get("/chats/777/probe", withCookies(h.signIn())).Body.String())

	for _, want := range []string{`href="/chats"`, `href="/chats/overrides"`, ">List</a>", ">Overrides</a>"} {
		if !strings.Contains(secondary, want) {
			t.Errorf("secondary row lacks %q: %s", want, secondary)
		}
	}
}

// Signed-out pages (the sign-in page) show no navigation at all.
func TestNavigationHiddenBeforeSignIn(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	body := h.get("/auth/login").Body.String()

	if strings.Contains(body, `class="nav"`) || strings.Contains(body, `class="subnav`) {
		t.Errorf("sign-in page shows the navigation: %s", body)
	}
}

// A tag or a danger button defined twice with different values was the bug
// that prompted the clean-up: each selector is defined once.
func TestStylesheetDefinesSharedSelectorsOnce(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("ui/static/app.css")
	if err != nil {
		t.Fatal(err)
	}

	for _, selector := range []string{".tag {", ".button-danger {", ".pill {", ".scroll-x {", ".table {"} {
		if got := strings.Count(string(css), "\n"+selector); got != 1 {
			t.Errorf("%q is defined %d times at the start of a rule, want 1", selector, got)
		}
	}

	for _, gone := range []string{".table-wrap", ".chart-wrap", ".table-scroll"} {
		if strings.Contains(string(css), gone) {
			t.Errorf("stylesheet still defines %s; use .scroll-x", gone)
		}
	}
}

// The table variants of the stylesheet exist, and the sorted column is not
// marked by --accent alone (below 4.5:1 on the tinted header in light mode).
func TestStylesheetTableVariants(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("ui/static/app.css")
	if err != nil {
		t.Fatal(err)
	}

	css := string(raw)

	for _, want := range []string{".table--sticky-first tbody th:first-child", ".table--dense th", ".folded summary", ".table thead th.num { white-space: normal"} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet lacks %q", want)
		}
	}

	if strings.Contains(css, ".stats-table th[aria-sort] { color: var(--accent)") {
		t.Error("the sorted header is marked by --accent again")
	}

	if !strings.Contains(css, ".stats-table th[aria-sort] a.sort { text-decoration: underline") {
		t.Error("the sorted header has no underline marker")
	}

	// The minimum column width belongs to the sticky variant only, the sticky
	// cells draw their row separator as a shadow, and the sort arrow stays on
	// the line of the last header word.
	if strings.Contains(css, "\n.table thead th:not(:first-child)") {
		t.Error("the minimum header width applies to every table again")
	}

	for _, want := range []string{".table--sticky-first thead th:not(:first-child) { min-width", "inset 0 -1px 0 var(--border)", ".stats-table th a.sort > span { white-space: nowrap"} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet lacks %q", want)
		}
	}
}

// Every numbered section heading of the stylesheet is in the header index, and
// the rules the review found missing or unscoped stay fixed.
func TestStylesheetIndexAndScopedRules(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("ui/static/app.css")
	if err != nil {
		t.Fatal(err)
	}

	css := string(raw)
	header, _, _ := strings.Cut(css, "*/")

	for _, match := range regexp.MustCompile(`(?m)^/\* ===== (\d+)\. ([^=(]+?)\s*(?:\(|=====)`).FindAllStringSubmatch(css, -1) {
		if want := match[1] + ". " + strings.Fields(match[2])[0]; !strings.Contains(header, want) {
			t.Errorf("section %q is not in the header index", match[0])
		}
	}

	for _, gone := range []string{".page--narrow", "\n.swatch-ignore", "\n.swatch-react", "\n.swatch-reply"} {
		if strings.Contains(css, gone) {
			t.Errorf("stylesheet still has %q at the start of a rule or unused", gone)
		}
	}

	for _, want := range []string{
		".band-legend .swatch {",
		"minmax(min(30rem, 100%), 1fr)",
		`.toc-item a[aria-current="true"] { color: var(--text)`,
		"@media (forced-colors: active)",
		".segmented-option input:checked + span { outline: 2px solid Highlight",
		`.nav a[aria-current="true"]`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet lacks %q", want)
		}
	}
}
