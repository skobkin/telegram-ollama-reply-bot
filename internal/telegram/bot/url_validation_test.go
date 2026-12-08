package bot

import "testing"

func TestIsValidAndAllowedURL(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]bool{
		"https://example.com/doc":      true,
		"https://example.com/doc#part": true,
		"https://example.com#part":     true,
		"ftp://example.com/doc":        false,
		"example.com/doc":              false,
		"not a link":                   false,
	} {
		if got := isValidAndAllowedURL(raw); got != want {
			t.Errorf("isValidAndAllowedURL(%q) = %v, want %v", raw, got, want)
		}
	}
}
