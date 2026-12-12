package bot

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/state/memory"
	"telegram-ollama-reply-bot/internal/statistics"

	tg "github.com/mymmrac/telego"
)

// hookedSummarizer records every summarize input like countingSummarizer and
// runs before (with the 1-based call number) while the call is in flight, so a
// test can change history between the chunks of one pass.
type hookedSummarizer struct {
	countingSummarizer
	before func(call int)
}

func (s *hookedSummarizer) Summarize(ctx context.Context, scope llm.PromptScope, prompt, instructions string) (string, *llm.TokenUsage, error) {
	if s.before != nil {
		s.before(len(s.inputs) + 1)
	}

	return s.countingSummarizer.Summarize(ctx, scope, prompt, instructions)
}

func (s *hookedSummarizer) SummarizeSilent(ctx context.Context, scope llm.PromptScope, text string, instructions string) (string, *llm.TokenUsage, error) {
	return s.Summarize(ctx, scope, text, instructions)
}

var chunkTestScope = state.ConversationScope{ChatID: 100500}

var chunkTestTrigger = tg.Message{MessageID: 1, Chat: tg.Chat{ID: 100500, Type: tg.ChatTypePrivate}}

// markedMessage is a bulky message whose text names its sequence number in a
// fixed width, so every one is charged the same bytes.
func markedMessage(seq int) state.Message {
	return state.Message{Text: seqMarker(seq) + strings.Repeat("padding ", 180), FromID: 1, MessageID: 100 + seq}
}

func seqMarker(seq int) string {
	return fmt.Sprintf("marker-%02d ", seq)
}

// newFullTrimmingStore returns a store holding messages 1..retained exactly at
// its byte limit: every further marked message trims exactly one from the head.
func newFullTrimmingStore(t *testing.T, retained int) state.ConversationStore {
	t.Helper()

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	probe := memory.New(memory.Config{}, discard).Conversations()
	for seq := 1; seq <= retained; seq++ {
		mustAppend(t, probe, chunkTestScope, markedMessage(seq))
	}
	limit := mustSnapshot(t, probe, chunkTestScope).ApproxBytes + 100

	store := memory.New(memory.Config{HistoryMaxBytes: limit}, discard).Conversations()
	for seq := 1; seq <= retained; seq++ {
		mustAppend(t, store, chunkTestScope, markedMessage(seq))
	}
	if got := mustSnapshot(t, store, chunkTestScope).Messages; len(got) != retained || got[0].Seq != 1 {
		t.Fatalf("setup must retain messages 1..%d, retained %d", retained, len(got))
	}

	return store
}

// chunkTestBot is a bot with the history window and threshold of its
// settings snapshot fixed, so the tests summarize with one call.
type chunkTestBot struct {
	*Bot
	runtime adminconfig.RuntimeSettings
}

// summarize runs one non-silent summarization pass with the fixed settings.
func (b chunkTestBot) summarize(ctx context.Context, message tg.Message) {
	b.maybeSummarizeHistory(ctx, message, false, b.runtime, llmcontext.ImageRecognition{})
}

func newChunkTestBot(store state.ConversationStore, summarizer llmSummarizer, logs io.Writer, limit, threshold int) chunkTestBot {
	return chunkTestBot{
		Bot: &Bot{
			ctx:     context.Background(),
			logger:  slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			history: store,
			stats:   statistics.NewCollector(statistics.Config{}),
			llm:     summarizer,
		},
		runtime: historyRuntime(limit, threshold),
	}
}

func requireQuietLogs(t *testing.T, logs *safeBuffer) {
	t.Helper()

	if out := logs.String(); strings.Contains(out, "level=WARN") || strings.Contains(out, "level=ERROR") {
		t.Fatalf("a routine stop was logged above debug:\n%s", out)
	}
}

