package web

import (
	"net/http"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

func TestSplitTitle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		title, icon, label string
	}{
		{"👤 Persona", "👤", "Persona"},
		{"⚙ General", "⚙", "General"},
		{"⚙️ System", "⚙️", "System"},
		{"💬 Replies & history", "💬", "Replies & history"},
		{"Replies & history", "", "Replies & history"},
		{"Plain", "", "Plain"},
		{"", "", ""},
		{"👤", "", "👤"},
		{"👤 ", "", "👤 "},
		{"1 Step", "", "1 Step"},
		{"- Dash", "", "- Dash"},
	}

	for _, tc := range tests {
		icon, label := splitTitle(tc.title)
		if icon != tc.icon || label != tc.label {
			t.Errorf("splitTitle(%q) = (%q, %q), want (%q, %q)", tc.title, icon, label, tc.icon, tc.label)
		}
	}
}

func TestSectionViewIconAndLabelFollowTheTitle(t *testing.T) {
	t.Parallel()

	for _, sv := range buildSectionsFor(newSettingsEnv(t, nil)) {
		icon, label := splitTitle(sv.Section.Title)
		if sv.Icon() != icon || sv.Label() != label {
			t.Errorf("section %s: Icon/Label = (%q, %q), want (%q, %q)", sv.Section.Code, sv.Icon(), sv.Label(), icon, label)
		}

		if icon != "" && strings.HasPrefix(label, icon) {
			t.Errorf("section %s: label %q still has the emoji", sv.Section.Code, label)
		}
	}
}

// tocLists parses a settings page and returns the lists of the table of
// contents (the narrow and the wide copy) and the set of element IDs.
func tocLists(t *testing.T, body string) (lists []*xhtml.Node, ids map[string]bool) {
	t.Helper()

	doc, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse page: %v", err)
	}

	ids = map[string]bool{}

	walk(doc, func(n *xhtml.Node) {
		if n.Type != xhtml.ElementNode {
			return
		}

		if id := attr(n, "id"); id != "" {
			ids[id] = true
		}

		if n.Data == "ul" && attr(n, "class") == "toc-list" {
			lists = append(lists, n)
		}
	})

	return lists, ids
}

func assertTOC(t *testing.T, body string, wantSections []sectionView) {
	t.Helper()

	lists, ids := tocLists(t, body)
	if len(lists) != 2 {
		t.Fatalf("got %d toc lists, want 2 (narrow and wide)", len(lists))
	}

	for _, list := range lists {
		var items []*xhtml.Node

		for c := list.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.ElementNode && c.Data == "li" {
				items = append(items, c)
			}
		}

		if len(items) != len(wantSections) {
			t.Fatalf("toc has %d entries, want %d", len(items), len(wantSections))
		}

		for i, li := range items {
			sv := wantSections[i]
			class := attr(li, "class")

			if sv.Hub {
				if class != "toc-group" || hasLink(li) {
					t.Errorf("hub %s is not a plain group label: class %q", sv.Section.Code, class)
				}

				if !strings.Contains(textOf(li), sv.Label()) {
					t.Errorf("hub label %q missing from %q", sv.Label(), textOf(li))
				}

				continue
			}

			wantClass := "toc-item"
			if sv.Child() {
				wantClass += " toc-item--child"
			}

			if class != wantClass {
				t.Errorf("section %s: class %q, want %q", sv.Section.Code, class, wantClass)
			}

			var link *xhtml.Node

			walk(li, func(n *xhtml.Node) {
				if n.Type == xhtml.ElementNode && n.Data == "a" {
					link = n
				}
			})

			if link == nil {
				t.Errorf("section %s has no link", sv.Section.Code)

				continue
			}

			href := attr(link, "href")
			if href != "#"+sv.Anchor() || !ids[strings.TrimPrefix(href, "#")] {
				t.Errorf("section %s links to %q, which is not a section on the page", sv.Section.Code, href)
			}

			if got := strings.TrimSpace(textOf(link)); !strings.HasSuffix(got, sv.Label()) {
				t.Errorf("link text %q does not end with the label %q", got, sv.Label())
			}

			if sv.Icon() != "" {
				found := false

				walk(link, func(n *xhtml.Node) {
					if n.Type == xhtml.ElementNode && n.Data == "span" && attr(n, "aria-hidden") == "true" && textOf(n) == sv.Icon() {
						found = true
					}
				})

				if !found {
					t.Errorf("section %s: emoji %q is not in an aria-hidden span", sv.Section.Code, sv.Icon())
				}
			}
		}
	}
}

func hasLink(n *xhtml.Node) bool {
	found := false

	walk(n, func(c *xhtml.Node) {
		if c.Type == xhtml.ElementNode && c.Data == "a" {
			found = true
		}
	})

	return found
}

func TestGlobalSettingsPageHasATableOfContents(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)

	rec := env.settingsPage()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	sections := buildSectionsFor(env)

	var hubs, children int

	for _, sv := range sections {
		if sv.Hub {
			hubs++
		}

		if sv.Child() {
			children++
		}
	}

	if hubs == 0 || children == 0 {
		t.Fatalf("global catalogue has %d hubs and %d children; the nesting is not exercised", hubs, children)
	}

	assertTOC(t, rec.Body.String(), sections)

	body := rec.Body.String()
	for _, want := range []string{`class="page--toc"`, `class="toc"`, `aria-label="On this page"`, `<summary>Sections</summary>`, `class="page-body"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}

	if strings.Contains(body, `class="anchors"`) {
		t.Error("the old anchor strip is still rendered")
	}
}

func TestChatSettingsPageHasATableOfContents(t *testing.T) {
	t.Parallel()

	env := newChatEnv(t)

	rec := env.getPage(groupSettings)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	assertTOC(t, rec.Body.String(), buildSections(false, chatValues(nil), env.global(), adminconfig.Deployment{}))
}
