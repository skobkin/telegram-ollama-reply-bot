package adminconfig

import (
	"strings"
	"testing"
	"time"
)

func TestParseAndValidateInt(t *testing.T) {
	spec := FieldSpec{Name: "history_window", Kind: KindInt, Min: 0, Max: 200}

	for _, c := range []struct{ raw, want string }{{"15", "15"}, {" 007 ", "7"}, {"0", "0"}, {"200", "200"}} {
		got, err := spec.ParseAndValidate(c.raw)
		if err != nil || got != c.want {
			t.Fatalf("raw %q: want %q, got %q err %v", c.raw, c.want, got, err)
		}
	}
	for _, raw := range []string{"", "abc", "1.5", "-1", "201", "1e3"} {
		if _, err := spec.ParseAndValidate(raw); err == nil {
			t.Fatalf("raw %q: expected rejection", raw)
		}
	}
	_, err := spec.ParseAndValidate("201")
	if err == nil || !strings.Contains(err.Error(), "0–200") {
		t.Fatalf("out-of-range error should name the range, got %v", err)
	}
}

func TestParseAndValidateDuration(t *testing.T) {
	spec := FieldSpec{Name: "processing_timeout", Kind: KindDuration, Min: (10 * time.Second).Milliseconds(), Max: (15 * time.Minute).Milliseconds()}

	for _, c := range []struct{ raw, want string }{
		{"90s", "1m30s"}, {" 2m0s ", "2m"}, {"10s", "10s"}, {"15m", "15m"}, {"2m30s", "2m30s"},
	} {
		got, err := spec.ParseAndValidate(c.raw)
		if err != nil || got != c.want {
			t.Fatalf("raw %q: want %q, got %q err %v", c.raw, c.want, got, err)
		}
	}
	for _, raw := range []string{"", "soon", "9s", "16m", "-30s", "10.0005s", "30"} {
		if _, err := spec.ParseAndValidate(raw); err == nil {
			t.Fatalf("raw %q: expected rejection", raw)
		}
	}
	_, err := spec.ParseAndValidate("16m")
	if err == nil || !strings.Contains(err.Error(), "10s–15m") {
		t.Fatalf("out-of-range error should name the range, got %v", err)
	}

	zeroable := FieldSpec{Name: "image_generation_cooldown", Kind: KindDuration, Min: 0, Max: (24 * time.Hour).Milliseconds()}
	for _, raw := range []string{"0", "0s"} {
		got, err := zeroable.ParseAndValidate(raw)
		if err != nil || got != "0s" {
			t.Fatalf("raw %q: want 0s, got %q err %v", raw, got, err)
		}
	}
}

func TestParseAndValidateByteSize(t *testing.T) {
	spec := FieldSpec{Name: "fetch_max_body_bytes", Kind: KindByteSize, Min: 64 << 10, Max: 32 << 20}

	for raw, want := range map[string]string{
		"96KiB":   "98304",
		"96 kib":  "98304",
		"2 MiB":   "2097152",
		"65536":   "65536",
		"65536 B": "65536",
	} {
		got, err := spec.ParseAndValidate(raw)
		if err != nil || got != want {
			t.Fatalf("raw %q: want %q, got %q err %v", raw, want, got, err)
		}
	}
	// The last two overflow int64 once multiplied and would wrap around to
	// 2 MiB and 2 KiB: the first of them is inside the range.
	for _, raw := range []string{
		"", "big", "1.5MiB", "63KiB", "33MiB", "-1", "2 MB",
		"17592186044418 MiB", "18014398509481986KiB",
	} {
		if _, err := spec.ParseAndValidate(raw); err == nil {
			t.Fatalf("raw %q: expected rejection", raw)
		}
	}
	_, err := spec.ParseAndValidate("33MiB")
	if err == nil || !strings.Contains(err.Error(), "64 KiB–32 MiB") {
		t.Fatalf("out-of-range error should name the range, got %v", err)
	}
}

