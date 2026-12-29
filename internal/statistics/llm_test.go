package statistics

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func newLLMCollector() *Collector { return newPersistTestCollector() }

func llmObs(kind LLMKind, origin LLMOrigin, model string, outcome LLMOutcome, d time.Duration) LLMObservation {
	return LLMObservation{Kind: kind, Origin: origin, Model: model, Outcome: outcome, Duration: d}
}

func withUsage(o LLMObservation, prompt, completion int64) LLMObservation {
	o.HasUsage, o.PromptTokens, o.CompletionTokens = true, prompt, completion

	return o
}

func llmRowOf(t *testing.T, snap LLMSnapshot, kind LLMKind, origin LLMOrigin, model string) LLMRowView {
	t.Helper()
	for _, row := range snap.Rows {
		if row.Kind == string(kind) && row.Origin == string(origin) && row.Model != nil && *row.Model == model {
			return row
		}
	}
	t.Fatalf("no row for %s/%s/%s", kind, origin, model)

	return LLMRowView{}
}

func withCache(o LLMObservation, cached int64) LLMObservation {
	o.HasCachedPromptTokens, o.CachedPromptTokens = true, cached

	return o
}

// populatedLLMCollector records a spread of kinds, origins, outcomes and
// models, including overflow and an oversized model identifier.
func populatedLLMCollector(t *testing.T) *Collector {
	t.Helper()
	c := newLLMCollector()
	c.ObserveLLM(withCache(withUsage(llmObs(LLMKindChat, LLMOriginExplicit, "m1", LLMOutcomeOK, 800*time.Millisecond), 100, 20), 75))
	c.ObserveLLM(withUsage(llmObs(LLMKindChat, LLMOriginExplicit, "m1", LLMOutcomeOK, 3*time.Second), 300, 40))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m1", LLMOutcomeOK, time.Second)) // no usage reported
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginProactive, "m1", LLMOutcomeTimeout, 60*time.Second))
	c.ObserveLLM(llmObs(LLMKindToolTurn, LLMOriginExplicit, "m2", LLMOutcomeFailed, 50*time.Millisecond))
	c.ObserveLLM(llmObs(LLMKindSummary, LLMOriginNone, "m2", LLMOutcomeCanceled, 200*time.Millisecond))
	c.ObserveLLM(withUsage(llmObs(LLMKindImage, LLMOriginExplicit, "m3", LLMOutcomeOK, 9*time.Second), 500, 60))
	c.ObserveLLM(withUsage(llmObs(LLMKindRouter, LLMOriginProactive, "m3", LLMOutcomeOK, 15*time.Second), 40, 5))
	for i := 0; i < MaxTrackedModels+2; i++ {
		c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, fmt.Sprintf("extra-%d", i), LLMOutcomeOK, time.Second))
	}
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, strings.Repeat("x", maxModelIDBytes+1), LLMOutcomeOK, time.Second))

	return c
}

func TestLLMObservationAggregates(t *testing.T) {
	c := newLLMCollector()
	c.ObserveLLM(withUsage(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeOK, 800*time.Millisecond), 100, 20))
	c.ObserveLLM(withUsage(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeOK, 3*time.Second), 300, 40))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeOK, time.Second)) // no usage
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeTimeout, 60*time.Second))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeFailed, 10*time.Millisecond))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeCanceled, 10*time.Millisecond))

	row := llmRowOf(t, c.LLMSnapshot(LLMFilter{}), LLMKindChat, LLMOriginExplicit, "m")
	if row.Requests != 6 || row.Outcomes != (LLMOutcomes{OK: 3, Timeout: 1, Canceled: 1, Failed: 1}) {
		t.Fatalf("counts: %+v", row.LLMStats)
	}
	if got := row.Tokens; got.PromptTokens != 400 || got.CompletionTokens != 60 || got.UsageRequests != 2 {
		t.Fatalf("tokens: %+v", got)
	}
	if row.Tokens.AvgPromptTokens == nil || *row.Tokens.AvgPromptTokens != 200 || *row.Tokens.AvgCompletionTokens != 30 {
		t.Fatalf("averages divide by the requests that reported usage: %+v", row.Tokens)
	}
	if *row.Rates.SuccessRate != 0.5 || row.Rates.TimeoutRate == nil || row.Rates.FailureRate == nil {
		t.Fatalf("rates: %+v", row.Rates)
	}
	var total uint64
	for _, n := range row.Latency.Counts {
		total += n
	}
	if total != 6 || !row.Latency.OpenEnded || len(row.Latency.Counts) != len(latencyEdges)+1 {
		t.Fatalf("latency histogram: %+v", row.Latency)
	}
	if row.Percentiles.P50 == nil {
		t.Fatal("percentiles are available once there is data")
	}
}

