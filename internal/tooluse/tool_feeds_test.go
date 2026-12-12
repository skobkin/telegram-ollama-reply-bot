package tooluse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/fetch"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/support/toolbudget"

	"golang.org/x/text/encoding/charmap"
)

// stubFeedFetcher serves canned responses by URL and records every request,
// including which fetch kind made it. It mirrors the real fetcher's contract:
// FetchFeed refuses anything that is not a feed (fetch.ErrNotFeed).
type stubFeedFetcher struct {
	mu    sync.Mutex
	pages map[string]*fetch.Page
	errs  map[string]error
	calls []string
}

func (s *stubFeedFetcher) lookup(kind, rawURL string) (*fetch.Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls = append(s.calls, kind+" "+rawURL)
	if err := s.errs[rawURL]; err != nil {
		return nil, err
	}
	page, ok := s.pages[rawURL]
	if !ok {
		return nil, errors.New("fetch failed: unexpected status Not Found")
	}

	return page, nil
}

func (s *stubFeedFetcher) FetchFeed(_ context.Context, rawURL string, _ fetch.Limits) (*fetch.Page, error) {
	page, err := s.lookup("feed", rawURL)
	if err != nil {
		return nil, err
	}
	if !page.IsFeed {
		return nil, fetch.ErrNotFeed
	}

	return page, nil
}

func (s *stubFeedFetcher) FetchPageOrFeed(_ context.Context, rawURL string, _ fetch.Limits) (*fetch.Page, error) {
	return s.lookup("page", rawURL)
}

func (s *stubFeedFetcher) feedPage(rawURL, body string) {
	s.pages[rawURL] = &fetch.Page{URL: rawURL, ContentType: "application/rss+xml", Body: []byte(body), IsFeed: true}
}

func (s *stubFeedFetcher) htmlPage(rawURL, body string) {
	s.pages[rawURL] = &fetch.Page{URL: rawURL, ContentType: "text/html", Body: []byte(body)}
}

type feedFixture struct {
	fetchFixture
	feeds *stubFeedFetcher
	logs  *bytes.Buffer
}

func newFeedFixture() feedFixture {
	f := feedFixture{
		fetchFixture: newFetchFixture(nil),
		feeds:        &stubFeedFetcher{pages: map[string]*fetch.Page{}, errs: map[string]error{}},
		logs:         &bytes.Buffer{},
	}
	f.runtime.AttachFeedFetcher(f.feeds)

	return f
}

func (f feedFixture) call(policy adminconfig.URLFetchPolicy, scope state.ConversationScope) CallContext {
	return CallContext{
		Scope:  scope,
		Logger: slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		run:    &runState{urlFetchPolicy: policy},
	}
}

func (f feedFixture) readFeed(call CallContext, args map[string]any) (toolResult, error) {
	raw, _ := json.Marshal(args)

	return f.runtime.readFeed(context.Background(), call, raw)
}

func (f feedFixture) findFeeds(call CallContext, url string) (toolResult, error) {
	raw, _ := json.Marshal(map[string]string{"url": url})

	return f.runtime.findFeeds(context.Background(), call, raw)
}

// decoded round-trips a result's data through JSON, as the model sees it.
func decoded(t *testing.T, result toolResult) map[string]any {
	t.Helper()

	raw, err := json.Marshal(result.Data)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}

	return data
}

func itemField(t *testing.T, data map[string]any, field string) []string {
	t.Helper()

	var values []string
	for _, item := range data["items"].([]any) {
		value, _ := item.(map[string]any)[field].(string)
		values = append(values, value)
	}

	return values
}

func requireToolError(t *testing.T, err error, code string) *ToolError {
	t.Helper()

	var toolErr *ToolError
	if !errors.As(err, &toolErr) || toolErr.Code != code {
		t.Fatalf("error = %v, want tool error %q", err, code)
	}

	return toolErr
}

