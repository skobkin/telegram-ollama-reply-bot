package statistics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func llmSnapshotNoPersistence(t *testing.T, c *Collector) string {
	t.Helper()
	snap := c.LLMSnapshot(LLMFilter{})
	snap.Persistence = PersistenceInfo{}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestLLMDatasetIdentity(t *testing.T) {
	ds := newLLMCollector().LLMDataset()
	if ds.Name() != "llm_requests" || LLMDatasetName != "llm_requests" || ds.FormatVersion() != 2 {
		t.Fatalf("%q v%d", ds.Name(), ds.FormatVersion())
	}
}

func TestLLMRoundTripPreservesSnapshotsExactly(t *testing.T) {
	src := populatedLLMCollector(t)
	src.ResetLLM()
	src.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "after-reset", LLMOutcomeOK, time.Second))
	src.ObserveLLM(withUsage(llmObs(LLMKindRouter, LLMOriginProactive, "other-model", LLMOutcomeFailed, 2*time.Second), 11, 3))
	for i := 0; i < MaxTrackedModels+2; i++ { // overflow + oversized folds survive too
		src.ObserveLLM(llmObs(LLMKindImage, LLMOriginNone, fmt.Sprintf("fill-%d", i), LLMOutcomeTimeout, time.Second))
	}
	src.ObserveLLM(llmObs(LLMKindImage, LLMOriginNone, strings.Repeat("z", maxModelIDBytes+1), LLMOutcomeOK, time.Second))
	pair, payload := capturePayloadOf(t, src.LLMDataset())

	dst := newLLMCollector()
	if err := dst.LLMDataset().Restore(llmFormatVersion, pair, payload); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if want, got := llmSnapshotNoPersistence(t, src), llmSnapshotNoPersistence(t, dst); want != got {
		t.Fatalf("snapshot differs after the round trip:\n%s\n%s", want, got)
	}
	if dst.llmPersist.current != pair || dst.llmPersist.dirty() {
		t.Fatalf("the restored tracker must be clean at the persisted pair: %+v", dst.llmPersist)
	}
	if snap := dst.LLMSnapshot(LLMFilter{}); snap.Period.Resets != 1 || snap.OversizedIDFolds != 1 || snap.ModelAttributionComplete {
		t.Fatalf("resets, folds and overflow are restored verbatim: %+v", snap.Period)
	}
	// Restored state keeps counting under the same caps.
	dst.ObserveLLM(llmObs(LLMKindImage, LLMOriginNone, "yet-another", LLMOutcomeOK, time.Second))
	if len(dst.llm.trackedModels) > MaxTrackedModels {
		t.Fatal("the model cap must still hold after a restore")
	}
}

func TestLLMPayloadIsTolerantOfNewerKindsAndOrigins(t *testing.T) {
	src := populatedLLMCollector(t)
	pair, payload := capturePayloadOf(t, src.LLMDataset())
	var p llmPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		t.Fatal(err)
	}
	row := p.Rows[0]
	row.Origin, row.Kind = "scheduled", "future_kind"
	p.Rows = append(p.Rows, row)
	raw, _ := json.Marshal(p)

	dst := newLLMCollector()
	if err := dst.LLMDataset().Restore(llmFormatVersion, pair, raw); err != nil {
		t.Fatalf("a payload with values this build does not know must restore: %v", err)
	}
	snap := dst.LLMSnapshot(LLMFilter{})
	last := snap.Rows[len(snap.Rows)-1]
	if last.Origin != "scheduled" || last.Kind != "future_kind" {
		t.Fatalf("unknown values render after the known ones: %+v", last)
	}
	// They are still persisted, not dropped, when the dataset is saved again.
	dst.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	_, again := capturePayloadOf(t, dst.LLMDataset())
	if !strings.Contains(string(again), `"scheduled"`) {
		t.Fatal("restored unknown origins must survive the next save")
	}
}