func TestParseAndValidateList(t *testing.T) {
	options := []EnumOption{{Value: "tavily", Label: "Tavily"}, {Value: "kagi", Label: "Kagi"}}
	spec := FieldSpec{Name: "search_providers", Kind: KindList, Enum: options}

	for raw, want := range map[string]string{"kagi, tavily": "kagi,tavily", "tavily": "tavily", "": "", " , ": ""} {
		got, err := spec.ParseAndValidate(raw)
		if err != nil || got != want {
			t.Fatalf("raw %q: want %q, got %q err %v", raw, want, got, err)
		}
	}
	for _, raw := range []string{"bing", "kagi,kagi", "Kagi"} {
		if _, err := spec.ParseAndValidate(raw); err == nil {
			t.Fatalf("raw %q: expected rejection", raw)
		}
	}

	required := spec
	required.MinItems = 1
	if _, err := required.ParseAndValidate(""); err == nil {
		t.Fatalf("expected an empty list to be rejected when at least one entry is required")
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                              "0s",
		30 * time.Second:               "30s",
		90 * time.Second:               "1m30s",
		12 * time.Hour:                 "12h",
		time.Hour + 30*time.Minute:     "1h30m",
		720 * time.Hour:                "720h",
		1500 * time.Millisecond:        "1.5s",
		time.Hour + time.Second:        "1h0m1s",
		5*time.Minute + 0*time.Second:  "5m",
		24*time.Hour + 30*time.Second:  "24h0m30s",
		10*time.Minute + 5*time.Second: "10m5s",
	} {
		if got := FormatDuration(d); got != want {
			t.Fatalf("%v: want %q, got %q", d, want, got)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{
		98304:   "96 KiB",
		2 << 20: "2 MiB",
		1 << 20: "1 MiB",
		1000:    "1000 B",
		1536:    "1.5 KiB",
		0:       "0 B",
	} {
		if got := FormatBytes(n); got != want {
			t.Fatalf("%d: want %q, got %q", n, want, got)
		}
	}
}

func TestFormatValueForNewKinds(t *testing.T) {
	cases := []struct {
		spec FieldSpec
		raw  string
		want string
	}{
		{FieldSpec{Kind: KindInt, Unit: "messages"}, "15", "15 messages"},
		{FieldSpec{Kind: KindInt}, "6", "6"},
		{FieldSpec{Kind: KindDuration}, "0s", "0s"},
		{FieldSpec{Kind: KindDuration, ZeroLabel: "Off"}, "0s", "Off"},
		{FieldSpec{Kind: KindByteSize}, "98304", "96 KiB"},
		{FieldSpec{Kind: KindList, Enum: []EnumOption{{Value: "a", Label: "Alpha"}, {Value: "b", Label: "Beta"}}}, "b,a", "Beta, Alpha"},
		{FieldSpec{Kind: KindList, Enum: []EnumOption{{Value: "a", Label: "Alpha"}}}, "", "none"},
	}
	for _, c := range cases {
		if got := c.spec.FormatValue(c.raw); got != c.want {
			t.Fatalf("kind %d raw %q: want %q, got %q", c.spec.Kind, c.raw, c.want, got)
		}
	}
}

func TestConstraintsLine(t *testing.T) {
	cases := []struct {
		spec FieldSpec
		want string
	}{
		{FieldSpec{Kind: KindDuration, Min: 10_000, Max: 900_000, Default: "30s"}, "Range 10s–15m · default 30s"},
		{FieldSpec{Kind: KindInt, Min: 1, Max: 20, Default: "6"}, "Range 1–20 · default 6"},
		{FieldSpec{Kind: KindInt, Min: 0, Max: 200, Default: "15", Unit: "messages"}, "Range 0–200 messages · default 15 messages"},
		{FieldSpec{Kind: KindByteSize, Min: 8 << 10, Max: 1 << 20, Default: "98304"}, "Range 8 KiB–1 MiB · default 96 KiB"},
		{FieldSpec{Kind: KindDuration, Min: 0, Max: 3_600_000, Default: "30s", ZeroLabel: "Off"}, "Range 0s–1h (0s = Off) · default 30s"},
		{FieldSpec{Kind: KindEnum, Enum: []EnumOption{{Value: "info", Label: "Info"}}, Default: "info"}, "Default Info"},
		{FieldSpec{Kind: KindBool}, ""},
	}
	for _, c := range cases {
		if got := c.spec.ConstraintsLine(); got != c.want {
			t.Fatalf("kind %d: want %q, got %q", c.spec.Kind, c.want, got)
		}
	}
}
