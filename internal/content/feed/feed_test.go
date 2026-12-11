package feed

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/charmap"
)

const rss2 = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
<title>Example &amp; Blog</title>
<link>https://example.com/</link>
<item><title>Old</title><link>https://example.com/old</link><pubDate>Mon, 01 Jan 2024 10:00:00 +0000</pubDate><description>old text</description></item>
<item><title>Undated</title><link>https://example.com/undated</link><description>no date</description></item>
<item><title>New</title><link>/new?id=1#frag</link><pubDate>Wed, 03 Jan 2024 12:00:00 +0200</pubDate>
<description><![CDATA[<p>Hello &amp; <b>world</b><script>alert(1)</script><br>line two</p>]]></description></item>
<item><title>Guid only</title><guid isPermaLink="true">https://example.com/guid</guid><pubDate>Tue, 02 Jan 2024 08:00:00 GMT</pubDate></item>
<item><title>Bad link</title><link>javascript:alert(1)</link><pubDate>Tue, 02 Jan 2024 09:00:00 GMT</pubDate></item>
</channel></rss>`

func TestParseRSS2OrdersNewestFirstAndCleansItems(t *testing.T) {
	t.Parallel()

	got, err := Parse([]byte(rss2), Options{BaseURL: "https://example.com/feed.xml", MaxTitleRunes: 100, MaxSummaryRunes: 300})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Title != "Example & Blog" {
		t.Fatalf("title = %q", got.Title)
	}

	var titles []string
	for _, item := range got.Items {
		titles = append(titles, item.Title)
	}
	// Dated newest first, the undated entry last.
	if want := "New|Bad link|Guid only|Old|Undated"; strings.Join(titles, "|") != want {
		t.Fatalf("order = %v, want %s", titles, want)
	}

	newest := got.Items[0]
	if newest.Link != "https://example.com/new?id=1" {
		t.Fatalf("relative link not resolved, fragment kept: %q", newest.Link)
	}
	if want := time.Date(2024, 1, 3, 10, 0, 0, 0, time.UTC); !newest.Time.Equal(want) {
		t.Fatalf("time = %v, want %v", newest.Time, want)
	}
	if newest.Summary != "Hello & world line two" {
		t.Fatalf("summary = %q", newest.Summary)
	}
	if got.Items[1].Link != "" {
		t.Fatalf("javascript: link kept: %q", got.Items[1].Link)
	}
	if got.Items[2].Link != "https://example.com/guid" {
		t.Fatalf("guid fallback = %q", got.Items[2].Link)
	}
	if !got.Items[4].Time.IsZero() {
		t.Fatalf("undated item has a time: %v", got.Items[4].Time)
	}
}

func TestParseUsesOnlyAbsoluteURLGUIDsAsLinks(t *testing.T) {
	t.Parallel()

	const doc = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>GUIDs</title>
<item><title>opaque</title><guid isPermaLink="false">article-12345</guid></item>
<item><title>opaque default permalink</title><guid>article-67890</guid></item>
<item><title>relative path guid</title><guid>/posts/1</guid></item>
<item><title>not permalink</title><guid isPermaLink="false">https://example.com/not-a-permalink</guid></item>
<item><title>not permalink lowercase</title><guid isPermalink="FALSE">https://example.com/lowercase</guid></item>
<item><title>absolute</title><guid isPermaLink="true">https://example.com/posts/2#c</guid></item>
<item><title>absolute default</title><guid>http://example.com/posts/3</guid></item>
<item><title>credentials</title><guid>https://user@example.com/posts/4</guid></item>
<item><title>urn</title><guid>urn:uuid:1225c695-cfb8-4ebb-aaaa-80da344efa6a</guid></item>
<item><title>relative link</title><link>posts/5</link><guid isPermaLink="false">article-5</guid></item>
<item><title>link wins</title><link>/posts/6</link><guid>https://example.com/guid-6</guid></item>
</channel></rss>`

	got, err := Parse([]byte(doc), Options{BaseURL: "https://example.com/blog/feed.xml"})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := map[string]string{
		"opaque":                   "",
		"opaque default permalink": "",
		"relative path guid":       "",
		"not permalink":            "",
		"not permalink lowercase":  "",
		"absolute":                 "https://example.com/posts/2",
		"absolute default":         "http://example.com/posts/3",
		"credentials":              "",
		"urn":                      "",
		"relative link":            "https://example.com/blog/posts/5",
		"link wins":                "https://example.com/posts/6",
	}
	if len(got.Items) != len(want) {
		t.Fatalf("items = %d, want %d", len(got.Items), len(want))
	}
	for _, item := range got.Items {
		if link, ok := want[item.Title]; !ok || item.Link != link {
			t.Errorf("%q: link = %q, want %q", item.Title, item.Link, link)
		}
	}
}

