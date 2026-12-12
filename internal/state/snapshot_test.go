package state

import "testing"

func TestUnsummarizedStart(t *testing.T) {
	t.Parallel()

	retained := []Message{{Seq: 5}, {Seq: 6}, {Seq: 7}}
	cases := []struct {
		name     string
		snapshot ConversationSnapshot
		want     int
	}{
		{name: "no summary", snapshot: ConversationSnapshot{Messages: retained}, want: 0},
		{name: "no summary ignores a stray watermark", snapshot: ConversationSnapshot{Messages: retained, SummarizedThrough: 6}, want: 0},
		{name: "watermark inside the retained run", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 5}, want: 1},
		{name: "watermark before the retained run", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 2}, want: 0},
		{name: "everything covered", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 7}, want: 3},
		{name: "summary without retained messages", snapshot: ConversationSnapshot{EarlierSummary: "s", SummarizedThrough: 9}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.snapshot.UnsummarizedStart(); got != tc.want {
				t.Fatalf("UnsummarizedStart() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestTailStart(t *testing.T) {
	t.Parallel()

	retained := []Message{{Seq: 5}, {Seq: 6}, {Seq: 7}, {Seq: 8}, {Seq: 9}}
	cases := []struct {
		name     string
		snapshot ConversationSnapshot
		query    TailQuery
		want     int
	}{
		{name: "no summary, recent limit", snapshot: ConversationSnapshot{Messages: retained}, query: TailQuery{RecentLimit: 2, SummaryTailLimit: 1}, want: 3},
		{name: "no summary, limit beyond retention", snapshot: ConversationSnapshot{Messages: retained}, query: TailQuery{RecentLimit: 9}, want: 0},
		{name: "no summary, unlimited", snapshot: ConversationSnapshot{Messages: retained}, query: TailQuery{}, want: 0},
		{name: "summary ignores the recent limit", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 6}, query: TailQuery{RecentLimit: 1}, want: 2},
		{name: "summary tail within the clamp", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 6}, query: TailQuery{SummaryTailLimit: 3}, want: 2},
		{name: "summary tail clamped", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 5}, query: TailQuery{SummaryTailLimit: 2}, want: 3},
		{name: "watermark before the retained run", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 2}, query: TailQuery{SummaryTailLimit: 10}, want: 0},
		{name: "everything covered", snapshot: ConversationSnapshot{Messages: retained, EarlierSummary: "s", SummarizedThrough: 9}, query: TailQuery{RecentLimit: 2, SummaryTailLimit: 2}, want: 5},
		{name: "empty", snapshot: ConversationSnapshot{}, query: TailQuery{RecentLimit: 2}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.snapshot.TailStart(tc.query); got != tc.want {
				t.Fatalf("TailStart(%+v) = %d, want %d", tc.query, got, tc.want)
			}
		})
	}
}
