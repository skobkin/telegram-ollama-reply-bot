package historyd

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// Converters between the state types and the historyd.v1 wire types. They pass
// every field through unchanged in both directions, Seq, ChatID and TopicID
// included: only the engine assigns those. Go ints travel as int64 (int is 64
// bits on every supported target), string-typed enums stay strings, a zero
// time.Time is an unset Timestamp and a set one comes back in UTC. Empty
// repeated fields become nil slices on the state side. Validation is not done
// here (see validate.go): a converter never fails on content.

var (
	errUnknownAppendStatus   = fmt.Errorf("%w: unknown append status", state.ErrIncompatible)
	errUnknownReactionStatus = fmt.Errorf("%w: unknown reaction status", state.ErrIncompatible)
)

func toProtoTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}

	return timestamppb.New(t)
}

func toStateTime(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}

	return ts.AsTime()
}

func toProtoScope(s state.ConversationScope) *historydv1.Scope {
	return &historydv1.Scope{ChatId: s.ChatID, TopicId: int64(s.TopicID)}
}

// scopeFromProto converts a request scope. A missing scope or a zero chat ID
// cannot name a conversation and is ErrInvalid; a negative chat ID is a group.
func scopeFromProto(s *historydv1.Scope) (state.ConversationScope, error) {
	if s.GetChatId() == 0 {
		return state.ConversationScope{}, errMissingScope
	}

	return state.ConversationScope{ChatID: s.GetChatId(), TopicID: int(s.GetTopicId())}, nil
}

func toProtoIDs(ids []int) []int64 {
	if len(ids) == 0 {
		return nil
	}
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}

	return out
}

func toStateIDs(ids []int64) []int {
	if len(ids) == 0 {
		return nil
	}
	out := make([]int, len(ids))
	for i, id := range ids {
		out[i] = int(id)
	}

	return out
}

// toStateStrings returns nil for an empty list and a copy otherwise, so the
// state value never aliases the request.
func toStateStrings(s []string) []string {
	if len(s) == 0 {
		return nil
	}

	return append([]string(nil), s...)
}

func toProtoImageMeta(m *state.ImageMeta) *historydv1.ImageMeta {
	if m == nil {
		return nil
	}

	return &historydv1.ImageMeta{
		FileId:       m.FileID,
		FileUniqueId: m.FileUniqueID,
		Width:        int64(m.Width),
		Height:       int64(m.Height),
		FileSize:     int64(m.FileSize),
	}
}

func toStateImageMeta(m *historydv1.ImageMeta) *state.ImageMeta {
	if m == nil {
		return nil
	}

	return &state.ImageMeta{
		FileID:       m.GetFileId(),
		FileUniqueID: m.GetFileUniqueId(),
		Width:        int(m.GetWidth()),
		Height:       int(m.GetHeight()),
		FileSize:     int(m.GetFileSize()),
	}
}

// toProtoImageMetas converts a lookup list. A repeated proto field cannot hold
// nil, so a nil meta travels as an empty one: both are a miss.
func toProtoImageMetas(metas []*state.ImageMeta) []*historydv1.ImageMeta {
	if len(metas) == 0 {
		return nil
	}
	out := make([]*historydv1.ImageMeta, len(metas))
	for i, m := range metas {
		out[i] = toProtoImageMeta(m)
		if out[i] == nil {
			out[i] = &historydv1.ImageMeta{}
		}
	}

	return out
}

func toStateImageMetas(metas []*historydv1.ImageMeta) []*state.ImageMeta {
	if len(metas) == 0 {
		return nil
	}
	out := make([]*state.ImageMeta, len(metas))
	for i, m := range metas {
		out[i] = toStateImageMeta(m)
	}

	return out
}

// toStateDescriptions converts an ImageStore.GetMany result, which is never
// nil.
func toStateDescriptions(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}

	return out
}

func toProtoAttachment(a *state.Attachment) *historydv1.Attachment {
	if a == nil {
		return nil
	}

	return &historydv1.Attachment{Kind: string(a.Kind), Label: a.Label}
}