func TestLLMRestoreRejectsMalformedPayloadsAndLeavesTheDatasetUntouched(t *testing.T) {
	src := populatedLLMCollector(t)
	pair, payload := capturePayloadOf(t, src.LLMDataset())

	mutate := func(f func(p *llmPayload)) []byte {
		var p llmPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatal(err)
		}
		f(&p)
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}

		return out
	}
	cases := map[string]func(p *llmPayload){
		"cache reports exceed usage requests": func(p *llmPayload) {
			p.Rows[0].CacheReportingRequests = p.Rows[0].UsageRequests + 1
		},
		"cached tokens exceed the reporting requests' prompt tokens": func(p *llmPayload) {
			p.Rows[0].CacheReportingRequests, p.Rows[0].CacheReportedPromptTokens, p.Rows[0].CachedPromptTokens = 1, 10, 11
		},
		"reporting requests' prompt tokens exceed all prompt tokens": func(p *llmPayload) {
			p.Rows[0].CacheReportingRequests, p.Rows[0].CacheReportedPromptTokens = 1, p.Rows[0].PromptTokens+1
		},
		"cached tokens without reporting requests": func(p *llmPayload) {
			p.Rows[0].CacheReportingRequests, p.Rows[0].CacheReportedPromptTokens, p.Rows[0].CachedPromptTokens = 0, 0, 1
		},
		"reported prompt tokens without reporting requests": func(p *llmPayload) {
			p.Rows[0].CacheReportingRequests, p.Rows[0].CacheReportedPromptTokens, p.Rows[0].CachedPromptTokens = 0, 1, 0
		},
		"latency total differs from the requests": func(p *llmPayload) { p.Rows[0].Latency[0]++ },
		"latency bin count mismatch":              func(p *llmPayload) { p.Rows[0].Latency = p.Rows[0].Latency[:2] },
		"usage requests exceed requests":          func(p *llmPayload) { p.Rows[0].UsageRequests = 1 << 40 },
		"tokens without usage requests": func(p *llmPayload) {
			p.Rows[0].UsageRequests, p.Rows[0].PromptTokens = 0, 5
		},
		"outcome counters overflow": func(p *llmPayload) {
			p.Rows[0].Outcomes[0], p.Rows[0].Outcomes[1] = ^uint64(0), 2
		},
		"model dictionary over the cap": func(p *llmPayload) {
			for i := 0; i <= MaxTrackedModels; i++ {
				p.Models = append(p.Models, fmt.Sprintf("extra_%d", i))
			}
		},
		"duplicate model in the dictionary": func(p *llmPayload) { p.Models = append(p.Models, p.Models[0]) },
		"oversized model identifier":        func(p *llmPayload) { p.Models[0] = strings.Repeat("m", maxModelIDBytes+1) },
		"dangling model reference":          func(p *llmPayload) { p.Rows[0].Model = len(p.Models) + 3 },
		"invalid kind":                      func(p *llmPayload) { p.Rows[0].Kind = "Chat Turn" },
		"empty origin":                      func(p *llmPayload) { p.Rows[0].Origin = "" },
		"duplicate row":                     func(p *llmPayload) { p.Rows = append(p.Rows, p.Rows[0]) },
		"kind cap exceeded": func(p *llmPayload) {
			for i := 0; i <= maxLLMKinds; i++ {
				row := p.Rows[0]
				row.Kind = fmt.Sprintf("kind_%d", i)
				p.Rows = append(p.Rows, row)
			}
		},
		"origin cap exceeded": func(p *llmPayload) {
			for i := 0; i <= maxLLMOrigins; i++ {
				row := p.Rows[0]
				row.Origin = fmt.Sprintf("origin_%d", i)
				p.Rows = append(p.Rows, row)
			}
		},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			dst := newLLMCollector()
			dst.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "keep", LLMOutcomeOK, time.Second))
			want := llmSnapshotNoPersistence(t, dst)
			err := dst.LLMDataset().Restore(llmFormatVersion, pair, mutate(f))
			if !errors.Is(err, ErrMalformedSnapshot) {
				t.Fatalf("expected ErrMalformedSnapshot, got %v", err)
			}
			if llmSnapshotNoPersistence(t, dst) != want || dst.llmPersist.saved == pair {
				t.Fatal("a rejected restore must leave the dataset untouched")
			}
		})
	}
	for name, raw := range map[string][]byte{"not json": []byte("{"), "unknown field": []byte(`{"x":1}`), "empty": nil, "trailing data": append(append([]byte(nil), payload...), []byte(" {}")...)} {
		t.Run(name, func(t *testing.T) {
			if err := newLLMCollector().LLMDataset().Restore(llmFormatVersion, pair, raw); !errors.Is(err, ErrMalformedSnapshot) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestLLMRestoreChecksTheFormatVersion(t *testing.T) {
	src := populatedLLMCollector(t)
	pair, payload := capturePayloadOf(t, src.LLMDataset())
	for _, version := range []int{0, 3, 7} {
		if err := newLLMCollector().LLMDataset().Restore(version, pair, payload); !errors.Is(err, ErrMalformedSnapshot) {
			t.Fatalf("version %d: got %v", version, err)
		}
	}
}

func TestLLMPersisterQuarantinesAnUnreadableRowAndStartsFresh(t *testing.T) {
	store, c, sink := newFakeStore(), newLLMCollector(), &reportSink{}
	store.rows[LLMDatasetName] = SnapshotRow{Dataset: LLMDatasetName, FormatVersion: 1, Pair: PersistPair{Generation: 2, Revision: 5}, Payload: []byte(`{"rows":"bad"}`)}
	p := testPersister(store, sink, c.InteractionDataset(), c.ToolDataset(), c.LLMDataset())

	if err := p.Restore(context.Background()); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, ok := store.row(LLMDatasetName); ok {
		t.Fatal("the unreadable row must be moved away")
	}
	if _, ok := store.row(LLMDatasetName + ".unreadable"); !ok {
		t.Fatal("the unreadable row must be quarantined as llm_requests.unreadable")
	}
	if p.State(LLMDatasetName) != PersistEnabled || sink.count() != 1 {
		t.Fatalf("persistence stays enabled after quarantine: %s, reports %d", p.State(LLMDatasetName), sink.count())
	}
	if c.LLMSnapshot(LLMFilter{}).Totals.Requests != 0 {
		t.Fatal("the dataset starts fresh")
	}
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	if err := p.FlushNow(context.Background(), LLMDatasetName); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.row(LLMDatasetName); !ok {
		t.Fatal("a fresh dataset can be saved after the quarantine")
	}
}

func TestLLMPersisterNewerFormatIsLeftUntouched(t *testing.T) {
	store, c := newFakeStore(), newLLMCollector()
	store.rows[LLMDatasetName] = SnapshotRow{Dataset: LLMDatasetName, FormatVersion: 9, Pair: PersistPair{Generation: 1, Revision: 1}, Payload: []byte("future")}
	p := testPersister(store, nil, c.LLMDataset())
	if err := p.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.State(LLMDatasetName) != PersistDisabledNewerFormat {
		t.Fatalf("state %s", p.State(LLMDatasetName))
	}
	if row, _ := store.row(LLMDatasetName); row.FormatVersion != 9 || string(row.Payload) != "future" {
		t.Fatal("a newer-format row must stay untouched")
	}
}

func TestLLMPersisterIntegrationRestartResetDurabilityAndStaleWrites(t *testing.T) {
	store, c := newFakeStore(), populatedLLMCollector(t)
	p := testPersister(store, nil, c.InteractionDataset(), c.ToolDataset(), c.LLMDataset())
	ctx := context.Background()

	if err := p.FlushNow(ctx, LLMDatasetName); err != nil {
		t.Fatal(err)
	}
	stale, _ := store.row(LLMDatasetName)
	if _, ok := store.row(ToolDatasetName); ok {
		t.Fatal("datasets persist independently: nothing recorded in the tool dataset")
	}

	restarted := newLLMCollector()
	if err := testPersister(store, nil, restarted.LLMDataset()).Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if llmSnapshotNoPersistence(t, c) != llmSnapshotNoPersistence(t, restarted) {
		t.Fatal("a restart restores the saved aggregates")
	}

	generation := c.ResetLLM()
	if out := p.EnsureDurable(ctx, LLMDatasetName, generation); !out.Durable {
		t.Fatalf("%+v", out)
	}
	if applied, err := store.SaveSnapshot(ctx, stale); err != nil || applied {
		t.Fatalf("a delayed pre-reset write must be rejected: applied=%v err=%v", applied, err)
	}
	afterReset := newLLMCollector()
	if err := testPersister(store, nil, afterReset.LLMDataset()).Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if snap := afterReset.LLMSnapshot(LLMFilter{}); snap.Period.Resets != 1 || snap.Totals.Requests != 0 {
		t.Fatalf("a restart shows the reset state: %+v", snap.Period)
	}
}

func TestLLMResetIsDirtyEvenWhenRevisionEqualsSavedRevision(t *testing.T) {
	store, c := newFakeStore(), newLLMCollector()
	p := testPersister(store, nil, c.LLMDataset())
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	if err := p.FlushNow(context.Background(), LLMDatasetName); err != nil {
		t.Fatal(err)
	}
	saved := c.llmPersist.saved.Revision
	c.ResetLLM()
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginNone, "m", LLMOutcomeOK, time.Second))
	if c.llmPersist.current.Revision != saved || !c.llmPersist.dirty() {
		t.Fatalf("equal revision in a newer generation must be dirty: %+v / %+v", c.llmPersist.current, c.llmPersist.saved)
	}
}

func TestLLMPayloadIsAggregatesOnly(t *testing.T) {
	_, payload := capturePayloadOf(t, populatedLLMCollector(t).LLMDataset())
	var p map[string]json.RawMessage
	if err := json.Unmarshal(payload, &p); err != nil {
		t.Fatal(err)
	}
	for key := range p {
		switch key {
		case "period_started_at", "resets", "models", "oversized_id_folds", "rows":
		default:
			t.Fatalf("unexpected top-level payload field %q", key)
		}
	}
	var rows []map[string]json.RawMessage
	_ = json.Unmarshal(p["rows"], &rows)
	for _, row := range rows {
		for key := range row {
			switch key {
			case "kind", "origin", "model", "outcomes", "latency", "prompt_tokens", "completion_tokens", "usage_requests",
				"cached_prompt_tokens", "cache_reported_prompt_tokens", "cache_reporting_requests":
			default:
				t.Fatalf("unexpected row field %q", key)
			}
		}
	}
}

// The kind and origin cap counts the payload's labels together with this
// build's known sets, so a payload this build wrote itself restores however
// many known values it carries, and the cap still bounds foreign values.
func TestLLMRestoreCapCountsDistinctLabelsOverPayloadAndKnownSets(t *testing.T) {
	src := newLLMCollector()
	for _, kind := range LLMKinds() {
		for _, origin := range LLMOrigins() {
			if !src.ObserveLLM(llmObs(kind, origin, "m", LLMOutcomeOK, time.Second)) {
				t.Fatalf("%s/%s was dropped", kind, origin)
			}
		}
	}
	pair, payload := capturePayloadOf(t, src.LLMDataset())
	if err := newLLMCollector().LLMDataset().Restore(llmFormatVersion, pair, payload); err != nil {
		t.Fatalf("a self-written payload must restore: %v", err)
	}

	withForeign := func(novelKinds int) []byte {
		var p llmPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < novelKinds; i++ {
			row := p.Rows[0]
			row.Kind = fmt.Sprintf("novel_%d", i)
			p.Rows = append(p.Rows, row)
		}
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}

		return out
	}
	room := maxLLMKinds - len(LLMKinds())
	if err := newLLMCollector().LLMDataset().Restore(llmFormatVersion, pair, withForeign(room)); err != nil {
		t.Fatalf("foreign kinds up to the cap must restore: %v", err)
	}
	if err := newLLMCollector().LLMDataset().Restore(llmFormatVersion, pair, withForeign(room+1)); !errors.Is(err, ErrMalformedSnapshot) {
		t.Fatalf("one kind over the cap must be rejected, got %v", err)
	}
}