const (
	feedURL    = "https://blog.example/feed.xml"
	sampleFeed = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Blog</title>
<item><title>Old</title><link>https://blog.example/old</link><pubDate>Mon, 01 Jan 2024 10:00:00 +0000</pubDate><description>old</description></item>
<item><title>Newest</title><link>https://blog.example/newest</link><pubDate>Wed, 03 Jan 2024 10:00:00 +0000</pubDate>
<description><![CDATA[<p>Tom &amp; <b>Jerry</b><script>x()</script></p>]]></description></item>
<item><title>Middle</title><link>https://blog.example/middle</link><pubDate>Tue, 02 Jan 2024 10:00:00 +0000</pubDate></item>
<item><title>Undated</title><link>https://blog.example/undated</link></item>
</channel></rss>`
)

func TestReadFeedListsItemsNewestFirst(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage(feedURL, sampleFeed)

	result, err := f.readFeed(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), map[string]any{"url": feedURL})
	if err != nil {
		t.Fatalf("readFeed: %v", err)
	}
	if result.Status != "ok" || result.Truncated {
		t.Fatalf("result = %+v", result)
	}

	data := decoded(t, result)
	if data["feed_title"] != "Blog" || data["feed_url"] != feedURL || data["returned"] != float64(4) || data["matched"] != float64(4) {
		t.Fatalf("data = %v", data)
	}
	if got := itemField(t, data, "title"); !slices.Equal(got, []string{"Newest", "Middle", "Old", "Undated"}) {
		t.Fatalf("titles = %v", got)
	}
	if got := itemField(t, data, "published"); !slices.Equal(got, []string{"2024-01-03T10:00:00Z", "2024-01-02T10:00:00Z", "2024-01-01T10:00:00Z", ""}) {
		t.Fatalf("published = %v", got)
	}
	if got := itemField(t, data, "summary")[0]; got != "Tom & Jerry" {
		t.Fatalf("summary = %q", got)
	}
	if got := itemField(t, data, "link")[0]; got != "https://blog.example/newest" {
		t.Fatalf("link = %q", got)
	}
	if !slices.Equal(f.feeds.calls, []string{"feed " + feedURL}) {
		t.Fatalf("fetch calls = %v", f.feeds.calls)
	}
}

// The HTTP charset is the only hint for a feed whose document declares none.
func TestReadFeedDecodesTheHeaderCharset(t *testing.T) {
	f := newFeedFixture()
	body, err := charmap.Windows1251.NewEncoder().String(`<rss version="2.0"><channel><title>Новости</title>` +
		`<item><title>Привет</title><link>https://blog.example/1</link></item></channel></rss>`)
	if err != nil {
		t.Fatal(err)
	}
	f.feeds.pages[feedURL] = &fetch.Page{URL: feedURL, ContentType: "application/rss+xml; charset=windows-1251", Body: []byte(body), IsFeed: true}

	result, err := f.readFeed(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), map[string]any{"url": feedURL})
	if err != nil {
		t.Fatalf("readFeed: %v", err)
	}
	data := decoded(t, result)
	if data["feed_title"] != "Новости" || !slices.Equal(itemField(t, data, "title"), []string{"Привет"}) {
		t.Fatalf("data = %v", data)
	}
}

func TestReadFeedSinceIsStrictAndSkipsUndatedItems(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage(feedURL, sampleFeed)
	call := f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{})

	result, err := f.readFeed(call, map[string]any{"url": feedURL, "since": "2024-01-02T10:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if got := itemField(t, decoded(t, result), "title"); !slices.Equal(got, []string{"Newest"}) {
		t.Fatalf("titles = %v, want only items strictly newer", got)
	}

	// An offset is honored: 12:00+02:00 is 10:00Z.
	result, err = f.readFeed(call, map[string]any{"url": feedURL, "since": "2024-01-02T12:00:00+02:00"})
	if err != nil {
		t.Fatal(err)
	}
	if got := itemField(t, decoded(t, result), "title"); !slices.Equal(got, []string{"Newest"}) {
		t.Fatalf("titles = %v", got)
	}

	result, err = f.readFeed(call, map[string]any{"url": feedURL, "since": "2030-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if data := decoded(t, result); data["returned"] != float64(0) || !strings.Contains(result.Summary, "No matching") {
		t.Fatalf("result = %+v", result)
	}
}

func TestReadFeedRejectsBadArguments(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage(feedURL, sampleFeed)
	call := f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{})

	for name, args := range map[string]map[string]any{
		"since not RFC3339": {"url": feedURL, "since": "yesterday"},
		"since date only":   {"url": feedURL, "since": "2024-01-02"},
		"negative limit":    {"url": feedURL, "limit": -1},
		"not http":          {"url": "ftp://blog.example/feed"},
		"empty url":         {"url": ""},
	} {
		_, err := f.readFeed(call, args)
		if toolErr := requireToolError(t, err, "invalid_arguments"); !toolErr.Retryable {
			t.Errorf("%s: invalid_arguments must be retryable", name)
		}
	}
	if _, err := f.runtime.readFeed(context.Background(), call, json.RawMessage(`{"url":`)); err == nil {
		t.Fatal("malformed JSON accepted")
	}
	if len(f.feeds.calls) != 0 {
		t.Fatalf("invalid calls reached the network: %v", f.feeds.calls)
	}
}