func toStateAttachment(a *historydv1.Attachment) *state.Attachment {
	if a == nil {
		return nil
	}

	return &state.Attachment{Kind: state.AttachmentKind(a.GetKind()), Label: a.GetLabel()}
}

func toProtoReaction(r state.Reaction) *historydv1.Reaction {
	return &historydv1.Reaction{
		UserId:    r.UserID,
		Name:      r.Name,
		Username:  r.Username,
		Emoji:     r.Emoji,
		UpdatedAt: toProtoTime(r.UpdatedAt),
	}
}

func toStateReaction(r *historydv1.Reaction) state.Reaction {
	if r == nil {
		return state.Reaction{}
	}

	return state.Reaction{
		UserID:    r.GetUserId(),
		Name:      r.GetName(),
		Username:  r.GetUsername(),
		Emoji:     r.GetEmoji(),
		UpdatedAt: toStateTime(r.GetUpdatedAt()),
	}
}

func toProtoReactions(rs []state.Reaction) []*historydv1.Reaction {
	if len(rs) == 0 {
		return nil
	}
	out := make([]*historydv1.Reaction, len(rs))
	for i, r := range rs {
		out[i] = toProtoReaction(r)
	}

	return out
}

func toStateReactions(rs []*historydv1.Reaction) []state.Reaction {
	if len(rs) == 0 {
		return nil
	}
	out := make([]state.Reaction, len(rs))
	for i, r := range rs {
		out[i] = toStateReaction(r)
	}

	return out
}

func toProtoMessage(m state.Message) *historydv1.Message {
	out := &historydv1.Message{
		Name:          m.Name,
		Username:      m.Username,
		Text:          m.Text,
		IsMe:          m.IsMe,
		IsUserRequest: m.IsUserRequest,
		HasImage:      m.HasImage,
		Image:         m.Image,
		ImageMeta:     toProtoImageMeta(m.ImageMeta),
		Attachment:    toProtoAttachment(m.Attachment),
		ChatId:        m.ChatID,
		TopicId:       int64(m.TopicID),
		MessageId:     int64(m.MessageID),
		FromId:        m.FromID,
		SharedSender:  m.SharedSender,
		CreatedAt:     toProtoTime(m.CreatedAt),
		Reactions:     toProtoReactions(m.Reactions),
		Seq:           m.Seq,
	}
	if m.ReplyTo != nil {
		out.ReplyTo = toProtoMessage(*m.ReplyTo)
	}

	return out
}

// toStateMessage converts a message; a nil message is the zero message. The
// ReplyTo depth is bounded by validation before conversion.
func toStateMessage(m *historydv1.Message) state.Message {
	if m == nil {
		return state.Message{}
	}
	out := state.Message{
		Name:          m.GetName(),
		Username:      m.GetUsername(),
		Text:          m.GetText(),
		IsMe:          m.GetIsMe(),
		IsUserRequest: m.GetIsUserRequest(),
		HasImage:      m.GetHasImage(),
		Image:         m.GetImage(),
		ImageMeta:     toStateImageMeta(m.GetImageMeta()),
		Attachment:    toStateAttachment(m.GetAttachment()),
		ChatID:        m.GetChatId(),
		TopicID:       int(m.GetTopicId()),
		MessageID:     int(m.GetMessageId()),
		FromID:        m.GetFromId(),
		SharedSender:  m.GetSharedSender(),
		CreatedAt:     toStateTime(m.GetCreatedAt()),
		Reactions:     toStateReactions(m.GetReactions()),
		Seq:           m.GetSeq(),
	}
	if m.GetReplyTo() != nil {
		reply := toStateMessage(m.GetReplyTo())
		out.ReplyTo = &reply
	}

	return out
}

func toProtoMessages(ms []state.Message) []*historydv1.Message {
	if len(ms) == 0 {
		return nil
	}
	out := make([]*historydv1.Message, len(ms))
	for i, m := range ms {
		out[i] = toProtoMessage(m)
	}

	return out
}