func TestLLMNoUsageMeansNullAveragesAndNegativeTokensAreClamped(t *testing.T) {
	c := newLLMCollector()
	c.ObserveLLM(llmObs(LLMKindSummary, LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	c.ObserveLLM(withUsage(llmObs(LLMKindImage, LLMOriginNone, "m", LLMOutcomeOK, -time.Second), -5, -7))
	snap := c.LLMSnapshot(LLMFilter{})
	if row := llmRowOf(t, snap, LLMKindSummary, LLMOriginNone, "m"); row.Tokens.AvgPromptTokens != nil || row.Tokens.UsageRequests != 0 {
		t.Fatalf("no usage reported must stay null, never zero: %+v", row.Tokens)
	}
	row := llmRowOf(t, snap, LLMKindImage, LLMOriginNone, "m")
	if row.Tokens.PromptTokens != 0 || row.Tokens.CompletionTokens != 0 || row.Tokens.UsageRequests != 1 || row.Latency.Counts[0] != 1 {
		t.Fatalf("negative values are clamped: %+v", row)
	}
	if empty := newLLMCollector().LLMSnapshot(LLMFilter{}); empty.Totals.Rates.SuccessRate != nil || empty.Totals.Percentiles.P50 != nil || len(empty.Rows) != 0 {
		t.Fatalf("an empty dataset has null rates and percentiles: %+v", empty.Totals)
	}
}

func TestLLMUnknownKindOriginOrOutcomeIsIgnored(t *testing.T) {
	c := newLLMCollector()
	c.ObserveLLM(llmObs("bogus", LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	c.ObserveLLM(llmObs(LLMKindChat, "bogus", "m", LLMOutcomeOK, time.Second))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "m", "bogus", time.Second))
	if c.llmPersist.current.Revision != 0 || len(c.llm.rows) != 0 || len(c.llm.trackedModels) != 0 {
		t.Fatal("rejected observations must not touch the dataset")
	}
}

func TestLLMSnapshotFiltersAndRollUps(t *testing.T) {
	c := populatedLLMCollector(t)
	all := c.LLMSnapshot(LLMFilter{})

	if all.ModelAttributionComplete || all.OversizedIDFolds != 1 {
		t.Fatalf("overflow must be disclosed: complete=%v folds=%d", all.ModelAttributionComplete, all.OversizedIDFolds)
	}
	kinds := make([]string, 0, len(all.ByKind))
	for _, k := range all.ByKind {
		kinds = append(kinds, k.Kind)
	}
	if strings.Join(kinds, ",") != "chat,tool_turn,summary,image,router" {
		t.Fatalf("kinds are in display order: %v", kinds)
	}
	var byKindSum, byOriginSum, byModelSum uint64
	for _, v := range all.ByKind {
		byKindSum += v.Requests
	}
	for _, v := range all.ByOrigin {
		byOriginSum += v.Requests
	}
	for _, v := range all.ByModel {
		byModelSum += v.Requests
	}
	if byKindSum != all.Totals.Requests || byOriginSum != all.Totals.Requests || byModelSum != all.Totals.Requests {
		t.Fatalf("roll-ups must add up to the total %d: %d %d %d", all.Totals.Requests, byKindSum, byOriginSum, byModelSum)
	}
	if last := all.ByModel[len(all.ByModel)-1]; !last.ModelOverflow || last.Model != nil {
		t.Fatalf("the overflow model sorts last and has no name: %+v", last)
	}

	chat := c.LLMSnapshot(LLMFilter{Kind: LLMKindChat, Origin: LLMOriginExplicit})
	if len(chat.Rows) != 1 || chat.Totals.Requests != 3 || !chat.ModelAttributionComplete {
		t.Fatalf("kind+origin filter: %+v", chat.Totals)
	}
	if byModel := c.LLMSnapshot(LLMFilter{Model: "m3"}); byModel.Totals.Requests != 2 || len(byModel.ByKind) != 2 {
		t.Fatalf("model filter: %+v", byModel.Totals)
	}
	if none := c.LLMSnapshot(LLMFilter{Model: ""}); none.Totals.Requests != all.Totals.Requests {
		t.Fatal("an empty filter selects everything")
	}
	if overflow := c.LLMSnapshot(LLMFilter{Model: strings.Repeat("x", maxModelIDBytes+1)}); overflow.Totals.Requests != 0 {
		t.Fatal("a model filter never matches the overflow bucket")
	}
}

func TestLLMModelCapFoldsIntoOverflowAndOversizedIDsAreNotTruncated(t *testing.T) {
	c := newLLMCollector()
	for i := 0; i < MaxTrackedModels+3; i++ {
		c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, fmt.Sprintf("model-%d", i), LLMOutcomeOK, time.Second))
	}
	long := strings.Repeat("y", maxModelIDBytes+1)
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, long, LLMOutcomeOK, time.Second))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "model-0", LLMOutcomeOK, time.Second)) // tracked models keep their slot

	if len(c.llm.trackedModels) != MaxTrackedModels {
		t.Fatalf("tracked models %d, cap %d", len(c.llm.trackedModels), MaxTrackedModels)
	}
	snap := c.LLMSnapshot(LLMFilter{})
	if len(snap.Rows) != MaxTrackedModels+1 {
		t.Fatalf("rows %d, want %d tracked + overflow", len(snap.Rows), MaxTrackedModels)
	}
	var overflow LLMRowView
	for _, row := range snap.Rows {
		if row.ModelOverflow {
			overflow = row
		}
		if row.Model != nil && strings.HasPrefix(*row.Model, "yyy") {
			t.Fatal("an oversized identifier must never be kept, truncated or not")
		}
	}
	if overflow.Requests != 4 || snap.OversizedIDFolds != 1 {
		t.Fatalf("overflow %+v folds %d", overflow.Requests, snap.OversizedIDFolds)
	}
	if got := llmRowOf(t, snap, LLMKindChat, LLMOriginNone, "model-0"); got.Requests != 2 {
		t.Fatalf("a tracked model keeps counting: %d", got.Requests)
	}
}

