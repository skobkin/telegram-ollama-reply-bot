package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// MaxValueRunes is the longest value the log keeps (D15: 256 characters).
const MaxValueRunes = 256

const truncationMark = "…"

// Truncate shortens a value to MaxValueRunes characters, marking the cut with
// an ellipsis that counts toward the limit. It cuts between characters, never
// inside one, and replaces invalid UTF-8 with U+FFFD.
func Truncate(value string) string {
	runes := []rune(value)
	if len(runes) <= MaxValueRunes {
		return string(runes)
	}

	return string(runes[:MaxValueRunes-1]) + truncationMark
}

// Summarize fingerprints a prompt or other multiline value for the log:
// "sha256:<first 12 hex>, <N> bytes, <M> lines". It never contains any part of
// the text, so a prompt body cannot reach the audit log. The fingerprint lets
// an administrator tell whether two records hold the same text.
func Summarize(text string) string {
	sum := sha256.Sum256([]byte(text))
	lines := 0
	if text != "" {
		// "\r\n", "\n" and a lone "\r" each end one line.
		lines = strings.Count(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n") + 1
	}

	return fmt.Sprintf("sha256:%s, %d bytes, %d lines", hex.EncodeToString(sum[:])[:12], len(text), lines)
}
