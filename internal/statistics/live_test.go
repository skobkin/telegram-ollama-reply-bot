package statistics

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func liveTestGeneral(uptime string) GeneralSnapshot {
	return GeneralSnapshot{
		Uptime:        uptime,
		GroupRequests: 12,
		Mentions:      3,
		TotalTokens:   456,
		TotalCost:     0.25,
	}
}

func liveTestMemory() LiveStatus {
	return LiveStatus{
		History: &HistoryStatus{
			Backend:      "memory",
			Availability: AvailabilityStatus{State: "available"},
			Conversations: &ConversationTotals{
				Streams: 2, Messages: 10, ApproxBytes: 2048,
			},
			ImageCache: &ImageCacheTotals{Entries: 1, ApproxBytes: 100},
		},
		Alerts: &AlertsStatus{},
	}
}

// topLevelKeys returns the object's top-level keys in document order.
func topLevelKeys(t *testing.T, doc string) []string {
	t.Helper()

	dec := json.NewDecoder(strings.NewReader(doc))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("expected object start, got %v, %v", tok, err)
	}

	var keys []string

	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("read key: %v", err)
		}

		key, ok := tok.(string)
		if !ok {
			t.Fatalf("key is %T", tok)
		}

		keys = append(keys, key)

		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("skip value of %q: %v", key, err)
		}
	}

	return keys
}

func TestStatusJSONKeepsGeneralPrefix(t *testing.T) {
	t.Parallel()

	g := liveTestGeneral("5m0s")
	if got, want := StatusJSON(g, LiveStatus{}), GeneralJSON(g); got != want {
		t.Fatalf("empty live status must equal GeneralJSON\n got: %s\nwant: %s", got, want)
	}
}

func TestStatusJSONOrder(t *testing.T) {
	t.Parallel()

	g := liveTestGeneral("5m0s")
	got := topLevelKeys(t, StatusJSON(g, liveTestMemory()))
	want := append(topLevelKeys(t, GeneralJSON(g)), "history", "alerts")

	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v, want %v", got, want)
	}

	// The general block alone keeps the same prefix when only alerts are set.
	alertsOnly := topLevelKeys(t, StatusJSON(g, LiveStatus{Alerts: &AlertsStatus{}}))
	if last := alertsOnly[len(alertsOnly)-1]; last != "alerts" {
		t.Fatalf("last key = %q, want alerts", last)
	}
}

func TestStatusJSONMemoryShape(t *testing.T) {
	t.Parallel()

	out := StatusJSON(liveTestGeneral("5m0s"), liveTestMemory())

	for _, key := range []string{`"daemon"`, `"gate"`, `"outbox"`, `"conversations_error"`, `"image_cache_error"`, `"since"`, `"closed_since"`} {
		if strings.Contains(out, key) {
			t.Errorf("memory status must not render %s:\n%s", key, out)
		}
	}

	for _, want := range []string{`"backend": "memory"`, `"state": "available"`, `"old_messages_skipped": 0`, `"open": []`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s:\n%s", want, out)
		}
	}

	if !json.Valid([]byte(out)) {
		t.Fatalf("invalid JSON:\n%s", out)
	}
}

func TestStatusJSONErrorShape(t *testing.T) {
	t.Parallel()

	live := LiveStatus{History: &HistoryStatus{
		Backend:            "remote",
		Availability:       AvailabilityStatus{State: "unavailable"},
		ConversationsError: "timeout",
	}}
	out := StatusJSON(liveTestGeneral("5m0s"), live)

	if strings.Contains(out, `"conversations":`) {
		t.Errorf("conversations must be omitted on error:\n%s", out)
	}

	if !strings.Contains(out, `"conversations_error": "timeout"`) {
		t.Errorf("missing conversations_error:\n%s", out)
	}
}

func TestStatusJSONWorstCaseSize(t *testing.T) {
	t.Parallel()

	const maxInt64 = int64(9223372036854775807)

	const maxUint64 = uint64(18446744073709551615)

	now := time.Date(2026, 12, 11, 10, 11, 12, 0, time.UTC)
	live := LiveStatus{
		History: &HistoryStatus{
			Backend:      "remote",
			Availability: AvailabilityStatus{State: "unavailable", Since: now},
			Conversations: &ConversationTotals{
				Streams: 1 << 62, Messages: 1 << 62, ApproxBytes: maxInt64,
				StreamEvictions: maxInt64, TrimmedMessages: maxInt64,
				SummaryCommits: maxInt64, SummaryRejections: maxInt64,
			},
			ConversationsError: "incompatible",
			ImageCache: &ImageCacheTotals{
				Entries: 1 << 62, ApproxBytes: maxInt64, Hits: maxInt64,
				Misses: maxInt64, Evictions: maxInt64,
			},
			ImageCacheError: "epoch_changed",
			Daemon: &DaemonStatus{
				BuildVersion: strings.Repeat("v", 40), Epoch: "abcdef12",
				Uptime: "1234h5m6s", Error: "unavailable",
				EpochChanges: maxInt64, ObservedFailures: maxInt64,
			},
			Gate: &GateTotals{
				Closures: maxInt64, ClosedTotal: "1234h5m6s",
				ClosedSince: now, CatchUpUpdates: maxInt64,
			},
			Outbox: &OutboxTotals{
				Depth: 1 << 62, Bytes: maxInt64, Queued: maxInt64,
				Flushed: maxInt64, Dropped: maxInt64, Lost: maxInt64,
			},
			OldMessagesSkipped: maxInt64,
		},
		Alerts: &AlertsStatus{
			Open: []OpenAlert{
				{Key: "historyd.unavailable", Since: now, Notified: true, Resolving: true},
				{Key: "historyd.incompatible", Since: now, Notified: true, Resolving: true},
			},
			Raised: maxUint64, Resolved: maxUint64, Events: maxUint64,
			Sent: maxUint64, SendFailures: maxUint64, Undelivered: maxUint64,
		},
	}

	out := StatusJSON(liveTestGeneral("1234h5m6.123456789s"), live)
	msg := "Current bot stats:\n```json\n" + out + "\n```"

	// 4096 is the MarkdownV2 fallback limit; RichMessageCharLimit is 32768,
	// but the plain fallback must still carry the whole block.
	t.Logf("worst-case message: %d runes", utf8.RuneCountInString(msg))
	if n := utf8.RuneCountInString(msg); n > 4096 {
		t.Fatalf("worst-case /stats message is %d runes, limit 4096", n)
	}
}

func TestLiveHelpers(t *testing.T) {
	t.Parallel()

	if got := LiveDuration(90*time.Second + 400*time.Millisecond); got != "1m30s" {
		t.Errorf("LiveDuration = %q, want 1m30s", got)
	}

	if !LiveTime(time.Time{}).IsZero() {
		t.Error("zero time must stay zero")
	}

	zone := time.FixedZone("x", 3*3600)
	in := time.Date(2026, 12, 11, 13, 14, 15, 987654321, zone)
	got := LiveTime(in)

	if got.Location() != time.UTC || got.Nanosecond() != 0 || !got.Equal(in.Truncate(time.Second)) {
		t.Errorf("LiveTime = %v, want UTC second-precise instant %v", got, in.Truncate(time.Second))
	}
}