func TestLLMResetClearsStartsANewGenerationAndCountsResets(t *testing.T) {
	now := persistTestNow
	c := NewCollector(Config{Now: func() time.Time { return now }})
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	before := c.llmPersist.current
	other := c.interactionPersist.current

	now = now.Add(time.Hour)
	generation := c.ResetLLM()
	snap := c.LLMSnapshot(LLMFilter{})
	if generation != before.Generation+1 || c.llmPersist.current != (PersistPair{Generation: generation}) {
		t.Fatalf("reset must start a new generation: %d / %+v", generation, c.llmPersist.current)
	}
	if len(snap.Rows) != 0 || snap.Totals.Requests != 0 || len(c.llm.trackedModels) != 0 {
		t.Fatalf("reset clears the dataset: %+v", snap.Totals)
	}
	if snap.Period.Resets != 1 || !snap.Period.StartedAt.Equal(now) {
		t.Fatalf("period restarts and counts the reset: %+v", snap.Period)
	}
	if c.interactionPersist.current != other {
		t.Fatal("the reset is independent of the other datasets")
	}
	if !c.llmPersist.dirty() {
		t.Fatal("a reset is always dirty")
	}
}

func TestLLMJSONExportShapeAndPrivacy(t *testing.T) {
	c := populatedLLMCollector(t)
	filter := LLMFilter{Kind: LLMKindChat}
	data, err := LLMJSON(c.LLMSnapshot(filter), filter)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema", "version", "generated_at", "filters_applied", "observation_period", "persistence", "totals", "by_kind", "by_origin", "by_model", "rows", "model_attribution_complete", "oversized_id_folds", "notes"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("export is missing %q", key)
		}
	}
	var period LLMPeriod
	if err := json.Unmarshal(raw["observation_period"], &period); err != nil || !period.StartedAt.Equal(persistTestNow) || period.Resets != 0 {
		t.Fatalf("observation period: %+v %v", period, err)
	}
	var schema string
	_ = json.Unmarshal(raw["schema"], &schema)
	if schema != LLMSchemaName {
		t.Fatalf("schema %q", schema)
	}
	var filters map[string]string
	_ = json.Unmarshal(raw["filters_applied"], &filters)
	if filters["kind"] != "chat" || len(filters) != 1 {
		t.Fatalf("filters_applied: %v", filters)
	}
	text := string(data)
	for _, forbidden := range []string{"prompt\":", "xxxxxxxx", "NaN", "Inf", "chat_id", "user_id"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("the export must not contain %q", forbidden)
		}
	}
	// The same data renders to the same bytes.
	again, _ := LLMJSON(c.LLMSnapshot(filter), filter)
	if string(again) != text {
		t.Fatal("the export must be deterministic")
	}
}

