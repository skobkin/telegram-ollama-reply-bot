package historyd

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/state"
)

// filler sets every field of a value to a distinct non-zero value. It fails
// the test on a kind it cannot fill, so a new state field of an unknown shape
// forces this helper (and the converters) to be updated.
type filler struct {
	t *testing.T
	n int
}

var timeType = reflect.TypeFor[time.Time]()

// fillNew returns a fully filled T.
func fillNew[T any](t *testing.T) T {
	t.Helper()
	var v T
	f := &filler{t: t}
	f.fill(reflect.ValueOf(&v).Elem(), reflect.TypeFor[T]().Name(), 0)

	return v
}

func (f *filler) next() int {
	f.n++

	return f.n
}

// maxNesting bounds recursive types (Message.ReplyTo): the top-level message
// gets a filled ReplyTo whose own ReplyTo stays nil.
const maxNesting = 1

func (f *filler) fill(v reflect.Value, path string, nesting int) {
	f.t.Helper()
	switch v.Kind() {
	case reflect.String:
		// A non-ASCII rune proves multi-byte UTF-8 passes unchanged.
		v.SetString(fmt.Sprintf("%s-%d-é", path, f.next()))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(f.next()))
	case reflect.Struct:
		if v.Type() == timeType {
			// UTC with nanoseconds: non-zero times come back in UTC.
			v.Set(reflect.ValueOf(time.Date(2026, time.March, 1, 12, 0, f.next(), 123456789, time.UTC)))

			return
		}
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.IsExported() {
				f.t.Fatalf("cannot fill unexported field %s.%s", path, field.Name)
			}
			f.fill(v.Field(i), path+"."+field.Name, nesting)
		}
	case reflect.Pointer:
		if nesting >= maxNesting && v.Type().Elem() == reflect.TypeFor[state.Message]() {
			return
		}
		ptr := reflect.New(v.Type().Elem())
		f.fill(ptr.Elem(), path, nesting+1)
		v.Set(ptr)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 2, 2)
		for i := range 2 {
			f.fill(s.Index(i), fmt.Sprintf("%s[%d]", path, i), nesting)
		}
		v.Set(s)
	default:
		f.t.Fatalf("cannot fill %s of kind %s: teach the filler and the converters about it", path, v.Kind())
	}
}

func assertEqual[T any](t *testing.T, want, got T) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("round trip mismatch:\nwant %#v\n got %#v", want, got)
	}
}

func TestFillerSetsEveryField(t *testing.T) {
	m := fillNew[state.Message](t)
	assertNoZeroField(t, reflect.ValueOf(m), "Message")
	if m.ReplyTo == nil || m.ReplyTo.ReplyTo != nil {
		t.Fatalf("ReplyTo chain is not one level deep: %#v", m.ReplyTo)
	}
}

// assertNoZeroField fails on any zero field, the nested ReplyTo excepted.
func assertNoZeroField(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	if v.Kind() != reflect.Struct || v.Type() == timeType {
		if v.IsZero() {
			t.Fatalf("%s is zero", path)
		}

		return
	}
	for i := range v.NumField() {
		name := path + "." + v.Type().Field(i).Name
		fv := v.Field(i)
		switch {
		case fv.Kind() == reflect.Pointer && !fv.IsNil():
			assertNoZeroField(t, fv.Elem(), name)
		case fv.Kind() == reflect.Slice && fv.Len() > 0:
			assertNoZeroField(t, fv.Index(0), name+"[0]")
		case fv.Kind() == reflect.Pointer && name == "Message.ReplyTo.ReplyTo":
		default:
			assertNoZeroField(t, fv, name)
		}
	}
}

func TestMessageRoundTripCoversEveryStateField(t *testing.T) {
	m := fillNew[state.Message](t)
	assertEqual(t, m, toStateMessage(toProtoMessage(m)))
}

func TestOverviewRoundTrip(t *testing.T) {
	o := fillNew[state.Overview](t)
	assertEqual(t, o, toStateOverview(toProtoOverview(o)))
}

func TestTailRoundTrip(t *testing.T) {
	v := fillNew[state.Tail](t)
	assertEqual(t, v, toStateTail(toProtoTail(v)))
}

func TestRangeRoundTrip(t *testing.T) {
	v := fillNew[state.Range](t)
	assertEqual(t, v, toStateRange(toProtoRange(v)))
}

func TestWindowRoundTrip(t *testing.T) {
	v := fillNew[state.Window](t)
	assertEqual(t, v, toStateWindow(toProtoWindow(v)))
}

func TestScanPageRoundTrip(t *testing.T) {
	v := fillNew[state.ScanPage](t)
	assertEqual(t, v, toStateScanPage(toProtoScanPage(v)))
}

