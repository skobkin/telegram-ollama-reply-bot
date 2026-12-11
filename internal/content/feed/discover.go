package feed

import (
	"bytes"
	"mime"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// Link is a feed a page advertises.
type Link struct {
	// URL is absolute and http(s).
	URL string
	// Type is the advertised media type, lowercased.
	Type string
	// Format is the feed format the media type names: "rss", "atom" or
	// "json".
	Format string
	// Title is the advertised title, plain text; may be empty.
	Title string
}

// maxLinkTitleRunes caps an advertised title.
const maxLinkTitleRunes = 120

// advertisedFeedTypes are the media types of <link rel="alternate"> that name
// a feed. application/json and generic XML are left out on purpose: sites
// advertise REST and oEmbed endpoints with them.
var advertisedFeedTypes = map[string]string{
	"application/rss+xml":   "rss",
	"application/atom+xml":  "atom",
	"application/rdf+xml":   "rss",
	"application/feed+json": "json",
}

// Discover returns the feeds an HTML page advertises with
// <link rel="alternate" type="..." href="...">, in document order, without
// duplicates and at most limit (zero means no cap). Relative hrefs resolve
// against the page's <base href> when it has one, else pageURL.
func Discover(page []byte, pageURL string, limit int) []Link {
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}

	var (
		links   []Link
		seen    = map[string]struct{}{}
		baseSet bool
	)

	tokenizer := html.NewTokenizer(bytes.NewReader(page))
	for {
		tokenType := tokenizer.Next()
		if tokenType == html.ErrorToken {
			return links
		}
		if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
			continue
		}

		name, hasAttr := tokenizer.TagName()
		tag := string(name)
		if tag != "link" && tag != "base" {
			continue
		}
		attrs := readAttrs(tokenizer, hasAttr)

		if tag == "base" {
			// Only the first <base href> counts, as in browsers.
			if href, ok := attrs["href"]; ok && !baseSet {
				baseSet = true
				if resolved, err := base.Parse(strings.TrimSpace(href)); err == nil {
					base = resolved
				}
			}

			continue
		}

		if !hasToken(attrs["rel"], "alternate") {
			continue
		}
		mediaType, _, err := mime.ParseMediaType(attrs["type"])
		if err != nil {
			mediaType = strings.ToLower(strings.TrimSpace(attrs["type"]))
		}
		format, ok := advertisedFeedTypes[mediaType]
		if !ok {
			continue
		}

		href := absoluteHTTPURL(attrs["href"], base)
		if href == "" {
			continue
		}
		if _, dup := seen[href]; dup {
			continue
		}
		seen[href] = struct{}{}

		links = append(links, Link{
			URL:    href,
			Type:   mediaType,
			Format: format,
			Title:  PlainText(attrs["title"], maxLinkTitleRunes),
		})
		if limit > 0 && len(links) >= limit {
			return links
		}
	}
}

func readAttrs(tokenizer *html.Tokenizer, more bool) map[string]string {
	attrs := map[string]string{}
	for more {
		var key, value []byte
		key, value, more = tokenizer.TagAttr()
		if _, exists := attrs[string(key)]; !exists {
			attrs[string(key)] = string(value)
		}
	}

	return attrs
}

func hasToken(list, want string) bool {
	for _, token := range strings.Fields(strings.ToLower(list)) {
		if token == want {
			return true
		}
	}

	return false
}