func numberedFeed(items int, summaryRunes int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>Big</title>`)
	for i := range items {
		fmt.Fprintf(&b, `<item><title>Item %d</title><link>https://big.example/p/%d</link><pubDate>Mon, 01 Jan 2024 %02d:%02d:00 +0000</pubDate><description>%s</description></item>`,
			i, i, (items-i)/60, (items-i)%60, strings.Repeat("слово ", summaryRunes/6))
	}
	b.WriteString(`</channel></rss>`)

	return b.String()
}

func TestReadFeedLimitDefaultsAndClamps(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage("https://big.example/feed", numberedFeed(50, 20))
	call := f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{})

	for _, tc := range []struct {
		args map[string]any
		want int
	}{
		{map[string]any{"url": "https://big.example/feed"}, defaultFeedItemLimit},
		{map[string]any{"url": "https://big.example/feed", "limit": 3}, 3},
		{map[string]any{"url": "https://big.example/feed", "limit": 500}, maxFeedItemLimit},
	} {
		result, err := f.readFeed(call, tc.args)
		if err != nil {
			t.Fatal(err)
		}
		data := decoded(t, result)
		if got := len(data["items"].([]any)); got != tc.want || data["matched"] != float64(50) {
			t.Fatalf("args %v: items = %d matched = %v, want %d of 50", tc.args, got, data["matched"], tc.want)
		}
	}
}

// Summaries are capped, and an over-budget result loses whole trailing items,
// never a cut of the JSON; only the links shown are remembered.
func TestReadFeedDropsItemsToFitTheBudget(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage("https://big.example/feed", numberedFeed(40, 900))
	scope := state.ConversationScope{ChatID: 7}
	mustAppend(t, f.history, scope, state.Message{Text: "hi"})
	call := f.call(adminconfig.URLFetchUnrestricted, scope)

	result, err := f.readFeed(call, map[string]any{"url": "https://big.example/feed", "limit": 30})
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCount(encoded) > readFeedResultCharBudget {
		t.Fatalf("result is %d chars, budget %d", utf8.RuneCount(encoded), readFeedResultCharBudget)
	}
	// The generic serializer must leave it alone: nothing left to reduce.
	if prepared, _ := prepareResult(result, readFeedResultCharBudget); prepared != string(encoded) {
		t.Fatal("the serializer shortened an already fitted result")
	}

	data := decoded(t, result)
	returned := int(data["returned"].(float64))
	if !result.Truncated || returned >= 30 || returned == 0 || len(data["items"].([]any)) != returned || result.Reductions["data.items"] == 0 {
		t.Fatalf("truncated = %v, returned = %d, reductions = %v", result.Truncated, returned, result.Reductions)
	}
	for _, summary := range itemField(t, data, "summary") {
		if n := utf8.RuneCountInString(summary); n > feedSummaryRuneLimit || !strings.HasSuffix(summary, "…") {
			t.Fatalf("summary of %d runes: %q", n, summary)
		}
	}

	remembered := mustSearchURLs(t, f.history, scope)
	if len(remembered) != returned {
		t.Fatalf("remembered %d links, showed %d items", len(remembered), returned)
	}
}