// TestSummarizerNeverFoldsTheRawWindow proves a pass folds exactly the messages
// before the raw window it saw at its start, while trims and appends between
// its chunks shift the stream under it: no summary ever carries a message of
// that window or one appended during the pass.
func TestSummarizerNeverFoldsTheRawWindow(t *testing.T) {
	t.Parallel()

	store := newFullTrimmingStore(t, 10)
	next := 11
	summarizer := &hookedSummarizer{before: func(int) {
		// Each append trims one message from the head.
		mustAppend(t, store, chunkTestScope, markedMessage(next))
		next++
	}}
	logs := &safeBuffer{}
	// limit 3, threshold 2: messages 1..7 are folded in chunks of two, 8..10
	// stay raw.
	testBot := newChunkTestBot(store, summarizer, logs, 3, 2)

	testBot.summarize(context.Background(), chunkTestTrigger)

	if len(summarizer.inputs) != 4 {
		t.Fatalf("summarizer ran %d times, want chunks 1-2, 3-4, 5-6, 7", len(summarizer.inputs))
	}
	for i, input := range summarizer.inputs {
		for seq := 8; seq < next; seq++ {
			if strings.Contains(input, seqMarker(seq)) {
				t.Fatalf("chunk %d folded message %d of the raw window or appended during the pass", i+1, seq)
			}
		}
	}
	if !strings.Contains(summarizer.inputs[3], seqMarker(7)) {
		t.Fatal("the last chunk must fold message 7")
	}
	after := mustSnapshot(t, store, chunkTestScope)
	if after.SummarizedThrough != 7 || after.Gap {
		t.Fatalf("summary through %d gap %v, want through 7 without a gap", after.SummarizedThrough, after.Gap)
	}
	if after.Messages[0].Seq < 4 {
		t.Fatalf("setup must have trimmed the head during the pass, first retained %d", after.Messages[0].Seq)
	}
	requireQuietLogs(t, logs)
}

// TestSummarizerStopsPassWhenTrimBetweenChunksLosesMessages proves a trim that
// removes not yet folded messages between two chunks ends the pass quietly,
// and the next pass rebuilds from the first retained message with the loss
// recorded.
func TestSummarizerStopsPassWhenTrimBetweenChunksLosesMessages(t *testing.T) {
	t.Parallel()

	store := newFullTrimmingStore(t, 10)
	summarizer := &hookedSummarizer{before: func(call int) {
		if call != 1 {
			return
		}
		// Four appends trim messages 1..4 while chunk 1-2 is generated.
		for seq := 11; seq <= 14; seq++ {
			mustAppend(t, store, chunkTestScope, markedMessage(seq))
		}
	}}
	logs := &safeBuffer{}
	testBot := newChunkTestBot(store, summarizer, logs, 3, 2)

	testBot.summarize(context.Background(), chunkTestTrigger)

	if len(summarizer.inputs) != 1 {
		t.Fatalf("summarizer ran %d times, want the pass to stop after the trim", len(summarizer.inputs))
	}
	first := mustSnapshot(t, store, chunkTestScope)
	if first.Messages[0].Seq != 5 {
		t.Fatalf("setup must trim messages 1..4, first retained %d", first.Messages[0].Seq)
	}
	if first.SummarizedThrough != 2 || !first.Gap {
		t.Fatalf("first pass: summary through %d gap %v, want through 2 with the gap", first.SummarizedThrough, first.Gap)
	}
	requireQuietLogs(t, logs)

	// The next pass starts from the first retained message: 5..11 folded,
	// 12..14 raw.
	testBot.summarize(context.Background(), chunkTestTrigger)

	if len(summarizer.inputs) != 5 {
		t.Fatalf("summarizer ran %d times in total, want 1 + chunks 5-6, 7-8, 9-10, 11", len(summarizer.inputs))
	}
	if rebuild := summarizer.inputs[1]; !strings.Contains(rebuild, "chunk summary") || !strings.Contains(rebuild, seqMarker(5)) {
		t.Fatal("the rebuild must fold the previous summary with the first retained message")
	}
	second := mustSnapshot(t, store, chunkTestScope)
	if second.SummarizedThrough != 11 || !second.Gap {
		t.Fatalf("second pass: summary through %d gap %v, want through 11 with the loss recorded", second.SummarizedThrough, second.Gap)
	}
	requireQuietLogs(t, logs)
}