func toStateMessages(ms []*historydv1.Message) []state.Message {
	if len(ms) == 0 {
		return nil
	}
	out := make([]state.Message, len(ms))
	for i, m := range ms {
		out[i] = toStateMessage(m)
	}

	return out
}

func toProtoOverview(o state.Overview) *historydv1.Overview {
	return &historydv1.Overview{
		Retained: &historydv1.RetainedInfo{
			Count:  int64(o.Retained.Count),
			Oldest: toProtoTime(o.Retained.Oldest),
			Newest: toProtoTime(o.Retained.Newest),
		},
		HasSummary:        o.HasSummary,
		SummarizedThrough: o.SummarizedThrough,
		Unsummarized:      int64(o.Unsummarized),
		FirstSeq:          o.FirstSeq,
		LastSeq:           o.LastSeq,
		Revision:          o.Revision,
		Gap:               o.Gap,
	}
}

func toStateOverview(o *historydv1.Overview) state.Overview {
	if o == nil {
		return state.Overview{}
	}

	return state.Overview{
		Retained: state.RetainedInfo{
			Count:  int(o.GetRetained().GetCount()),
			Oldest: toStateTime(o.GetRetained().GetOldest()),
			Newest: toStateTime(o.GetRetained().GetNewest()),
		},
		HasSummary:        o.GetHasSummary(),
		SummarizedThrough: o.GetSummarizedThrough(),
		Unsummarized:      int(o.GetUnsummarized()),
		FirstSeq:          o.GetFirstSeq(),
		LastSeq:           o.GetLastSeq(),
		Revision:          o.GetRevision(),
		Gap:               o.GetGap(),
	}
}

func toProtoTailQuery(q state.TailQuery) *historydv1.TailQuery {
	return &historydv1.TailQuery{
		RecentLimit:      int64(q.RecentLimit),
		SummaryTailLimit: int64(q.SummaryTailLimit),
	}
}

func toStateTailQuery(q *historydv1.TailQuery) state.TailQuery {
	return state.TailQuery{
		RecentLimit:      int(q.GetRecentLimit()),
		SummaryTailLimit: int(q.GetSummaryTailLimit()),
	}
}

func toProtoTail(t state.Tail) *historydv1.Tail {
	return &historydv1.Tail{
		Overview: toProtoOverview(t.Overview),
		Summary:  t.Summary,
		Messages: toProtoMessages(t.Messages),
	}
}

func toStateTail(t *historydv1.Tail) state.Tail {
	return state.Tail{
		Overview: toStateOverview(t.GetOverview()),
		Summary:  t.GetSummary(),
		Messages: toStateMessages(t.GetMessages()),
	}
}

func toProtoRange(r state.Range) *historydv1.Range {
	return &historydv1.Range{
		Overview: toProtoOverview(r.Overview),
		Summary:  r.Summary,
		Messages: toProtoMessages(r.Messages),
	}
}

func toStateRange(r *historydv1.Range) state.Range {
	return state.Range{
		Overview: toStateOverview(r.GetOverview()),
		Summary:  r.GetSummary(),
		Messages: toStateMessages(r.GetMessages()),
	}
}

func toProtoWindow(w state.Window) *historydv1.Window {
	return &historydv1.Window{
		Found:        w.Found,
		Target:       toProtoMessage(w.Target),
		Before:       toProtoMessages(w.Before),
		After:        toProtoMessages(w.After),
		StartReached: w.StartReached,
		EndReached:   w.EndReached,
		Overview:     toProtoOverview(w.Overview),
	}
}

func toStateWindow(w *historydv1.Window) state.Window {
	return state.Window{
		Found:        w.GetFound(),
		Target:       toStateMessage(w.GetTarget()),
		Before:       toStateMessages(w.GetBefore()),
		After:        toStateMessages(w.GetAfter()),
		StartReached: w.GetStartReached(),
		EndReached:   w.GetEndReached(),
		Overview:     toStateOverview(w.GetOverview()),
	}
}