func TestParseAtomIDIsALinkOnlyWhenAbsolute(t *testing.T) {
	t.Parallel()

	const doc = `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom"><title>Atom IDs</title>
<entry><title>tag id</title><id>tag:example.com,2024:entry-1</id></entry>
<entry><title>opaque id</title><id>entry-2</id></entry>
<entry><title>url id</title><id>https://example.com/entries/3</id></entry>
</feed>`

	got, err := Parse([]byte(doc), Options{BaseURL: "https://example.com/atom.xml"})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]string{"tag id": "", "opaque id": "", "url id": "https://example.com/entries/3"}
	for _, item := range got.Items {
		if link, ok := want[item.Title]; !ok || item.Link != link {
			t.Errorf("%q: link = %q, want %q", item.Title, item.Link, link)
		}
	}
}

func TestParseRSS1RDF(t *testing.T) {
	t.Parallel()

	doc := `<?xml version="1.0"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/">
<channel rdf:about="https://example.org/"><title>RDF site</title><link>https://example.org/</link></channel>
<item rdf:about="https://example.org/a"><title>A</title><link>https://example.org/a</link><dc:date>2024-02-01T10:00:00Z</dc:date><description>first</description></item>
<item rdf:about="https://example.org/b"><title>B</title><link>https://example.org/b</link><dc:date>2024-02-02T10:00:00Z</dc:date></item>
</rdf:RDF>`

	got, err := Parse([]byte(doc), Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Title != "RDF site" || len(got.Items) != 2 || got.Items[0].Title != "B" || got.Items[1].Summary != "first" {
		t.Fatalf("feed = %+v", got)
	}
}

func TestParseAtomUsesUpdatedWhenThereIsNoPublishedTime(t *testing.T) {
	t.Parallel()

	doc := `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom"><title>Atom site</title>
<entry><title>One</title><link rel="alternate" href="https://example.net/1"/><updated>2024-03-01T10:00:00Z</updated><summary type="html">&lt;i&gt;sum&lt;/i&gt; one</summary></entry>
<entry><title>Two</title><link href="https://example.net/2"/><published>2024-03-05T10:00:00Z</published><updated>2024-03-06T10:00:00Z</updated><content type="html">&lt;p&gt;body two&lt;/p&gt;</content></entry>
</feed>`

	got, err := Parse([]byte(doc), Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Title != "Atom site" || len(got.Items) != 2 {
		t.Fatalf("feed = %+v", got)
	}
	two, one := got.Items[0], got.Items[1]
	if two.Title != "Two" || two.Time != time.Date(2024, 3, 5, 10, 0, 0, 0, time.UTC) || two.Summary != "body two" {
		t.Fatalf("two = %+v", two)
	}
	if one.Link != "https://example.net/1" || one.Time != time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC) || one.Summary != "sum one" {
		t.Fatalf("one = %+v", one)
	}
}

func TestParseJSONFeed(t *testing.T) {
	t.Parallel()

	doc := `{"version":"https://jsonfeed.org/version/1.1","title":"JSON site","items":[
{"id":"1","url":"https://example.io/1","title":"First","content_html":"<p>hi <em>there</em></p>","date_published":"2024-04-01T10:00:00Z"},
{"id":"2","url":"https://example.io/2","title":"Second","summary":"plain","date_published":"2024-04-02T10:00:00Z"}]}`

	got, err := Parse([]byte(doc), Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Title != "JSON site" || len(got.Items) != 2 || got.Items[0].Title != "Second" || got.Items[1].Summary != "hi there" {
		t.Fatalf("feed = %+v", got)
	}
}

func TestParseWindows1251(t *testing.T) {
	t.Parallel()

	doc := `<?xml version="1.0" encoding="windows-1251"?>
<rss version="2.0"><channel><title>Новости</title>
<item><title>Привет, мир</title><link>https://example.ru/1</link><description>Текст заметки</description></item>
</channel></rss>`
	encoded, err := charmap.Windows1251.NewEncoder().String(doc)
	if err != nil {
		t.Fatal(err)
	}

	got, err := Parse([]byte(encoded), Options{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Title != "Новости" || len(got.Items) != 1 || got.Items[0].Title != "Привет, мир" || got.Items[0].Summary != "Текст заметки" {
		t.Fatalf("feed = %+v", got)
	}
}

func TestParseRejectsNonFeeds(t *testing.T) {
	t.Parallel()

	for name, doc := range map[string]string{
		"html":      `<!DOCTYPE html><html><head><title>x</title></head><body>hi</body></html>`,
		"malformed": `<?xml version="1.0"?><rss version="2.0"><channel><title>x</title><item><title>broken`,
		"plain":     `just some words`,
		"empty":     ``,
		"json":      `{"hello":"world"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got, err := Parse([]byte(doc), Options{}); err == nil {
				t.Fatalf("Parse = %+v, want ErrNotAFeed", got)
			} else if err != ErrNotAFeed { //nolint:errorlint // sentinel, never wrapped
				t.Fatalf("err = %v, want ErrNotAFeed", err)
			}
		})
	}
}

func TestPlainText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, in string
		max      int
		want     string
	}{
		{"empty", "", 0, ""},
		{"plain", "  a   b \n c ", 0, "a b c"},
		{"tags", "<p>one</p><p>two<br/>three</p>", 0, "one two three"},
		{"entities", "Tom &amp; Jerry &lt;3 &quot;q&quot; &#8212; &nbsp;x", 0, "Tom & Jerry <3 \"q\" — x"},
		{"script and style", "a<script>var x = '<b>';</script><style>p{}</style>b", 0, "a b"},
		{"attributes", `<a href="https://x.example/?a=1&b=2" title="t">link</a>`, 0, "link"},
		{"cap", "abcdefghij", 5, "abcd…"},
		{"cap exact", "abcde", 5, "abcde"},
		{"cap runes", "Привет мир, как дела", 8, "Привет…"},
		{"unterminated tag", "text <b unclosed", 0, "text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := PlainText(tc.in, tc.max)
			if got != tc.want {
				t.Fatalf("PlainText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
}

func TestPlainTextBoundsWorkOnHugeInput(t *testing.T) {
	t.Parallel()

	got := PlainText(strings.Repeat("<p>word </p>", 200_000), 100)
	if n := len([]rune(got)); n > 100 || !strings.HasSuffix(got, "…") {
		t.Fatalf("got %d runes: %q", n, got[:20])
	}
}

// Indentation and empty markup before the text must not count toward the
// early stop: pretty-printed article HTML would otherwise yield an empty or
// cut-short summary with no ellipsis.
func TestPlainTextIgnoresWhitespaceAndMarkupBeforeTheText(t *testing.T) {
	t.Parallel()

	in := strings.Repeat("<div>\n        ", 500) + "<p>Hello world, this is the real article text.</p>"
	if got := PlainText(in, 300); got != "Hello world, this is the real article text." {
		t.Fatalf("PlainText = %q", got)
	}
	if got := PlainText(in, 11); got != "Hello worl…" {
		t.Fatalf("capped PlainText = %q", got)
	}
}

func TestDiscover(t *testing.T) {
	t.Parallel()

	page := `<html><head>
<base href="https://cdn.example.com/site/">
<link rel="alternate" type="application/rss+xml" title="Posts &amp; more" href="feeds/posts.xml">
<link rel="ALTERNATE" type="application/atom+xml; charset=utf-8" href="/atom.xml">
<link rel="alternate" type="application/rss+xml" href="feeds/posts.xml#again">
<link rel="alternate" type="application/feed+json" href="https://other.example/feed.json" title="JSON">
<link rel="alternate" type="application/json" href="/wp-json/x">
<link rel="alternate" type="application/json+oembed" href="/oembed">
<link rel="alternate" type="text/html" href="/de/">
<link rel="stylesheet" type="application/rss+xml" href="/no.xml">
<link rel="alternate" type="application/rss+xml" href="javascript:alert(1)">
<link rel="alternate" type="application/rss+xml" href="">
</head><body><base href="https://evil.example/"></body></html>`

	got := Discover([]byte(page), "https://example.com/blog/", 0)
	want := []Link{
		{URL: "https://cdn.example.com/site/feeds/posts.xml", Type: "application/rss+xml", Format: "rss", Title: "Posts & more"},
		{URL: "https://cdn.example.com/atom.xml", Type: "application/atom+xml", Format: "atom"},
		{URL: "https://other.example/feed.json", Type: "application/feed+json", Format: "json", Title: "JSON"},
	}
	if len(got) != len(want) {
		t.Fatalf("links = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("link %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDiscoverResolvesAgainstThePageWithoutBaseAndCaps(t *testing.T) {
	t.Parallel()

	var page strings.Builder
	for i := range 20 {
		page.WriteString(`<link rel="alternate" type="application/rss+xml" href="f` + string(rune('a'+i)) + `.xml">`)
	}

	got := Discover([]byte(page.String()), "https://example.com/blog/post", 3)
	if len(got) != 3 || got[0].URL != "https://example.com/blog/fa.xml" {
		t.Fatalf("links = %+v", got)
	}
	if Discover([]byte(page.String()), "://bad", 3) != nil {
		t.Fatal("bad page url must yield nothing")
	}
}