func TestSearchResultRoundTrip(t *testing.T) {
	v := fillNew[state.SearchResult](t)
	assertEqual(t, v, toStateSearchResult(toProtoSearchResult(v)))
}

func TestConversationStatsRoundTrip(t *testing.T) {
	v := fillNew[state.ConversationStats](t)
	assertEqual(t, v, toStateConversationStats(toProtoConversationStats(v)))
}

func TestImageStatsRoundTrip(t *testing.T) {
	v := fillNew[state.ImageStats](t)
	assertEqual(t, v, toStateImageStats(toProtoImageStats(v)))
}

func TestSummaryCommitRoundTrip(t *testing.T) {
	v := fillNew[state.SummaryCommit](t)
	assertEqual(t, v, toStateSummaryCommit(toProtoSummaryCommit(v)))
}

func TestTailQueryRoundTrip(t *testing.T) {
	v := fillNew[state.TailQuery](t)
	assertEqual(t, v, toStateTailQuery(toProtoTailQuery(v)))
}

func TestHistorySearchQueryRoundTrip(t *testing.T) {
	v := fillNew[state.HistorySearchQuery](t)
	assertEqual(t, v, toStateSearchQuery(toProtoSearchQuery(v)))
}

func TestScanFilterRoundTrip(t *testing.T) {
	v := fillNew[state.ScanFilter](t)
	assertEqual(t, v, toStateScanFilter(toProtoScanFilter(v)))
}

func TestReactionRoundTrip(t *testing.T) {
	v := fillNew[state.Reaction](t)
	assertEqual(t, v, toStateReaction(toProtoReaction(v)))
}

func TestImageMetaRoundTrip(t *testing.T) {
	v := fillNew[state.ImageMeta](t)
	assertEqual(t, &v, toStateImageMeta(toProtoImageMeta(&v)))

	// A repeated proto field cannot hold nil: a nil meta travels as an empty
	// one, which every image store treats as a miss alike.
	got := toStateImageMetas(toProtoImageMetas([]*state.ImageMeta{&v, nil}))
	assertEqual(t, []*state.ImageMeta{&v, {}}, got)
}

func TestScopeRoundTrip(t *testing.T) {
	for _, scope := range []state.ConversationScope{
		{ChatID: 42},
		{ChatID: -1001234567890, TopicID: 7},
	} {
		got, err := scopeFromProto(toProtoScope(scope))
		if err != nil {
			t.Fatalf("scopeFromProto(%+v): %v", scope, err)
		}
		assertEqual(t, scope, got)
	}
}

func TestIDsRoundTrip(t *testing.T) {
	ids := []int{3, 0, -1, 1 << 40}
	assertEqual(t, ids, toStateIDs(toProtoIDs(ids)))
	if got := toStateIDs(nil); got != nil {
		t.Fatalf("toStateIDs(nil) = %#v, want nil", got)
	}
}

func TestAppendStatusRoundTrip(t *testing.T) {
	for _, s := range []state.AppendStatus{state.AppendStored, state.AppendAlreadyPresent} {
		got, err := toStateAppendStatus(toProtoAppendStatus(s))
		if err != nil {
			t.Fatalf("status %d: %v", s, err)
		}
		assertEqual(t, s, got)
	}
	if got := toProtoAppendStatus(state.AppendStatus(99)); got != historydv1.AppendStatus_APPEND_STATUS_UNSPECIFIED {
		t.Fatalf("unknown Go status = %v, want UNSPECIFIED", got)
	}
	for _, s := range []historydv1.AppendStatus{historydv1.AppendStatus_APPEND_STATUS_UNSPECIFIED, 99} {
		if _, err := toStateAppendStatus(s); err == nil {
			t.Fatalf("toStateAppendStatus(%v) accepted an unknown status", s)
		}
	}
}

func TestReactionStatusRoundTrip(t *testing.T) {
	for _, s := range []state.ReactionStatus{
		state.ReactionTargetMissing, state.ReactionApplied, state.ReactionUnchanged, state.ReactionStale,
	} {
		got, err := toStateReactionStatus(toProtoReactionStatus(s))
		if err != nil {
			t.Fatalf("status %d: %v", s, err)
		}
		assertEqual(t, s, got)
	}
	if got := toProtoReactionStatus(state.ReactionStatus(99)); got != historydv1.ReactionStatus_REACTION_STATUS_UNSPECIFIED {
		t.Fatalf("unknown Go status = %v, want UNSPECIFIED", got)
	}
	for _, s := range []historydv1.ReactionStatus{historydv1.ReactionStatus_REACTION_STATUS_UNSPECIFIED, 99} {
		if _, err := toStateReactionStatus(s); err == nil {
			t.Fatalf("toStateReactionStatus(%v) accepted an unknown status", s)
		}
	}
}