// TestLLMObserveAndSnapshotAreRaceFree exercises ObserveLLM against snapshots,
// captures and a reset; run with -race.
func TestLLMObserveAndSnapshotAreRaceFree(t *testing.T) {
	c := newLLMCollector()
	const writers, perWriter = 4, 200
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				c.ObserveLLM(withUsage(llmObs(LLMKindChat, LLMOriginExplicit, fmt.Sprintf("m%d", (w+i)%12), LLMOutcomeOK, time.Duration(i)*time.Millisecond), 10, 5))
			}
		}()
	}
	readers := sync.WaitGroup{}
	for r := 0; r < 2; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := c.LLMSnapshot(LLMFilter{})
				var sum uint64
				for _, row := range snap.Rows {
					sum += row.Requests
				}
				if sum != snap.Totals.Requests {
					t.Errorf("a snapshot must be internally consistent: %d vs %d", sum, snap.Totals.Requests)

					return
				}
				if _, encode, dirty := c.LLMDataset().Capture(); dirty {
					if _, err := encode(); err != nil {
						t.Errorf("encode: %v", err)

						return
					}
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	readers.Wait()

	if got := c.LLMSnapshot(LLMFilter{}).Totals.Requests; got != writers*perWriter {
		t.Fatalf("recorded %d, want %d", got, writers*perWriter)
	}
}

func TestObserveLLMReportsWhetherTheObservationWasRecorded(t *testing.T) {
	c := newLLMCollector()
	if !c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeOK, time.Second)) {
		t.Fatal("a valid observation must report true")
	}
	for name, obs := range map[string]LLMObservation{
		"zero origin":     llmObs(LLMKindChat, "", "m", LLMOutcomeOK, time.Second),
		"zero kind":       llmObs("", LLMOriginNone, "m", LLMOutcomeOK, time.Second),
		"unknown outcome": llmObs(LLMKindChat, LLMOriginNone, "m", "boom", time.Second),
	} {
		if c.ObserveLLM(obs) {
			t.Fatalf("%s must be dropped and reported false", name)
		}
	}
}

func TestObserveLLMLabelsAnEmptyModelWithoutTakingARealSlot(t *testing.T) {
	c := newLLMCollector()
	if !c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "", LLMOutcomeOK, time.Second)) {
		t.Fatal("an empty model name must still be recorded")
	}
	row := llmRowOf(t, c.LLMSnapshot(LLMFilter{}), LLMKindChat, LLMOriginNone, UnknownLLMModel)
	if row.Requests != 1 {
		t.Fatalf("the placeholder row = %+v", row)
	}
	for _, snapRow := range c.LLMSnapshot(LLMFilter{}).Rows {
		if snapRow.Model != nil && *snapRow.Model == "" {
			t.Fatal("an empty model key must never be recorded")
		}
	}
}