func TestReadFeedErrors(t *testing.T) {
	f := newFeedFixture()
	f.feeds.htmlPage("https://blog.example/", "<html></html>")
	f.feeds.feedPage("https://blog.example/broken", `<?xml version="1.0"?><rss><channel><title>x`)
	f.feeds.errs["https://blog.example/blocked"] = fetch.ErrBlocked
	f.feeds.errs["https://blog.example/huge"] = fetch.ErrBodyTooLarge
	f.feeds.errs["https://blog.example/boom"] = errors.New("fetch failed: dial tcp 10.0.0.1:443: boom")
	f.feeds.errs["https://blog.example/slow"] = context.DeadlineExceeded
	call := f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{})

	for url, wantCode := range map[string]string{
		"https://blog.example/":        "not_a_feed",
		"https://blog.example/broken":  "invalid_feed",
		"https://blog.example/blocked": "url_blocked",
		"https://blog.example/huge":    "document_too_large",
		"https://blog.example/boom":    "fetch_failed",
		"https://blog.example/missing": "fetch_failed",
	} {
		_, err := f.readFeed(call, map[string]any{"url": url})
		toolErr := requireToolError(t, err, wantCode)
		if strings.Contains(toolErr.Message+toolErr.RecoveryHint, "10.0.0.1") {
			t.Errorf("%s: error leaks the cause: %+v", url, toolErr)
		}
		if wantCode == "not_a_feed" && !strings.Contains(toolErr.RecoveryHint, findFeedsToolName) {
			t.Errorf("not_a_feed hint = %q, want find_feeds", toolErr.RecoveryHint)
		}
	}

	// A deadline is not a tool-specific failure: ClassifyError owns it.
	_, err := f.readFeed(call, map[string]any{"url": "https://blog.example/slow"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func requireFeeds(t *testing.T, result toolResult, want []map[string]any) {
	t.Helper()

	got, _ := json.Marshal(decoded(t, result)["feeds"])
	expected, _ := json.Marshal(want)
	if string(got) != string(expected) {
		t.Fatalf("feeds = %s\nwant    %s", got, expected)
	}
}

func TestFindFeedsReturnsAdvertisedFeedsResolvedAndDeduplicated(t *testing.T) {
	f := newFeedFixture()
	f.feeds.htmlPage("https://blog.example/posts/", `<html><head>
<link rel="alternate" type="application/rss+xml" title="Posts" href="feed.xml">
<link rel="alternate" type="application/atom+xml" href="/atom.xml">
<link rel="alternate" type="application/rss+xml" href="/posts/feed.xml">
<link rel="alternate" type="application/json" href="/wp-json/">
</head></html>`)
	scope := state.ConversationScope{ChatID: 3}
	mustAppend(t, f.history, scope, state.Message{Text: "hi"})

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, scope), "https://blog.example/posts/")
	if err != nil {
		t.Fatal(err)
	}

	want := []map[string]any{
		{"url": "https://blog.example/posts/feed.xml", "type": "rss", "title": "Posts"},
		{"url": "https://blog.example/atom.xml", "type": "atom"},
	}
	requireFeeds(t, result, want)
	if data := decoded(t, result); data["found_by"] != "advertised" || data["count"] != float64(2) {
		t.Fatalf("data = %v", data)
	}
	// Advertised feeds are not downloaded, and no probe is made.
	if !slices.Equal(f.feeds.calls, []string{"page https://blog.example/posts/"}) {
		t.Fatalf("calls = %v", f.feeds.calls)
	}
	if got := mustSearchURLs(t, f.history, scope); !slices.Equal(got, []string{"https://blog.example/posts/feed.xml", "https://blog.example/atom.xml"}) {
		t.Fatalf("remembered = %v", got)
	}
}

func TestFindFeedsCapsTheList(t *testing.T) {
	f := newFeedFixture()
	var page strings.Builder
	for i := range 25 {
		fmt.Fprintf(&page, `<link rel="alternate" type="application/rss+xml" href="/f%d.xml">`, i)
	}
	f.feeds.htmlPage("https://many.example/", page.String())

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), "https://many.example/")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(decoded(t, result)["feeds"].([]any)); got != maxFeedsFound {
		t.Fatalf("feeds = %d, want %d", got, maxFeedsFound)
	}
}

func TestFindFeedsReturnsAFeedURLItself(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage(feedURL, sampleFeed)

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), feedURL)
	if err != nil {
		t.Fatal(err)
	}
	requireFeeds(t, result, []map[string]any{{"url": feedURL, "type": "rss", "title": "Blog"}})
	if len(f.feeds.calls) != 1 {
		t.Fatalf("calls = %v", f.feeds.calls)
	}

	// A feed-typed response that is no feed is not a page either.
	f.feeds.feedPage("https://api.example/data", `{"hello":"world"}`)
	_, err = f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), "https://api.example/data")
	requireToolError(t, err, "not_a_page")
}

