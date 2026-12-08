package tooluse

import (
	"slices"
	"testing"
)

// list_recent_links and the auto-summarizer pass these on to be fetched, so a
// fragment must not turn into part of the path.
func TestExtractHTTPURLsKeepsFragments(t *testing.T) {
	t.Parallel()

	got := ExtractHTTPURLs("see https://example.com/doc#part and https://example.com/a?x=1#y or https://example.org#top")
	want := []string{"https://example.com/doc#part", "https://example.com/a?x=1#y", "https://example.org#top"}
	if !slices.Equal(got, want) {
		t.Fatalf("urls = %q, want %q", got, want)
	}
}

// The offered URL must be the posted one: neither cut short at a bracket of its
// own nor extended with the punctuation around it.
func TestExtractHTTPURLsTrimsOnlySurroundingPunctuation(t *testing.T) {
	t.Parallel()

	const wiki = "https://en.wikipedia.org/wiki/Go_(game)"
	const plain = "https://example.com/a"

	for text, want := range map[string]string{
		wiki:                   wiki,
		"(" + wiki + ").":      wiki,
		"(" + plain + ")":      plain,
		"«" + plain + "»":      plain,
		plain + "…":            plain,
		plain + "。":            plain,
		"（" + plain + "）":      plain,
		"`" + plain + "`":      plain,
		"—" + plain + "—":      plain,
		"[" + plain + "?a[1]]": plain + "?a[1]",
		"{" + plain + "/{id}}": plain + "/%7Bid%7D",
	} {
		if got := ExtractHTTPURLs(text); !slices.Equal(got, []string{want}) {
			t.Errorf("%q: urls = %q, want %q", text, got, want)
		}
	}
}
