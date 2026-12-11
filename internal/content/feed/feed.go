// Package feed turns fetched feed documents into a small, model-friendly
// shape and finds the feeds a web page advertises. It performs no I/O: the
// SSRF-hardened fetcher in internal/content/fetch downloads the bytes, this
// package only reads them.
//
// Parsing is delegated to github.com/mmcdole/gofeed, which handles RSS
// 0.9x/1.0 (RDF)/2.0, Atom, JSON Feed, declared character sets and the
// date formats feeds use in practice.
package feed

import (
	"bytes"
	"errors"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"
	"github.com/mmcdole/gofeed/rss"
)

// ErrNotAFeed is returned when a document parses as neither RSS, Atom nor
// JSON Feed. The cause is deliberately not wrapped: it can quote document
// content.
var ErrNotAFeed = errors.New("document is not a valid feed")

// Item is one feed entry, reduced to what a reader needs.
type Item struct {
	Title string
	// Link is an absolute http(s) URL, or empty when the entry has none.
	Link string
	// Time is the publication time, or the update time when the entry has no
	// publication time; zero when the entry carries neither.
	Time time.Time
	// Summary is plain text: markup removed, whitespace collapsed, capped to
	// the Parse limit.
	Summary string
}

// Feed is a parsed feed. Items are ordered newest first; entries without a
// date follow the dated ones in their original feed order.
type Feed struct {
	// Format is "rss" (RSS 0.9x, 1.0 and 2.0), "atom" or "json".
	Format string
	Title  string
	Items  []Item
}

// Options bounds the text taken from a feed.
type Options struct {
	// BaseURL resolves relative entry links; normally the feed's final URL.
	BaseURL string
	// MaxTitleRunes caps feed and entry titles. Zero means no cap.
	MaxTitleRunes int
	// MaxSummaryRunes caps entry summaries. Zero means no cap.
	MaxSummaryRunes int
	// ContentType is the HTTP Content-Type of the document, if known. A charset
	// it names is applied to documents that do not declare one themselves
	// (JSON, or XML without an encoding in its declaration); a declaration in
	// the document wins.
	ContentType string
}

// Parse reads a feed document (any encoding the document declares, else the
// charset of opts.ContentType) and returns its entries newest first.
func Parse(body []byte, opts Options) (*Feed, error) {
	body = decodeDeclaredCharset(body, opts.ContentType)
	parser := gofeed.NewParser()
	parser.RSSTranslator = permalinkGUIDTranslator{}
	parsed, err := parser.Parse(bytes.NewReader(body))
	if err != nil || parsed == nil {
		return nil, ErrNotAFeed
	}

	base, _ := url.Parse(opts.BaseURL)
	result := &Feed{Format: parsed.FeedType, Title: PlainText(parsed.Title, opts.MaxTitleRunes)}

	for _, entry := range parsed.Items {
		if entry == nil {
			continue
		}

		summary := entry.Description
		if strings.TrimSpace(summary) == "" {
			summary = entry.Content
		}

		item := Item{
			Title:   PlainText(entry.Title, opts.MaxTitleRunes),
			Link:    entryLink(entry, base),
			Summary: PlainText(summary, opts.MaxSummaryRunes),
		}
		switch {
		case entry.PublishedParsed != nil:
			item.Time = entry.PublishedParsed.UTC()
		case entry.UpdatedParsed != nil:
			item.Time = entry.UpdatedParsed.UTC()
		}

		if item.Title == "" && item.Link == "" && item.Summary == "" {
			continue
		}
		result.Items = append(result.Items, item)
	}

	// A document with neither a title nor an entry is not worth calling a
	// feed: the JSON detector accepts any object.
	if result.Title == "" && len(result.Items) == 0 {
		return nil, ErrNotAFeed
	}

	// Stable: undated entries compare equal to each other and sort after
	// every dated one, so they keep feed order.
	sort.SliceStable(result.Items, func(i, j int) bool {
		a, b := result.Items[i].Time, result.Items[j].Time
		switch {
		case a.IsZero():
			return false
		case b.IsZero():
			return true
		default:
			return a.After(b)
		}
	})

	return result, nil
}

// permalinkGUIDTranslator is gofeed's RSS translator, except that a GUID the
// feed marks isPermaLink="false" is dropped first. The generic gofeed.Item
// keeps the GUID value but not that flag, and entryLink must not treat an
// explicitly non-permalink identifier as the entry's address.
type permalinkGUIDTranslator struct{}

func (permalinkGUIDTranslator) Translate(feed interface{}) (*gofeed.Feed, error) {
	if parsed, ok := feed.(*rss.Feed); ok {
		for _, item := range parsed.Items {
			if item != nil && item.GUID != nil && strings.EqualFold(strings.TrimSpace(item.GUID.IsPermalink), "false") {
				item.GUID = nil
			}
		}
	}

	return (&gofeed.DefaultRSSTranslator{}).Translate(feed)
}

// entryLink picks the entry's permalink: its link, else a GUID that is
// itself an absolute URL. Only the link resolves against base: a GUID is an
// identifier, and resolving an opaque one such as "article-12345" would
// invent a URL the feed never published. Anything that is not http(s) is
// dropped, so a feed cannot hand the model a javascript: or file: URL.
func entryLink(entry *gofeed.Item, base *url.URL) string {
	if link := absoluteHTTPURL(entry.Link, base); link != "" {
		return link
	}

	return absoluteHTTPURL(entry.GUID, nil)
}

// absoluteHTTPURL resolves raw against base (when base is non-nil) and
// returns it when the result is an http(s) URL with a host and no
// credentials; otherwise "".
func absoluteHTTPURL(raw string, base *url.URL) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if base != nil {
		parsed = base.ResolveReference(parsed)
	}

	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	parsed.Fragment, parsed.RawFragment = "", ""

	return parsed.String()
}