// A page without advertised feeds gets probe requests on its own origin, in
// order, and the first that parses as a feed ends the search.
func TestFindFeedsProbesCommonPathsUntilAFeedParses(t *testing.T) {
	f := newFeedFixture()
	f.feeds.htmlPage("https://plain.example/blog/post", "<html><head><title>no feeds</title></head></html>")
	f.feeds.errs["https://plain.example/feed"] = fetch.ErrBlocked
	// /rss.xml answers with an HTML page: not a feed.
	f.feeds.htmlPage("https://plain.example/rss.xml", "<html></html>")
	// A feed-typed response that does not parse is no feed either.
	f.feeds.feedPage("https://plain.example/atom.xml", "not a feed")
	f.feeds.feedPage("https://plain.example/feed.xml", sampleFeed)
	// Never to be asked for: the search already ended.
	f.feeds.feedPage("https://plain.example/index.xml", sampleFeed)

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), "https://plain.example/blog/post")
	if err != nil {
		t.Fatal(err)
	}

	wantCalls := []string{
		"page https://plain.example/blog/post",
		"feed https://plain.example/feed",
		"feed https://plain.example/rss.xml",
		"feed https://plain.example/atom.xml",
		"feed https://plain.example/feed.xml",
	}
	if !slices.Equal(f.feeds.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", f.feeds.calls, wantCalls)
	}
	requireFeeds(t, result, []map[string]any{{"url": "https://plain.example/feed.xml", "type": "rss", "title": "Blog"}})
	if got := decoded(t, result)["found_by"]; got != "probed" {
		t.Fatalf("found_by = %v", got)
	}
}

func TestFindFeedsProbesReportTheRedirectedFeedURL(t *testing.T) {
	f := newFeedFixture()
	f.feeds.htmlPage("https://plain.example/", "<html></html>")
	f.feeds.pages["https://plain.example/feed"] = &fetch.Page{URL: "https://plain.example/real.xml", Body: []byte(sampleFeed), IsFeed: true}

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), "https://plain.example/")
	if err != nil {
		t.Fatal(err)
	}
	requireFeeds(t, result, []map[string]any{{"url": "https://plain.example/real.xml", "type": "rss", "title": "Blog"}})
	if len(f.feeds.calls) != 2 {
		t.Fatalf("calls = %v, want the page and one probe", f.feeds.calls)
	}
}

func TestFindFeedsReportsNoFeeds(t *testing.T) {
	f := newFeedFixture()
	f.feeds.htmlPage("https://plain.example/", "<html></html>")
	f.feeds.errs["https://plain.example/feed"] = fetch.ErrBlocked

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), "https://plain.example/")
	if err != nil {
		t.Fatal(err)
	}
	data := decoded(t, result)
	if result.Status != "ok" || data["found_by"] != "none" || data["count"] != float64(0) || !strings.Contains(result.Summary, "No feeds") {
		t.Fatalf("result = %+v", result)
	}
	if want := 1 + len(feedProbePaths); len(f.feeds.calls) != want {
		t.Fatalf("calls = %v, want the page and %d probes", f.feeds.calls, len(feedProbePaths))
	}
}

func TestFindFeedsPropagatesAnExpiredContextFromAProbe(t *testing.T) {
	f := newFeedFixture()
	f.feeds.htmlPage("https://plain.example/", "<html></html>")
	f.feeds.errs["https://plain.example/feed"] = context.DeadlineExceeded

	_, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{}), "https://plain.example/")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if len(f.feeds.calls) != 2 {
		t.Fatalf("calls = %v: a dead context must stop the probing", f.feeds.calls)
	}
}

func TestFindFeedsErrors(t *testing.T) {
	f := newFeedFixture()
	f.feeds.errs["https://x.example/img"] = fmt.Errorf("%w: response is neither an html document nor a feed", fetch.ErrUnsupported)
	call := f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{})

	_, err := f.findFeeds(call, "https://x.example/img")
	requireToolError(t, err, "unsupported_url")
	_, err = f.findFeeds(call, "ftp://x.example/")
	requireToolError(t, err, "invalid_arguments")
}