func TestLLMSnapshotKindModelRollUpMergesOriginsAndStaysOutOfTheExport(t *testing.T) {
	c := populatedLLMCollector(t)
	snap := c.LLMSnapshot(LLMFilter{})

	var chatM1 *LLMKindModelView
	for i := range snap.ByKindModel {
		v := &snap.ByKindModel[i]
		if v.Kind == string(LLMKindChat) && v.Model != nil && *v.Model == "m1" {
			chatM1 = v
		}
	}
	if chatM1 == nil {
		t.Fatalf("no chat/m1 roll-up in %+v", snap.ByKindModel)
	}
	// Three explicit ok (two with usage) and one proactive timeout.
	if chatM1.Requests != 4 || chatM1.Outcomes.OK != 3 || chatM1.Outcomes.Timeout != 1 {
		t.Errorf("chat/m1 = %+v", chatM1.LLMStats)
	}
	var binned uint64
	for _, n := range chatM1.Latency.Counts {
		binned += n
	}
	if binned != 4 || chatM1.Tokens.UsageRequests != 2 || chatM1.Tokens.PromptTokens != 400 {
		t.Errorf("chat/m1 latency/tokens = %d binned, %+v", binned, chatM1.Tokens)
	}

	// The roll-ups partition the requests, kinds in display order, the
	// overflow bucket last within its kind.
	var total uint64
	for _, v := range snap.ByKindModel {
		total += v.Requests
	}
	if total != snap.Totals.Requests {
		t.Errorf("kind x model requests = %d, totals = %d", total, snap.Totals.Requests)
	}
	if first := snap.ByKindModel[0]; first.Kind != string(LLMKindChat) {
		t.Errorf("first roll-up = %s, want chat first", first.Kind)
	}
	var seenOverflow bool
	for _, v := range snap.ByKindModel {
		if v.Kind != string(LLMKindChat) {
			continue
		}
		if seenOverflow && !v.ModelOverflow {
			t.Error("a tracked model sorts after the overflow bucket")
		}
		seenOverflow = seenOverflow || v.ModelOverflow
	}

	narrowed := c.LLMSnapshot(LLMFilter{Origin: LLMOriginProactive})
	for _, v := range narrowed.ByKindModel {
		if v.Kind == string(LLMKindChat) && v.Requests != 1 {
			t.Errorf("origin filter ignored: %+v", v)
		}
	}

	data, err := LLMJSON(snap, LLMFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "ByKindModel") || strings.Contains(string(data), "kind_model") {
		t.Error("the export must not carry the web-only roll-up")
	}
}

// A scheduled task's requests are recorded under their own origin, and the
// origin filter finds them.
func TestLLMScheduledOriginIsKnownRecordedAndFilterable(t *testing.T) {
	if !slices.Contains(LLMOrigins(), LLMOriginScheduled) {
		t.Fatalf("scheduled is not a known origin: %v", LLMOrigins())
	}

	c := newLLMCollector()
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginScheduled, "m1", LLMOutcomeOK, time.Second))
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m1", LLMOutcomeOK, time.Second))

	narrowed := c.LLMSnapshot(LLMFilter{Origin: LLMOriginScheduled})
	if len(narrowed.Rows) != 1 || narrowed.Rows[0].Origin != "scheduled" || narrowed.Totals.Requests != 1 {
		t.Fatalf("scheduled rows = %+v", narrowed.Rows)
	}
}

// The cached share divides by the prompt tokens of the requests that reported
// a cached count, never by all prompt tokens (#260).
func TestLLMCachedPromptAggregatesAndRollsUp(t *testing.T) {
	c := newLLMCollector()
	chat := func(origin LLMOrigin) LLMObservation {
		return withUsage(llmObs(LLMKindChat, origin, "m", LLMOutcomeOK, time.Second), 100, 10)
	}
	c.ObserveLLM(withCache(chat(LLMOriginExplicit), 80))
	c.ObserveLLM(chat(LLMOriginExplicit)) // not reported
	c.ObserveLLM(withCache(chat(LLMOriginProactive), 0))
	c.ObserveLLM(chat(LLMOriginScheduled))                                                             // not reported
	c.ObserveLLM(withCache(llmObs(LLMKindSummary, LLMOriginNone, "m", LLMOutcomeOK, time.Second), 50)) // no usage

	snap := c.LLMSnapshot(LLMFilter{})
	check := func(name string, got LLMTokens, cached, reported, requests uint64, share float64) {
		t.Helper()
		if got.CachedPromptTokens != cached || got.CacheReportedPromptTokens != reported || got.CacheReportingRequests != requests {
			t.Fatalf("%s: %+v", name, got)
		}
		if got.CachedPromptShare == nil || *got.CachedPromptShare != share {
			t.Fatalf("%s: share = %v, want %v", name, got.CachedPromptShare, share)
		}
	}
	check("row", llmRowOf(t, snap, LLMKindChat, LLMOriginExplicit, "m").Tokens, 80, 100, 1, 0.8)
	check("reported zero", llmRowOf(t, snap, LLMKindChat, LLMOriginProactive, "m").Tokens, 0, 100, 1, 0)
	check("totals", snap.Totals.Tokens, 80, 200, 2, 0.4)
	check("by kind", snap.ByKind[0].Tokens, 80, 200, 2, 0.4)
	check("by model", snap.ByModel[0].Tokens, 80, 200, 2, 0.4)
	check("by kind and model", snap.ByKindModel[0].Tokens, 80, 200, 2, 0.4)
	check("by origin", snap.ByOrigin[0].Tokens, 80, 100, 1, 0.8)

	for name, got := range map[string]LLMTokens{
		"not reported":  llmRowOf(t, snap, LLMKindChat, LLMOriginScheduled, "m").Tokens,
		"without usage": llmRowOf(t, snap, LLMKindSummary, LLMOriginNone, "m").Tokens,
	} {
		if got.CachedPromptShare != nil || got.CacheReportingRequests != 0 || got.CachedPromptTokens != 0 {
			t.Fatalf("%s must stay null, never zero: %+v", name, got)
		}
	}
}

