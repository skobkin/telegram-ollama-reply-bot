package adminalert

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// maxRunes is the cap on a message, counted in runes.
const maxRunes = 1024

// updateLossAfter is how long Telegram keeps undelivered updates.
const updateLossAfter = 24 * time.Hour

func renderOpen(s Spec, since time.Time) string {
	var b strings.Builder
	b.WriteString("⚠️ " + s.Title)
	writeHint(&b, s)
	b.WriteString("\n\nSince: " + formatTime(since))
	writeLossLine(&b, s, since)

	return b.String()
}

func renderReminder(s Spec, since, now time.Time) string {
	var b strings.Builder
	b.WriteString("⚠️ Still ongoing: " + s.Title)
	writeHint(&b, s)
	b.WriteString("\n\nSince: " + formatTime(since) + " (" + formatDuration(now.Sub(since)) + ")")
	writeLossLine(&b, s, since)

	return b.String()
}

func renderResolved(s Spec, since, resolvedAt time.Time, stillOpen []string) string {
	var b strings.Builder
	b.WriteString("✅ Resolved: " + s.Title)
	b.WriteString("\n\nLasted " + formatDuration(resolvedAt.Sub(since)) + ".")

	return withStillOpen(b.String(), stillOpen)
}

// withStillOpen appends the still-open line to a resolved text; the worker
// adds it at send time (Ruling 6).
func withStillOpen(resolved string, stillOpen []string) string {
	if len(stillOpen) == 0 {
		return resolved
	}

	return resolved + "\n\nStill open: " + strings.Join(stillOpen, ", ")
}

// renderEvent renders an event message. more is 0 for the first message of
// a burst; a trailing message passes the occurrences since the last message,
// so it never repeats the previous message word for word.
func renderEvent(s Spec, more int, lastAt time.Time) string {
	var b strings.Builder
	b.WriteString("⚠️ " + s.Title)
	writeHint(&b, s)
	b.WriteString("\n\nAt: " + formatTime(lastAt))
	switch {
	case more == 1:
		b.WriteString(" (1 more time since the last message)")
	case more > 1:
		fmt.Fprintf(&b, " (%d more times since the last message)", more)
	}

	return b.String()
}

func writeHint(b *strings.Builder, s Spec) {
	if s.Hint != "" {
		b.WriteString("\n\n" + s.Hint)
	}
}

func writeLossLine(b *strings.Builder, s Spec, since time.Time) {
	if s.UpdateLossWarning {
		b.WriteString("\n\nTelegram drops updates older than 24 hours: messages sent while the bot is paused are lost from " +
			formatTime(since.Add(updateLossAfter)) + ".")
	}
}

// formatTime renders t in UTC.
func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// formatDuration renders d in whole days, hours and minutes, rounded down to
// the minute, omitting zero units.
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return "less than a minute"
	}
	minutes := int64(d / time.Minute)
	days, hours, mins := minutes/(24*60), minutes/60%24, minutes%60
	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if mins > 0 {
		parts = append(parts, fmt.Sprintf("%dm", mins))
	}

	return strings.Join(parts, " ")
}

// finish runs text through scrub (nil means identity) and then caps it, so a
// secret straddling the cut cannot survive as a fragment.
func finish(text string, scrub func(string) string) string {
	if scrub != nil {
		text = scrub(text)
	}
	if utf8.RuneCountInString(text) <= maxRunes {
		return text
	}

	return string([]rune(text)[:maxRunes-1]) + "…"
}