func TestFeedToolsRememberOnlyExactURLsUnderKnownOnly(t *testing.T) {
	const page = "https://blog.example/"
	scope := state.ConversationScope{ChatID: 5, TopicID: 6}
	f := newFeedFixture()
	mustAppend(t, f.history, scope, state.Message{Text: "hello"})
	f.feeds.htmlPage(page, `<link rel="alternate" type="application/rss+xml" href="/feed.xml">`)
	f.feeds.feedPage(feedURL, sampleFeed)
	user := state.Message{Name: "alice", Text: "what is new on " + page, FromID: 1}
	call := f.call(adminconfig.URLFetchKnownOnly, scope)
	call.Requester = user

	// A URL nobody posted is refused by both tools and by the fetch tool.
	for _, unknown := range []string{feedURL, "https://blog.example/feed.xml?x=1"} {
		_, err := f.readFeed(f.call(adminconfig.URLFetchKnownOnly, scope), map[string]any{"url": unknown})
		requireRefused(t, err)
		_, err = f.findFeeds(f.call(adminconfig.URLFetchKnownOnly, scope), unknown)
		requireRefused(t, err)
	}
	requireRefused(t, f.fetch(f.call(adminconfig.URLFetchKnownOnly, scope), adminconfig.URLFetchKnownOnly, "https://blog.example/newest"))
	if len(f.feeds.calls) != 0 || len(f.extractor.urls) != 0 {
		t.Fatalf("refused calls reached the network: %v %v", f.feeds.calls, f.extractor.urls)
	}

	// The page the user posted is permitted for find_feeds, which then makes
	// the feed it returns permitted for read_feed...
	if _, err := f.findFeeds(call, page); err != nil {
		t.Fatalf("findFeeds: %v", err)
	}
	later := f.call(adminconfig.URLFetchKnownOnly, scope)
	if _, err := f.readFeed(later, map[string]any{"url": "HTTPS://Blog.Example/feed.xml#top"}); err != nil {
		t.Fatalf("readFeed of a find_feeds URL: %v", err)
	}
	// ...but not a sibling of it.
	_, err := f.readFeed(later, map[string]any{"url": "https://blog.example/feed.xml?x=1"})
	requireRefused(t, err)

	// The item links read_feed returned can then be opened by fetch_url_content.
	if err := f.fetch(later, adminconfig.URLFetchKnownOnly, "https://blog.example/newest"); err != nil {
		t.Fatalf("fetch of a read_feed link: %v", err)
	}
	if !slices.Equal(f.extractor.urls, []string{"https://blog.example/newest"}) {
		t.Fatalf("fetched %v", f.extractor.urls)
	}
	// Only links that were returned: no guessing within the same host.
	requireRefused(t, f.fetch(later, adminconfig.URLFetchKnownOnly, "https://blog.example/other"))
	requireRefused(t, f.fetch(later, adminconfig.URLFetchKnownOnly, "https://blog.example/newest?utm=1"))
}