func toProtoScanFilter(f state.ScanFilter) *historydv1.ScanFilter {
	return &historydv1.ScanFilter{HasImage: f.HasImage, HasUrl: f.HasURL, ExcludeOwn: f.ExcludeOwn}
}

func toStateScanFilter(f *historydv1.ScanFilter) state.ScanFilter {
	return state.ScanFilter{HasImage: f.GetHasImage(), HasURL: f.GetHasUrl(), ExcludeOwn: f.GetExcludeOwn()}
}

func toProtoScanPage(p state.ScanPage) *historydv1.ScanPage {
	return &historydv1.ScanPage{Messages: toProtoMessages(p.Messages), NextBefore: p.NextBefore}
}

func toStateScanPage(p *historydv1.ScanPage) state.ScanPage {
	return state.ScanPage{Messages: toStateMessages(p.GetMessages()), NextBefore: p.GetNextBefore()}
}

func toProtoSearchQuery(q state.HistorySearchQuery) *historydv1.SearchQuery {
	return &historydv1.SearchQuery{
		Keywords:  q.Keywords,
		MatchMode: string(q.MatchMode),
		Limit:     int64(q.Limit),
	}
}

func toStateSearchQuery(q *historydv1.SearchQuery) state.HistorySearchQuery {
	return state.HistorySearchQuery{
		Keywords:  toStateStrings(q.GetKeywords()),
		MatchMode: state.HistorySearchMatchMode(q.GetMatchMode()),
		Limit:     int(q.GetLimit()),
	}
}

func toProtoSearchResult(r state.SearchResult) *historydv1.SearchResult {
	out := &historydv1.SearchResult{Searched: int64(r.Searched)}
	if len(r.Matches) > 0 {
		out.Matches = make([]*historydv1.SearchMatch, len(r.Matches))
		for i, m := range r.Matches {
			out.Matches[i] = &historydv1.SearchMatch{
				Message:         toProtoMessage(m.Message),
				Score:           int64(m.Score),
				MatchKind:       m.MatchKind,
				MatchedKeywords: m.MatchedKeywords,
			}
		}
	}

	return out
}

func toStateSearchResult(r *historydv1.SearchResult) state.SearchResult {
	out := state.SearchResult{Searched: int(r.GetSearched())}
	if matches := r.GetMatches(); len(matches) > 0 {
		out.Matches = make([]state.HistorySearchMatch, len(matches))
		for i, m := range matches {
			out.Matches[i] = state.HistorySearchMatch{
				Message:         toStateMessage(m.GetMessage()),
				Score:           int(m.GetScore()),
				MatchKind:       m.GetMatchKind(),
				MatchedKeywords: toStateStrings(m.GetMatchedKeywords()),
			}
		}
	}

	return out
}

func toProtoSummaryCommit(c state.SummaryCommit) *historydv1.SummaryCommit {
	return &historydv1.SummaryCommit{
		Text:       c.Text,
		FromSeq:    c.FromSeq,
		ThroughSeq: c.ThroughSeq,
		Revision:   c.Revision,
	}
}

func toStateSummaryCommit(c *historydv1.SummaryCommit) state.SummaryCommit {
	return state.SummaryCommit{
		Text:       c.GetText(),
		FromSeq:    c.GetFromSeq(),
		ThroughSeq: c.GetThroughSeq(),
		Revision:   c.GetRevision(),
	}
}

func toProtoConversationStats(s state.ConversationStats) *historydv1.ConversationStats {
	return &historydv1.ConversationStats{
		Streams:           int64(s.Streams),
		Messages:          int64(s.Messages),
		ApproxBytes:       s.ApproxBytes,
		StreamEvictions:   s.StreamEvictions,
		TrimmedMessages:   s.TrimmedMessages,
		SummaryCommits:    s.SummaryCommits,
		SummaryRejections: s.SummaryRejections,
	}
}

