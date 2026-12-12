package adminalert

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	t0        = time.Date(2026, 12, 10, 8, 5, 0, 0, time.UTC)
	plainSpec = Spec{Key: "a.b", Kind: KindIncident, Title: "Backend down"}
	hintSpec  = Spec{Key: "a.b", Kind: KindIncident, Title: "Backend down", Hint: "The bot is paused."}
	lossSpec  = Spec{Key: "a.b", Kind: KindIncident, Title: "Backend down", Hint: "The bot is paused.", UpdateLossWarning: true}
)

const lossLine = "\n\nTelegram drops updates older than 24 hours: messages sent while the bot is paused are lost from 2026-12-11 08:05 UTC."

func TestRenderOpen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		spec Spec
		want string
	}{
		{"no hint", plainSpec, "⚠️ Backend down\n\nSince: 2026-12-10 08:05 UTC"},
		{"hint", hintSpec, "⚠️ Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 08:05 UTC"},
		{"hint and loss", lossSpec, "⚠️ Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 08:05 UTC" + lossLine},
		{"loss without hint", Spec{Title: "Backend down", UpdateLossWarning: true}, "⚠️ Backend down\n\nSince: 2026-12-10 08:05 UTC" + lossLine},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := renderOpen(tt.spec, t0); got != tt.want {
				t.Fatalf("renderOpen() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderOpenConvertsToUTC(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("X", 3*3600)
	got := renderOpen(plainSpec, time.Date(2026, 12, 10, 11, 5, 0, 0, zone))
	if want := "⚠️ Backend down\n\nSince: 2026-12-10 08:05 UTC"; got != want {
		t.Fatalf("renderOpen() = %q, want %q", got, want)
	}
}

func TestRenderReminder(t *testing.T) {
	t.Parallel()
	now := t0.Add(6 * time.Hour)
	tests := []struct {
		name string
		spec Spec
		want string
	}{
		{"no hint", plainSpec, "⚠️ Still ongoing: Backend down\n\nSince: 2026-12-10 08:05 UTC (6h)"},
		{"hint", hintSpec, "⚠️ Still ongoing: Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 08:05 UTC (6h)"},
		{"hint and loss", lossSpec, "⚠️ Still ongoing: Backend down\n\nThe bot is paused.\n\nSince: 2026-12-10 08:05 UTC (6h)" + lossLine},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := renderReminder(tt.spec, t0, now); got != tt.want {
				t.Fatalf("renderReminder() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderResolved(t *testing.T) {
	t.Parallel()
	end := t0.Add(61 * time.Minute)
	tests := []struct {
		name      string
		stillOpen []string
		want      string
	}{
		{"none open", nil, "✅ Resolved: Backend down\n\nLasted 1h 1m."},
		{"empty slice", []string{}, "✅ Resolved: Backend down\n\nLasted 1h 1m."},
		{"one open", []string{"Other"}, "✅ Resolved: Backend down\n\nLasted 1h 1m.\n\nStill open: Other"},
		{"two open", []string{"Other", "Third"}, "✅ Resolved: Backend down\n\nLasted 1h 1m.\n\nStill open: Other, Third"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := renderResolved(lossSpec, t0, end, tt.stillOpen); got != tt.want {
				t.Fatalf("renderResolved() = %q, want %q", got, tt.want)
			}
		})
	}

	// Neither hint nor loss line belong in a resolved message.
	if got := renderResolved(lossSpec, t0, t0.Add(30*time.Second), nil); got != "✅ Resolved: Backend down\n\nLasted less than a minute." {
		t.Fatalf("short incident: %q", got)
	}
}

func TestRenderEvent(t *testing.T) {
	t.Parallel()
	ev := Spec{Key: "e", Kind: KindEvent, Title: "Epoch changed"}
	evHint := Spec{Key: "e", Kind: KindEvent, Title: "Epoch changed", Hint: "History was lost."}
	tests := []struct {
		name string
		spec Spec
		more int // 0: the first message of a burst
		want string
	}{
		{"first no hint", ev, 0, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC"},
		{"first hint", evHint, 0, "⚠️ Epoch changed\n\nHistory was lost.\n\nAt: 2026-12-10 08:05 UTC"},
		{"trailing 1", ev, 1, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC (1 more time since the last message)"},
		{"trailing 1 hint", evHint, 1,
			"⚠️ Epoch changed\n\nHistory was lost.\n\nAt: 2026-12-10 08:05 UTC (1 more time since the last message)"},
		{"trailing 3 hint", evHint, 3,
			"⚠️ Epoch changed\n\nHistory was lost.\n\nAt: 2026-12-10 08:05 UTC (3 more times since the last message)"},
		{"trailing 13", ev, 13, "⚠️ Epoch changed\n\nAt: 2026-12-10 08:05 UTC (13 more times since the last message)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := renderEvent(tt.spec, tt.more, t0); got != tt.want {
				t.Fatalf("renderEvent() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatTime(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("X", -5*3600)
	if got, want := formatTime(time.Date(2026, 1, 2, 3, 4, 59, 0, zone)), "2026-01-02 08:04 UTC"; got != want {
		t.Fatalf("formatTime() = %q, want %q", got, want)
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "less than a minute"},
		{-time.Hour, "less than a minute"},
		{59 * time.Second, "less than a minute"},
		{time.Minute, "1m"},
		{7*time.Minute + 59*time.Second, "7m"},
		{61 * time.Minute, "1h 1m"},
		{2 * time.Hour, "2h"},
		{25*time.Hour + time.Minute, "1d 1h 1m"},
		{49 * time.Hour, "2d 1h"},
		{24 * time.Hour, "1d"},
	}
	for _, tt := range tests {
		if got := formatDuration(tt.d); got != tt.want {
			t.Errorf("formatDuration(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestFinishScrubsThenCaps(t *testing.T) {
	t.Parallel()
	scrub := func(s string) string { return strings.ReplaceAll(s, "SECRET", "[x]") }

	t.Run("nil scrubber leaves short text", func(t *testing.T) {
		t.Parallel()
		if got := finish("hello SECRET", nil); got != "hello SECRET" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("scrubs", func(t *testing.T) {
		t.Parallel()
		if got := finish("a SECRET b", scrub); got != "a [x] b" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("exactly at cap is kept", func(t *testing.T) {
		t.Parallel()
		in := strings.Repeat("я", maxRunes)
		if got := finish(in, nil); got != in {
			t.Fatalf("text of exactly %d runes was altered", maxRunes)
		}
	})
	t.Run("caps long text", func(t *testing.T) {
		t.Parallel()
		got := finish(strings.Repeat("я", 2000), nil)
		if n := utf8.RuneCountInString(got); n != 1024 {
			t.Fatalf("rune count = %d, want 1024", n)
		}
		if !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, strings.Repeat("я", 1023)) {
			t.Fatalf("unexpected capped text shape")
		}
	})
	t.Run("nil scrubber caps", func(t *testing.T) {
		t.Parallel()
		if n := utf8.RuneCountInString(finish(strings.Repeat("a", 5000), nil)); n != 1024 {
			t.Fatalf("rune count = %d", n)
		}
	})
	t.Run("secret straddling the cut is scrubbed first", func(t *testing.T) {
		t.Parallel()
		// SECRET occupies runes 1020..1025, so a cap-then-scrub would leave
		// the prefix "SEC" in front of the ellipsis.
		in := strings.Repeat("a", 1020) + "SECRET" + strings.Repeat("b", 100)
		got := finish(in, scrub)
		if strings.Contains(got, "SEC") {
			t.Fatalf("secret fragment survived: %q", got[1000:])
		}
		// After scrubbing: 1020 a, "[x]", then b; the cap keeps 1023 runes.
		want := strings.Repeat("a", 1020) + "[x]" + "…"
		if got != want {
			t.Fatalf("got tail %q, want tail %q", got[1010:], want[1010:])
		}
	})
	t.Run("scrub shrinking text below the cap avoids truncation", func(t *testing.T) {
		t.Parallel()
		in := strings.Repeat("SECRET", 200) // 1200 runes -> 600 after scrubbing
		got := finish(in, scrub)
		if want := strings.Repeat("[x]", 200); got != want {
			t.Fatalf("got %d runes, want %d", utf8.RuneCountInString(got), 600)
		}
	})
}