// TestSummarizerStopsPassOnStaleChunkCommit proves a chunk whose commit is
// stale ends the pass without further LLM calls, at debug level only.
func TestSummarizerStopsPassOnStaleChunkCommit(t *testing.T) {
	t.Parallel()

	logs := &safeBuffer{}
	base := newMemoryConversationStore()
	testBot, summarizer, message := summarizerHarness(t, base, logs)
	// Enough backlog for several chunks: limit 2, threshold 1.
	for i := 0; i < 6; i++ {
		mustAppend(t, base, chunkTestScope, state.Message{Text: "more", FromID: 1, MessageID: 40 + i})
	}
	stale := &staleSummaryHistory{ConversationStore: base}
	testBot.history = stale

	testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

	if !stale.called.Load() {
		t.Fatal("commit was never attempted")
	}
	if len(summarizer.inputs) != 1 {
		t.Fatalf("summarizer ran %d times, want the pass to stop after the stale commit", len(summarizer.inputs))
	}
	requireQuietLogs(t, logs)
}

// watermarkMovingHistory commits a summary of its own just before the second
// ReadRange, as a concurrent summarizer would.
type watermarkMovingHistory struct {
	state.ConversationStore
	t      *testing.T
	ranges atomic.Int32
}

func (s *watermarkMovingHistory) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	if s.ranges.Add(1) == 2 {
		snapshot := mustSnapshot(s.t, s.ConversationStore, scope)
		commit := state.SummaryCommit{Text: "concurrent", FromSeq: afterSeq + 1, ThroughSeq: afterSeq + 2, Revision: snapshot.Revision}
		if err := s.SetEarlierSummary(ctx, scope, commit); err != nil {
			s.t.Errorf("concurrent commit: %v", err)
		}
	}

	return s.ConversationStore.ReadRange(ctx, scope, afterSeq, limit)
}

// TestSummarizerStopsWhenWatermarkMovesBetweenChunks proves a chunk whose read
// shows a watermark other than the one the pass left is not summarized: the
// summary it would fold into is no longer the one the pass committed.
func TestSummarizerStopsWhenWatermarkMovesBetweenChunks(t *testing.T) {
	t.Parallel()

	logs := &safeBuffer{}
	base := newMemoryConversationStore()
	testBot, summarizer, message := summarizerHarness(t, base, logs)
	for i := 0; i < 6; i++ {
		mustAppend(t, base, chunkTestScope, state.Message{Text: "more", FromID: 1, MessageID: 40 + i})
	}
	testBot.history = &watermarkMovingHistory{ConversationStore: base, t: t}

	testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

	if len(summarizer.inputs) != 1 {
		t.Fatalf("summarizer ran %d times, want the pass to stop when the watermark moved", len(summarizer.inputs))
	}
	if after := mustSnapshot(t, base, chunkTestScope); after.EarlierSummary != "concurrent" || after.SummarizedThrough != 3 {
		t.Fatalf("summary = %q through %d, want the concurrent one through 3", after.EarlierSummary, after.SummarizedThrough)
	}
	requireQuietLogs(t, logs)
}

// shortRangeHistory returns at most max messages per ReadRange, as a store
// capping a read below what was asked does, and records every commit.
type shortRangeHistory struct {
	state.ConversationStore
	max     int
	commits [][2]int64
}

func (s *shortRangeHistory) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	got, err := s.ConversationStore.ReadRange(ctx, scope, afterSeq, limit)
	if len(got.Messages) > s.max {
		got.Messages = got.Messages[:s.max]
	}

	return got, err
}