func TestZeroTimeIsAnUnsetTimestamp(t *testing.T) {
	if ts := toProtoTime(time.Time{}); ts != nil {
		t.Fatalf("zero time = %v, want nil", ts)
	}
	if got := toStateTime(nil); !got.IsZero() {
		t.Fatalf("nil timestamp = %v, want zero time", got)
	}
	local := time.Date(2026, time.May, 2, 3, 4, 5, 6, time.FixedZone("X", 3*3600))
	got := toStateTime(toProtoTime(local))
	if !got.Equal(local) || got.Location() != time.UTC {
		t.Fatalf("time = %v, want %v in UTC", got, local)
	}
	epoch := time.Unix(0, 0).UTC()
	assertEqual(t, epoch, toStateTime(toProtoTime(epoch)))
}

func TestEmptyFieldsConvertToNormalForms(t *testing.T) {
	m := toStateMessage(&historydv1.Message{Reactions: []*historydv1.Reaction{}})
	assertEqual(t, state.Message{}, m)
	assertEqual(t, state.Message{}, toStateMessage(nil))

	assertEqual(t, state.Tail{}, toStateTail(&historydv1.Tail{Messages: []*historydv1.Message{}}))
	assertEqual(t, state.Tail{}, toStateTail(nil))
	assertEqual(t, state.Range{}, toStateRange(&historydv1.Range{Messages: []*historydv1.Message{}}))
	assertEqual(t, state.Window{}, toStateWindow(&historydv1.Window{Before: []*historydv1.Message{}}))
	assertEqual(t, state.Window{}, toStateWindow(nil))
	assertEqual(t, state.ScanPage{}, toStateScanPage(&historydv1.ScanPage{Messages: []*historydv1.Message{}}))
	assertEqual(t, state.SearchResult{}, toStateSearchResult(&historydv1.SearchResult{Matches: []*historydv1.SearchMatch{}}))
	assertEqual(t, state.SearchResult{
		Matches: []state.HistorySearchMatch{{}},
	}, toStateSearchResult(&historydv1.SearchResult{
		Matches: []*historydv1.SearchMatch{{MatchedKeywords: []string{}}},
	}))
	assertEqual(t, state.HistorySearchQuery{}, toStateSearchQuery(&historydv1.SearchQuery{Keywords: []string{}}))
	assertEqual(t, state.Overview{}, toStateOverview(nil))
	assertEqual(t, state.ConversationStats{}, toStateConversationStats(nil))
	assertEqual(t, state.ImageStats{}, toStateImageStats(nil))
	assertEqual(t, state.SummaryCommit{}, toStateSummaryCommit(nil))
	assertEqual(t, state.TailQuery{}, toStateTailQuery(nil))
	assertEqual(t, state.ScanFilter{}, toStateScanFilter(nil))
	assertEqual(t, state.Reaction{}, toStateReaction(nil))

	if got := toStateMessages([]*historydv1.Message{}); got != nil {
		t.Fatalf("empty messages = %#v, want nil", got)
	}
	if got := toStateStrings([]string{}); got != nil {
		t.Fatalf("empty strings = %#v, want nil", got)
	}
	if got := toStateReactions([]*historydv1.Reaction{}); got != nil {
		t.Fatalf("empty reactions = %#v, want nil", got)
	}
	if got := toStateImageMeta(nil); got != nil {
		t.Fatalf("nil image meta = %#v, want nil", got)
	}
	if got := toStateImageMetas([]*historydv1.ImageMeta{}); got != nil {
		t.Fatalf("empty image metas = %#v, want nil", got)
	}
	if got := toStateIDs([]int64{}); got != nil {
		t.Fatalf("empty IDs = %#v, want nil", got)
	}
	if got := toProtoImageMeta(nil); got != nil {
		t.Fatalf("nil image meta to proto = %#v, want nil", got)
	}
}

func TestImageDescriptionsAreNeverNil(t *testing.T) {
	for _, in := range []map[string]string{nil, {}} {
		got := toStateDescriptions(in)
		if got == nil || len(got) != 0 {
			t.Fatalf("toStateDescriptions(%#v) = %#v, want an empty non-nil map", in, got)
		}
	}
	in := map[string]string{"k": "a cat"}
	assertEqual(t, in, toStateDescriptions(in))
}

func TestReplyToIsCarriedUnchanged(t *testing.T) {
	m := state.Message{
		Text: "outer", Seq: 9, ChatID: -100, TopicID: 3,
		ReplyTo: &state.Message{Text: "inner", Seq: 5, ChatID: -100, MessageID: 4},
	}
	got := toProtoMessage(m)
	if got.GetReplyTo().GetSeq() != 5 || got.GetSeq() != 9 || got.GetChatId() != -100 || got.GetTopicId() != 3 {
		t.Fatalf("engine-assigned fields not carried: %v", got)
	}
}