func TestLLMCachedPromptTokensAreClampedToThePrompt(t *testing.T) {
	c := newLLMCollector()
	c.ObserveLLM(withCache(withUsage(llmObs(LLMKindChat, LLMOriginNone, "over", LLMOutcomeOK, time.Second), 100, 1), 500))
	c.ObserveLLM(withCache(withUsage(llmObs(LLMKindChat, LLMOriginNone, "under", LLMOutcomeOK, time.Second), 100, 1), -5))
	c.ObserveLLM(withCache(withUsage(llmObs(LLMKindChat, LLMOriginNone, "negative", LLMOutcomeOK, time.Second), -5, 1), 5))
	snap := c.LLMSnapshot(LLMFilter{})

	for model, want := range map[string][2]uint64{"over": {100, 100}, "under": {0, 100}, "negative": {0, 0}} {
		got := llmRowOf(t, snap, LLMKindChat, LLMOriginNone, model).Tokens
		if got.CachedPromptTokens != want[0] || got.CacheReportedPromptTokens != want[1] || got.CacheReportingRequests != 1 {
			t.Fatalf("%s: %+v", model, got)
		}
	}
	// Whatever was recorded restores.
	pair, payload := capturePayloadOf(t, c.LLMDataset())
	if err := newLLMCollector().LLMDataset().Restore(llmFormatVersion, pair, payload); err != nil {
		t.Fatalf("restore: %v", err)
	}
}

func TestLLMJSONExportCarriesTheCachedPromptFigures(t *testing.T) {
	c := newLLMCollector()
	c.ObserveLLM(withCache(withUsage(llmObs(LLMKindChat, LLMOriginNone, "m", LLMOutcomeOK, time.Second), 100, 1), 25))
	c.ObserveLLM(withUsage(llmObs(LLMKindSummary, LLMOriginNone, "m", LLMOutcomeOK, time.Second), 100, 1))

	data, err := LLMJSON(c.LLMSnapshot(LLMFilter{}), LLMFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var export struct {
		Version int `json:"version"`
		ByKind  []struct {
			Tokens map[string]any `json:"tokens"`
		} `json:"by_kind"`
		Notes struct {
			Tokens string `json:"tokens"`
		} `json:"notes"`
	}
	if err := json.Unmarshal(data, &export); err != nil {
		t.Fatal(err)
	}
	if export.Version != 2 || !strings.Contains(export.Notes.Tokens, "cached_prompt_share") {
		t.Fatalf("version %d, note %q", export.Version, export.Notes.Tokens)
	}
	chat, summary := export.ByKind[0].Tokens, export.ByKind[1].Tokens
	for field, want := range map[string]float64{"cached_prompt_tokens": 25, "cache_reported_prompt_tokens": 100, "cache_reporting_requests": 1, "cached_prompt_share": 0.25} {
		if chat[field] != want {
			t.Fatalf("%s = %v, want %v", field, chat[field], want)
		}
	}
	if v, ok := summary["cached_prompt_share"]; !ok || v != nil {
		t.Fatalf("an unreported share is null: %v (present %v)", v, ok)
	}
}