func TestFeedToolsAreHiddenWhenURLFetchingIsOff(t *testing.T) {
	f := newFeedFixture()

	for _, name := range []string{readFeedToolName, findFeedsToolName} {
		def, ok := f.runtime.registry.Lookup(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if def.InvocationPolicy != InvocationPolicyDiscretionary || def.SideEffecting || def.ResultCharBudget <= 0 {
			t.Fatalf("%s definition = %+v", name, def)
		}

		for policy, wantVisible := range map[adminconfig.URLFetchPolicy]bool{
			adminconfig.URLFetchOff:          false,
			adminconfig.URLFetchKnownOnly:    true,
			adminconfig.URLFetchUnrestricted: true,
			"":                               true, // unset resolves to known_only
		} {
			presentation, visible := def.Resolve(CallContext{run: &runState{urlFetchPolicy: policy}}, Presentation{Description: def.Description})
			if visible != wantVisible {
				t.Errorf("%s under %q: visible = %v", name, policy, visible)
			}
			restricted := strings.Contains(presentation.Description, knownOnlyFeedRule)
			if wantRestricted := visible && policy != adminconfig.URLFetchUnrestricted; restricted != wantRestricted {
				t.Errorf("%s under %q: restriction in description = %v", name, policy, restricted)
			}
		}
	}
}

func TestFeedToolsAreAbsentWithoutAFetcher(t *testing.T) {
	f := newFetchFixture(nil)

	for _, name := range []string{readFeedToolName, findFeedsToolName} {
		if _, ok := f.runtime.registry.Lookup(name); ok {
			t.Fatalf("%s registered without a feed fetcher", name)
		}
	}

	f.runtime.AttachFeedFetcher(nil)
	if _, ok := f.runtime.registry.Lookup(readFeedToolName); ok {
		t.Fatal("a nil fetcher registered the tools")
	}
	_, err := f.runtime.readFeed(context.Background(), CallContext{}, json.RawMessage(`{"url":"https://a.example/"}`))
	requireToolError(t, err, "tool_unavailable")
}

func TestFeedToolsLogOnlyTheHostAtInfo(t *testing.T) {
	f := newFeedFixture()
	const privateFeed = "https://blog.example/private-path/feed.xml?token=hunter2"
	f.feeds.feedPage(privateFeed, sampleFeed)
	f.feeds.htmlPage("https://blog.example/page/secret-page?key=abc", `<link rel="alternate" type="application/rss+xml" href="/x/secret-feed.xml?k=1">`)
	f.feeds.errs["https://blog.example/err/secret-err?z=9"] = errors.New(`Get "https://blog.example/err/secret-err?z=9": dial tcp: boom`)
	f.feeds.pages["https://blog.example/broken/secret-broken?y=8"] = &fetch.Page{URL: "https://blog.example/broken/secret-broken?y=8", Body: []byte("<rss"), IsFeed: true}
	call := f.call(adminconfig.URLFetchUnrestricted, state.ConversationScope{})

	_, _ = f.readFeed(call, map[string]any{"url": privateFeed})
	_, _ = f.findFeeds(call, "https://blog.example/page/secret-page?key=abc")
	_, _ = f.readFeed(call, map[string]any{"url": "https://blog.example/err/secret-err?z=9"})
	_, _ = f.readFeed(call, map[string]any{"url": "https://blog.example/broken/secret-broken?y=8"})

	logs := f.logs.String()
	if !strings.Contains(logs, "blog.example") {
		t.Fatalf("no host logged: %q", logs)
	}
	for _, leaked := range []string{"private-path", "hunter2", "secret-page", "key=abc", "secret-feed", "secret-err", "z=9", "secret-broken", "y=8", "token="} {
		if strings.Contains(logs, leaked) {
			t.Fatalf("log leaks %q:\n%s", leaked, logs)
		}
	}
}

// shownURLs decodes the text the model receives for a feed tool result and
// returns the URL field of every entry in data.<listKey>.
func shownURLs(t *testing.T, prepared, listKey, urlField string) []string {
	t.Helper()

	var wire struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(prepared), &wire); err != nil {
		t.Fatalf("decode %s: %v", prepared, err)
	}
	var entries []map[string]any
	if raw := wire.Data[listKey]; raw != nil {
		if err := json.Unmarshal(raw, &entries); err != nil {
			t.Fatal(err)
		}
	}
	urls := make([]string, 0, len(entries))
	for _, entry := range entries {
		if u, _ := entry[urlField].(string); u != "" {
			urls = append(urls, u)
		}
	}

	return urls
}

// Every budget from "nothing fits" to "everything fits" is tried, so the
// boundaries where the entries alone fit but the truncation metadata pushes
// the result over are covered. The fitted result must reach the model
// unchanged, keep as many entries as fit with their metadata, and name the
// list it shortened.
func TestFitToBudgetCountsTheTruncationMetadata(t *testing.T) {
	type entry struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	entries := make([]entry, 12)
	for i := range entries {
		entries[i] = entry{URL: fmt.Sprintf("https://site.example/%d/%s", i, strings.Repeat("p", 20+i*7)), Title: strings.Repeat("т", 30+i)}
	}

	for _, listKey := range []string{"items", "feeds"} {
		render := func(keep int) toolResult {
			return toolResult{Status: "ok", Summary: "Feed entries", Data: map[string]any{"count": keep, listKey: entries[:keep]}}
		}
		withMetadata := func(keep int) int {
			result := render(keep)
			if keep < len(entries) {
				result.Truncated = true
				result.Reductions = map[string]int{"data." + listKey: len(entries) - keep}
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}

			return utf8.RuneCount(encoded)
		}

		boundaryHit := false
		for budget := max(withMetadata(0), toolbudget.MinChars); budget <= withMetadata(len(entries)); budget++ {
			result, kept := fitToBudget(len(entries), budget, listKey, render)

			encoded, _ := json.Marshal(result)
			prepared, preparation := prepareResult(result, budget)
			if preparation != ResultPreparationComplete || prepared != string(encoded) {
				t.Fatalf("%s budget %d: kept %d, the serializer changed the result (%v, %d chars)", listKey, budget, kept, preparation, utf8.RuneCount(encoded))
			}
			if kept < len(entries) && withMetadata(kept+1) <= budget {
				t.Fatalf("%s budget %d: kept %d, but %d would fit", listKey, budget, kept, kept+1)
			}
			if kept < len(entries) {
				if want := map[string]int{"data." + listKey: len(entries) - kept}; !result.Truncated || !maps.Equal(result.Reductions, want) {
					t.Fatalf("%s budget %d: truncated %v reductions %v, want %v", listKey, budget, result.Truncated, result.Reductions, want)
				}
			} else if result.Truncated || result.Reductions != nil {
				t.Fatalf("%s budget %d: a complete result is marked truncated", listKey, budget)
			}
			want := make([]string, kept)
			for i := range kept {
				want[i] = entries[i].URL
			}
			if got := shownURLs(t, prepared, listKey, "url"); !slices.Equal(got, want) {
				t.Fatalf("%s budget %d: shown %v, want %v", listKey, budget, got, want)
			}

			// The case the old fitting got wrong: the entries alone fit, the
			// metadata does not.
			if kept+1 <= len(entries) {
				bare, _ := json.Marshal(render(kept + 1))
				if utf8.RuneCount(bare) <= budget {
					boundaryHit = true
				}
			}
		}
		if !boundaryHit {
			t.Fatalf("%s: the sweep never reached a budget where only the metadata overflows", listKey)
		}
	}
}