func toStateConversationStats(s *historydv1.ConversationStats) state.ConversationStats {
	return state.ConversationStats{
		Streams:           int(s.GetStreams()),
		Messages:          int(s.GetMessages()),
		ApproxBytes:       s.GetApproxBytes(),
		StreamEvictions:   s.GetStreamEvictions(),
		TrimmedMessages:   s.GetTrimmedMessages(),
		SummaryCommits:    s.GetSummaryCommits(),
		SummaryRejections: s.GetSummaryRejections(),
	}
}

func toProtoImageStats(s state.ImageStats) *historydv1.ImageStats {
	return &historydv1.ImageStats{
		Entries:     int64(s.Entries),
		ApproxBytes: s.ApproxBytes,
		Hits:        s.Hits,
		Misses:      s.Misses,
		Evictions:   s.Evictions,
	}
}

func toStateImageStats(s *historydv1.ImageStats) state.ImageStats {
	return state.ImageStats{
		Entries:     int(s.GetEntries()),
		ApproxBytes: s.GetApproxBytes(),
		Hits:        s.GetHits(),
		Misses:      s.GetMisses(),
		Evictions:   s.GetEvictions(),
	}
}

// toProtoAppendStatus maps a Go status; an unknown one becomes UNSPECIFIED,
// which the receiving side rejects.
func toProtoAppendStatus(s state.AppendStatus) historydv1.AppendStatus {
	switch s {
	case state.AppendStored:
		return historydv1.AppendStatus_APPEND_STATUS_STORED
	case state.AppendAlreadyPresent:
		return historydv1.AppendStatus_APPEND_STATUS_ALREADY_PRESENT
	default:
		return historydv1.AppendStatus_APPEND_STATUS_UNSPECIFIED
	}
}

// toStateAppendStatus maps a wire status; UNSPECIFIED or an unknown value is
// a protocol mismatch (ErrIncompatible).
func toStateAppendStatus(s historydv1.AppendStatus) (state.AppendStatus, error) {
	switch s {
	case historydv1.AppendStatus_APPEND_STATUS_STORED:
		return state.AppendStored, nil
	case historydv1.AppendStatus_APPEND_STATUS_ALREADY_PRESENT:
		return state.AppendAlreadyPresent, nil
	default:
		return 0, errUnknownAppendStatus
	}
}

// toProtoReactionStatus maps a Go status; an unknown one becomes UNSPECIFIED,
// which the receiving side rejects.
func toProtoReactionStatus(s state.ReactionStatus) historydv1.ReactionStatus {
	switch s {
	case state.ReactionTargetMissing:
		return historydv1.ReactionStatus_REACTION_STATUS_TARGET_MISSING
	case state.ReactionApplied:
		return historydv1.ReactionStatus_REACTION_STATUS_APPLIED
	case state.ReactionUnchanged:
		return historydv1.ReactionStatus_REACTION_STATUS_UNCHANGED
	case state.ReactionStale:
		return historydv1.ReactionStatus_REACTION_STATUS_STALE
	default:
		return historydv1.ReactionStatus_REACTION_STATUS_UNSPECIFIED
	}
}

// toStateReactionStatus maps a wire status; UNSPECIFIED or an unknown value is
// a protocol mismatch (ErrIncompatible).
func toStateReactionStatus(s historydv1.ReactionStatus) (state.ReactionStatus, error) {
	switch s {
	case historydv1.ReactionStatus_REACTION_STATUS_TARGET_MISSING:
		return state.ReactionTargetMissing, nil
	case historydv1.ReactionStatus_REACTION_STATUS_APPLIED:
		return state.ReactionApplied, nil
	case historydv1.ReactionStatus_REACTION_STATUS_UNCHANGED:
		return state.ReactionUnchanged, nil
	case historydv1.ReactionStatus_REACTION_STATUS_STALE:
		return state.ReactionStale, nil
	default:
		return 0, errUnknownReactionStatus
	}
}