func (s *shortRangeHistory) SetEarlierSummary(ctx context.Context, scope state.ConversationScope, commit state.SummaryCommit) error {
	s.commits = append(s.commits, [2]int64{commit.FromSeq, commit.ThroughSeq})

	return s.ConversationStore.SetEarlierSummary(ctx, scope, commit)
}

// TestSummarizerCommitsOnlyWhatTheReadReturned proves every summary covers
// exactly the messages the store handed out, not the range the pass asked
// for: a short read is folded and committed as it is, and the pass reads on
// from there.
func TestSummarizerCommitsOnlyWhatTheReadReturned(t *testing.T) {
	t.Parallel()

	base := newMemoryConversationStore()
	for i := 0; i < 21; i++ {
		mustAppend(t, base, chunkTestScope, state.Message{Text: fmt.Sprintf("filler message number %d", i), FromID: 1, MessageID: 100 + i})
	}
	summarizer := &countingSummarizer{}
	history := &shortRangeHistory{ConversationStore: base, max: 2}
	// The ordinary crossing asks for messages 1..6 in one request.
	testBot := newChunkTestBot(history, summarizer, io.Discard, 15, 5)

	testBot.summarize(context.Background(), chunkTestTrigger)

	for i, input := range summarizer.inputs {
		if got := strings.Count(input, "filler message"); got != 2 {
			t.Fatalf("request %d carried %d messages, want the two the read returned", i+1, got)
		}
	}
	want := [][2]int64{{1, 2}, {3, 4}, {5, 6}}
	if !slices.Equal(history.commits, want) {
		t.Fatalf("commits = %v, want %v", history.commits, want)
	}
	if after := mustSnapshot(t, base, chunkTestScope); after.SummarizedThrough != 6 {
		t.Fatalf("summary through %d, want through 6", after.SummarizedThrough)
	}
}

// recreatingHistory resets the scope and appends three fresh messages just
// before the first ReadRange, as a /reset racing the pass would.
type recreatingHistory struct {
	state.ConversationStore
	t      *testing.T
	ranges atomic.Int32
}

func (s *recreatingHistory) ReadRange(ctx context.Context, scope state.ConversationScope, afterSeq int64, limit int) (state.Range, error) {
	if s.ranges.Add(1) == 1 {
		if err := s.Reset(ctx, scope); err != nil {
			s.t.Errorf("Reset: %v", err)
		}
		for i := 0; i < 3; i++ {
			mustAppend(s.t, s.ConversationStore, scope, state.Message{Text: "fresh", FromID: 1, MessageID: 90 + i})
		}
	}

	return s.ConversationStore.ReadRange(ctx, scope, afterSeq, limit)
}

// TestSummarizerKeepsTheRawWindowOfAStreamRecreatedDuringThePass proves a
// pass never folds the raw window of a stream reset and recreated shorter
// under it, although the new stream's numbering lines up with the range the
// pass planned.
func TestSummarizerKeepsTheRawWindowOfAStreamRecreatedDuringThePass(t *testing.T) {
	t.Parallel()

	logs := &safeBuffer{}
	base := newMemoryConversationStore()
	// Five messages, limit 2, threshold 1: the pass plans to fold 1..3 in
	// chunks of one; the recreated stream has only 1..3, of which 2..3 are
	// its raw window.
	testBot, summarizer, message := summarizerHarness(t, base, logs)
	testBot.history = &recreatingHistory{ConversationStore: base, t: t}

	testBot.maybeSummarizeHistory(context.Background(), message, false, historyRuntime(2, 1), llmcontext.ImageRecognition{})

	if len(summarizer.inputs) != 1 {
		t.Fatalf("summarizer ran %d times, want only message 1 of the recreated stream folded", len(summarizer.inputs))
	}
	if after := mustSnapshot(t, base, chunkTestScope); after.SummarizedThrough != 1 || len(after.Messages) != 3 {
		t.Fatalf("recreated stream summarized through %d with %d messages, want through 1 of 3", after.SummarizedThrough, len(after.Messages))
	}
	requireQuietLogs(t, logs)
}
