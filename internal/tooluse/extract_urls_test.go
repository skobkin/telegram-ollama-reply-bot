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
