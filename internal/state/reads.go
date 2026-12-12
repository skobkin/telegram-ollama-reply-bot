package state

import "time"

// MaxReadMessages caps the messages one bounded read returns, whatever limit
// the caller asks for: ReadRange, GetMessages, GetMessageWindow (per side),
// ListReplies, ScanBackward and Search. ReadTail is deliberately not capped: its
// limits come from operator settings and zero limits mean the whole context
// view. A caller that needs more reads again from the cursor it was given and
// acts only on what it was actually given.
const MaxReadMessages = 200

// RetainedInfo describes the retained raw history without its content.
type RetainedInfo struct {
	Count int
	// Oldest and Newest are the minimum and maximum CreatedAt of the retained
	// messages. Both are zero when nothing is retained or when any retained
	// message has no CreatedAt: exact bounds cannot be asserted then.
	Oldest, Newest time.Time
}

// Overview is a scope's summary and retention state without any message or
// summary text: it rides along with every bounded read, so it stays
// content-free. The summary text itself comes only with ReadTail and
// ReadRange (Tail.Summary, Range.Summary). A scope without a conversation
// yields the zero Overview.
type Overview struct {
	Retained RetainedInfo
	// HasSummary reports that a summary is committed.
	HasSummary bool
	// SummarizedThrough is the Seq of the last message the summary covers, 0
	// without a summary.
	SummarizedThrough int64
	// Unsummarized is the number of retained messages the summary does not
	// cover: all retained messages without a summary.
	Unsummarized int
	// FirstSeq and LastSeq are the Seq of the oldest and newest retained
	// message, 0 when nothing is retained.
	FirstSeq, LastSeq int64
	// Revision is the raw-history version (see ConversationSnapshot.Revision);
	// a summary built from a read is committed against the read's Revision.
	Revision int64
	// Gap reports retained-history loss after the summary's coverage (see
	// ConversationSnapshot.Gap).
	Gap bool
}

// TailQuery bounds a tail read. A zero limit means unlimited.
type TailQuery struct {
	// RecentLimit bounds the tail while no summary exists.
	RecentLimit int
	// SummaryTailLimit bounds the unsummarized tail while a summary exists.
	// Normal operation keeps that tail within the summarization window, but a
	// partial rebuild can leave a long unsummarized middle.
	SummaryTailLimit int
}

// Tail is the context view of a scope, read coherently: the overview, the
// committed summary and the recent messages, oldest first.
type Tail struct {
	Overview
	// Summary is the committed summary text, empty without a summary.
	Summary  string
	Messages []Message
}

// Range is a run of messages after a sequence number, oldest first, with the
// overview and the committed summary they were read with, so a summarizer can
// fold the new messages into it.
type Range struct {
	Overview
	// Summary is the committed summary text, empty without a summary.
	Summary  string
	Messages []Message
}

// TailStart returns the index in Messages where the tail read for q starts.
// Without a summary it is the last q.RecentLimit messages; with one, the
// messages after the summary's watermark, at most the last q.SummaryTailLimit.
// Every backend selects the tail this way.
func (s ConversationSnapshot) TailStart(q TailQuery) int {
	start := s.UnsummarizedStart()
	count := len(s.Messages)
	if s.EarlierSummary == "" {
		// No summary: with summarization disabled entirely (limit 0) the full
		// history stays available, as nothing omitted here ever returns via a
		// summary.
		if q.RecentLimit > 0 && count > q.RecentLimit {
			start = count - q.RecentLimit
		}
	} else if q.SummaryTailLimit > 0 && count-start > q.SummaryTailLimit {
		// Partial summary mid-rebuild: the committed prefix is covered by the
		// summary, so keep the view on the newest tail instead of the whole
		// unsummarized middle, which returns as summarization catches up.
		start = count - q.SummaryTailLimit
	}

	return start
}

// Window is a retained message with its retained neighbours, ordered by
// Telegram message ID (monotonic within a chat), independent of the order the
// messages were stored in. Messages without a positive ID take no part.
type Window struct {
	// Found reports whether the target is retained; without it the window is
	// empty and only Overview is set.
	Found  bool
	Target Message
	// Before and After are the nearest neighbours first, at most the counts
	// asked for and never more than MaxReadMessages each.
	Before, After []Message
	// StartReached and EndReached report that the window includes the oldest
	// or newest retained message with an ID. They say nothing about messages
	// that were never retained or were trimmed.
	StartReached, EndReached bool
	Overview                 Overview
}

// ScanFilter selects the messages a backward scan returns. All set conditions
// must hold; the zero filter selects every message.
type ScanFilter struct {
	// HasImage selects messages carrying an image.
	HasImage bool
	// HasURL selects messages whose text or quoted text contains "http://" or
	// "https://" in any letter case. It is a superset of what the URL fetch
	// policy can match: matching and trust decisions stay with the caller.
	HasURL bool
	// ExcludeOwn skips the bot's own messages (IsMe).
	ExcludeOwn bool
}

// ScanPage is one page of a backward scan, newest first.
type ScanPage struct {
	Messages []Message
	// NextBefore is the beforeSeq of the next page; 0 means no matching
	// message remains. Callers MUST stop on 0: a beforeSeq of 0 asks for the
	// newest messages again. A cursor is valid only within one paging loop: a
	// stream reset between pages may make the loop skip or repeat messages.
	NextBefore int64
}