// A version 1 payload predates the prompt cache sums: it restores with zero
// sums and is saved again as version 2. One that carries sums was never
// written by any build and is malformed (#260).
func TestLLMRestoreAcceptsVersion1WithoutCacheSums(t *testing.T) {
	const row = `{"kind":"chat","origin":"explicit","model":0,"outcomes":[1,0,0,0],"latency":[%s],` +
		`"prompt_tokens":100,"completion_tokens":20,"usage_requests":1%s}`
	bins := "1" + strings.Repeat(",0", len(latencyEdges))
	payload := func(extra string) []byte {
		return []byte(`{"period_started_at":"2026-01-01T00:00:00Z","resets":0,"models":["m"],"oversized_id_folds":0,"rows":[` +
			fmt.Sprintf(row, bins, extra) + `]}`)
	}
	pair := PersistPair{Generation: 1, Revision: 1}

	c := newLLMCollector()
	if err := c.LLMDataset().Restore(1, pair, payload("")); err != nil {
		t.Fatalf("restore version 1: %v", err)
	}
	got := llmRowOf(t, c.LLMSnapshot(LLMFilter{}), LLMKindChat, LLMOriginExplicit, "m").Tokens
	if got.PromptTokens != 100 || got.UsageRequests != 1 || got.CacheReportingRequests != 0 ||
		got.CachedPromptTokens != 0 || got.CacheReportedPromptTokens != 0 || got.CachedPromptShare != nil {
		t.Fatalf("tokens = %+v", got)
	}

	// The restored row is saved as version 2 with its old sums.
	c.ObserveLLM(llmObs(LLMKindChat, LLMOriginExplicit, "m", LLMOutcomeOK, time.Second))
	saved, raw := capturePayloadOf(t, c.LLMDataset())
	if v := c.LLMDataset().FormatVersion(); v != 2 {
		t.Fatalf("saved as version %d", v)
	}
	again := newLLMCollector()
	if err := again.LLMDataset().Restore(2, saved, raw); err != nil {
		t.Fatalf("restore as version 2: %v", err)
	}
	row2 := llmRowOf(t, again.LLMSnapshot(LLMFilter{}), LLMKindChat, LLMOriginExplicit, "m")
	if row2.Requests != 2 || row2.Tokens.PromptTokens != 100 || row2.Tokens.CompletionTokens != 20 || row2.Tokens.UsageRequests != 1 {
		t.Fatalf("after the round trip: %+v", row2.LLMStats)
	}

	// Any one of the version 2 fields, and all of them consistently.
	for _, extra := range []string{
		`,"cached_prompt_tokens":1`,
		`,"cache_reported_prompt_tokens":1`,
		`,"cache_reporting_requests":1`,
		`,"cached_prompt_tokens":1,"cache_reported_prompt_tokens":10,"cache_reporting_requests":1`,
	} {
		if err := newLLMCollector().LLMDataset().Restore(1, pair, payload(extra)); !errors.Is(err, ErrMalformedSnapshot) {
			t.Fatalf("version 1 with %s: got %v", extra, err)
		}
	}
}