// find_feeds with more advertised feeds than fit: the URLs remembered for
// known_only are exactly the ones in the text the model receives.
func TestFindFeedsRemembersExactlyTheFeedsItShows(t *testing.T) {
	f := newFeedFixture()
	var page strings.Builder
	for i := range maxFeedsFound {
		fmt.Fprintf(&page, `<link rel="alternate" type="application/rss+xml" title="%s" href="/%d/%s.xml">`,
			strings.Repeat("Заголовок ", 10), i, strings.Repeat("segment", 40))
	}
	f.feeds.htmlPage("https://long.example/", page.String())
	scope := state.ConversationScope{ChatID: 11}
	mustAppend(t, f.history, scope, state.Message{Text: "hi"})

	result, err := f.findFeeds(f.call(adminconfig.URLFetchUnrestricted, scope), "https://long.example/")
	if err != nil {
		t.Fatal(err)
	}
	prepared, preparation := prepareResult(result, findFeedsResultCharBudget)
	if preparation != ResultPreparationComplete || utf8.RuneCountInString(prepared) > findFeedsResultCharBudget {
		t.Fatalf("preparation = %v, %d chars", preparation, utf8.RuneCountInString(prepared))
	}

	shown := shownURLs(t, prepared, "feeds", "url")
	if len(shown) == 0 || len(shown) >= maxFeedsFound {
		t.Fatalf("shown %d feeds, want some but not all %d", len(shown), maxFeedsFound)
	}
	if want := map[string]int{"data.feeds": maxFeedsFound - len(shown)}; !result.Truncated || !maps.Equal(result.Reductions, want) {
		t.Fatalf("truncated %v reductions %v, want %v", result.Truncated, result.Reductions, want)
	}
	if got := mustSearchURLs(t, f.history, scope); !slices.Equal(got, shown) {
		t.Fatalf("remembered %v\nshown      %v", got, shown)
	}
}

// read_feed over its budget: the item links remembered are exactly the ones in
// the text the model receives.
func TestReadFeedRemembersExactlyTheLinksItShows(t *testing.T) {
	f := newFeedFixture()
	f.feeds.feedPage("https://big.example/feed", numberedFeed(40, 900))
	scope := state.ConversationScope{ChatID: 12}
	mustAppend(t, f.history, scope, state.Message{Text: "hi"})

	result, err := f.readFeed(f.call(adminconfig.URLFetchUnrestricted, scope), map[string]any{"url": "https://big.example/feed", "limit": 30})
	if err != nil {
		t.Fatal(err)
	}
	prepared, preparation := prepareResult(result, readFeedResultCharBudget)
	if preparation != ResultPreparationComplete {
		t.Fatalf("preparation = %v", preparation)
	}

	shown := shownURLs(t, prepared, "items", "link")
	if len(shown) == 0 || len(shown) >= 30 {
		t.Fatalf("shown %d items, want some but not all 30", len(shown))
	}
	if want := map[string]int{"data.items": 30 - len(shown)}; !maps.Equal(result.Reductions, want) {
		t.Fatalf("reductions %v, want %v", result.Reductions, want)
	}
	if got := mustSearchURLs(t, f.history, scope); !slices.Equal(got, shown) {
		t.Fatalf("remembered %v\nshown      %v", got, shown)
	}
}
