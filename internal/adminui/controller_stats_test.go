package adminui

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/statistics/pngreport"
)

// seedInteraction records one full observation set (submission, inference,
// decision, dispatch, execution) for one chat into the test controller's
// collector, under the talk_low profile.
func seedInteraction(t *testing.T, c *Controller, chatID int64, model string) {
	t.Helper()

	keys := statistics.InteractionKeys{ChatID: chatID, Profile: "talk_low", DecisionModel: model, Mode: statistics.ModeLive}
	epoch := c.stats.BeginSubmission(chatID)
	c.stats.RecordInference(statistics.InferenceAttempt{
		Epoch: epoch, Keys: keys, Model: model,
		Latency: 800 * time.Millisecond, ErrClass: statistics.InferenceSuccess,
	})
	c.stats.RecordDecision(statistics.DecisionObservation{
		Epoch: epoch, Keys: keys, Outcome: statistics.OutcomeSelectedReply,
		Scores:          &statistics.ScoreSet{Base: 0.4, Relevance: 0.5, Contribution: 0.6, Intrusion: 0.1, ReactSuitability: 0.7, ReplySuitability: 0.4},
		DecisionLatency: 1500 * time.Millisecond,
	})
	c.stats.RecordExecutionDispatch(statistics.ExecutionDispatch{
		Epoch: epoch, Keys: keys, GenerationModel: "gen-model", Action: statistics.ActionReply,
	})
	c.stats.RecordExecution(statistics.ExecutionObservation{
		Epoch: epoch, Keys: keys, GenerationModel: "gen-model", Action: statistics.ActionReply,
		TextConfirmed: true, Duration: 2 * time.Second,
	})
}

// openStats opens the statistics screen over a fresh dashboard and returns
// the session plus the rendered screen.
func openStats(t *testing.T, c *Controller) (*Session, *Screen) {
	t.Helper()

	session := mustOpen(t, c)
	outcome := tap(t, c, session, VerbStats)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenStatistics {
		t.Fatalf("stats tap must render the statistics screen: %+v", outcome.Render)
	}

	return session, outcome.Render.Built
}

// hasButton reports whether any rendered row carries a button for the verb.
func hasButton(screen *Screen, verb string) bool {
	for _, row := range screen.Rows {
		for _, button := range row {
			if strings.Contains(button.Data, ":"+verb+":") {
				return true
			}
		}
	}

	return false
}

// hasButtonLabel reports whether any rendered button carries the label.
func hasButtonLabel(screen *Screen, label string) bool {
	for _, row := range screen.Rows {
		for _, button := range row {
			if button.Label == label {
				return true
			}
		}
	}

	return false
}

func TestStatisticsScreenShowsInteractionView(t *testing.T) {
	c, _ := newTestController(t)
	seedInteraction(t, c, testGroupID, "m1")

	_, screen := openStats(t, c)
	text := screen.Text

	for _, want := range []string{
		"🔗 Interaction (live, rubric v",
		"Scope: Global", "profile: All", "model: All",
		"Eligible 1", "Evaluated 1", "Executed 1 turns", "texts 1",
		"Without effect 0", "failed 0",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("statistics screen must show %q, got:\n%s", want, text)
		}
	}
	if strings.Contains(text, "⚠️") {
		t.Fatalf("a clean global view must not warn:\n%s", text)
	}
	for _, verb := range []string{VerbStatsScope, VerbStatsProfile, VerbStatsModel, VerbStatsExport, VerbStatsResetI, VerbStatsResetG} {
		if !hasButton(screen, verb) {
			t.Fatalf("statistics screen must carry a %s button", verb)
		}
	}
}

func TestStatisticsScreenUnavailableWithoutCollector(t *testing.T) {
	manager := NewManager(nil)
	service := adminconfig.NewService(newRecordingStore(), nil, nil)
	c := NewController(manager, service, []int64{testAdminID}, nil)

	_, screen := openStats(t, c)
	text := screen.Text
	if !strings.Contains(text, "Statistics are not available.") {
		t.Fatalf("nil collector must keep the unavailable text:\n%s", text)
	}
	if strings.Contains(text, "🔗 Interaction") {
		t.Fatalf("nil collector must not render an interaction view:\n%s", text)
	}
	if hasButton(screen, VerbStatsResetI) {
		t.Fatalf("nil collector must not offer statistics actions")
	}
}

func TestStatisticsProfileFilterCycles(t *testing.T) {
	c, _ := newTestController(t)
	seedInteraction(t, c, testGroupID, "m1")

	session, _ := openStats(t, c)

	// First tap: All → non_interactive. The seeded data lives under
	// talk_low, so the narrowed selection is empty — and must say so
	// instead of claiming an empty dataset or showing bare zero counters.
	outcome := tap(t, c, session, VerbStatsProfile)
	text := outcome.Render.Built.Text
	if !strings.Contains(text, "profile: Non-interactive") {
		t.Fatalf("first profile tap must select non_interactive:\n%s", text)
	}
	if !strings.Contains(text, "No observations match this selection.") {
		t.Fatalf("an empty narrowed selection must be labelled:\n%s", text)
	}
	if strings.Contains(text, "No interaction observations yet.") {
		t.Fatalf("a narrowed selection must not claim an empty dataset:\n%s", text)
	}

	// Cycle to talk_low: the seeded data becomes visible again.
	for i := 0; i < 3; i++ {
		outcome = tap(t, c, session, VerbStatsProfile)
	}
	if !strings.Contains(outcome.Render.Built.Text, "profile: Talk (low)") {
		t.Fatalf("cycling must reach talk_low:\n%s", outcome.Render.Built.Text)
	}
	if !strings.Contains(outcome.Render.Built.Text, "Evaluated 1") {
		t.Fatalf("the matching filter must show the seeded evaluation:\n%s", outcome.Render.Built.Text)
	}

	// Cycle wraps back to All.
	for i := 0; i < 2; i++ {
		outcome = tap(t, c, session, VerbStatsProfile)
	}
	if !strings.Contains(outcome.Render.Built.Text, "profile: All") {
		t.Fatalf("the profile cycle must wrap back to All:\n%s", outcome.Render.Built.Text)
	}
}

func TestStatisticsModelFilterCycles(t *testing.T) {
	c, _ := newTestController(t)
	seedInteraction(t, c, testGroupID, "m1")
	seedInteraction(t, c, 200, "m2")

	session, _ := openStats(t, c)

	outcome := tap(t, c, session, VerbStatsModel)
	if !strings.Contains(outcome.Render.Built.Text, "model: m1") {
		t.Fatalf("first model tap must select the first observed model:\n%s", outcome.Render.Built.Text)
	}

	outcome = tap(t, c, session, VerbStatsModel)
	if !strings.Contains(outcome.Render.Built.Text, "model: m2") {
		t.Fatalf("second model tap must select m2:\n%s", outcome.Render.Built.Text)
	}

	// Wrap back to All after the last observed model.
	outcome = tap(t, c, session, VerbStatsModel)
	if !strings.Contains(outcome.Render.Built.Text, "model: All") {
		t.Fatalf("the model cycle must wrap to All:\n%s", outcome.Render.Built.Text)
	}
	if !strings.Contains(outcome.Render.Built.Text, "Evaluated 2") {
		t.Fatalf("the unfiltered view must show both evaluations:\n%s", outcome.Render.Built.Text)
	}
}

func TestStatisticsModelFilterSkipsUnsetModel(t *testing.T) {
	c, _ := newTestController(t)
	// Traffic recorded before any decision model was configured (and
	// Non-Interactive traffic) carries the unset "" decision model.
	seedInteraction(t, c, testGroupID, "")
	seedInteraction(t, c, 200, "m1")

	session, _ := openStats(t, c)

	// The first tap must reach the named model — an "" choice would keep
	// the cycle wedged on All forever, since cycleValue matches the first
	// empty entry every time.
	outcome := tap(t, c, session, VerbStatsModel)
	if !strings.Contains(outcome.Render.Built.Text, "model: m1") {
		t.Fatalf("first model tap must select m1, skipping the unset model:\n%s", outcome.Render.Built.Text)
	}

	outcome = tap(t, c, session, VerbStatsModel)
	if !strings.Contains(outcome.Render.Built.Text, "model: All") {
		t.Fatalf("second model tap must wrap back to All:\n%s", outcome.Render.Built.Text)
	}
	// The unset-model traffic stays visible under All.
	if !strings.Contains(outcome.Render.Built.Text, "Evaluated 2") {
		t.Fatalf("All must cover both evaluations:\n%s", outcome.Render.Built.Text)
	}
}

func TestStatisticsScopePickerAndChatScope(t *testing.T) {
	c, store := newTestController(t)
	store.mu.Lock()
	store.catalog = append(store.catalog, adminconfig.ChatCatalogEntry{
		ChatID: 200, ChatType: "private", Title: "Second Chat",
	})
	store.mu.Unlock()
	seedInteraction(t, c, testGroupID, "m1")
	seedInteraction(t, c, 200, "m2")

	session, _ := openStats(t, c)

	outcome := tap(t, c, session, VerbStatsScope)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenStatsScope {
		t.Fatalf("scope tap must open the picker: %+v", outcome.Render)
	}
	picker := outcome.Render.Built
	if !hasButtonLabel(picker, "○ Group Foo") || !hasButtonLabel(picker, "○ Second Chat") {
		t.Fatalf("picker must list catalog chats:\n%s", picker.Text)
	}
	if !hasButtonLabel(picker, "● Global") {
		t.Fatalf("picker must mark the current global scope")
	}

	// Select the test group: the screen re-renders scoped to it.
	outcome = tap(t, c, session, VerbStatsScopeSet, strconv.FormatInt(testGroupID, 10))
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenStatistics {
		t.Fatalf("scope selection must return to the statistics screen: %+v", outcome.Render)
	}
	text := outcome.Render.Built.Text
	if !strings.Contains(text, "Scope: Group Foo") {
		t.Fatalf("chat scope must be labelled:\n%s", text)
	}
	if !strings.Contains(text, "Eligible 1") || strings.Contains(text, "Eligible 2") {
		t.Fatalf("chat scope must exclude other chats' submissions:\n%s", text)
	}

	// Reopen the picker: the selection is marked; going global restores the
	// whole dataset.
	outcome = tap(t, c, session, VerbStatsScope)
	if !hasButtonLabel(outcome.Render.Built, "● Group Foo") {
		t.Fatalf("picker must mark the active chat")
	}
	outcome = tap(t, c, session, VerbStatsScopeSet, "g")
	if !strings.Contains(outcome.Render.Built.Text, "Scope: Global") ||
		!strings.Contains(outcome.Render.Built.Text, "Eligible 2") {
		t.Fatalf("global scope must show every chat again:\n%s", outcome.Render.Built.Text)
	}
}

func TestStatsExportDeliversScopedJSON(t *testing.T) {
	c, _ := newTestController(t)
	seedInteraction(t, c, testGroupID, "m1")

	session, _ := openStats(t, c)

	// Scope to the chat, filter to its only observed model, then export.
	tap(t, c, session, VerbStatsScope)
	tap(t, c, session, VerbStatsScopeSet, strconv.FormatInt(testGroupID, 10))
	tap(t, c, session, VerbStatsModel)
	outcome := tap(t, c, session, VerbStatsExport)

	if outcome.Document == nil {
		t.Fatalf("export must deliver a JSON document")
	}
	if !strings.HasPrefix(outcome.Document.Filename, "interaction-stats-") ||
		!strings.HasSuffix(outcome.Document.Filename, ".json") {
		t.Fatalf("export filename wrong: %q", outcome.Document.Filename)
	}

	var decoded struct {
		Schema  string `json:"schema"`
		Version int    `json:"version"`
		Scope   struct {
			Kind   string `json:"kind"`
			ChatID *int64 `json:"chat_id"`
		} `json:"scope"`
		Filters struct {
			DecisionModel string `json:"decision_model"`
		} `json:"filters_applied"`
		Submission *struct{} `json:"submission"`
		Notes      struct {
			OmittedUnderFilters []string `json:"omitted_under_filters"`
		} `json:"notes"`
	}
	if err := json.Unmarshal(outcome.Document.Content, &decoded); err != nil {
		t.Fatalf("export must decode: %v", err)
	}
	if decoded.Schema != statistics.InteractionSchemaName || decoded.Version != statistics.InteractionSchemaVersion {
		t.Fatalf("export schema/version wrong: %s v%d", decoded.Schema, decoded.Version)
	}
	if decoded.Scope.Kind != "chat" || decoded.Scope.ChatID == nil || *decoded.Scope.ChatID != testGroupID {
		t.Fatalf("export must carry the session scope: %+v", decoded.Scope)
	}
	if decoded.Filters.DecisionModel != "m1" {
		t.Fatalf("export must carry the active model filter: %+v", decoded.Filters)
	}
	if decoded.Submission != nil || len(decoded.Notes.OmittedUnderFilters) != 2 {
		t.Fatalf("model-filtered export must omit the chat-keyed sections: %+v", decoded.Notes)
	}
}

func TestStatsResetsAreConfirmedAndGlobal(t *testing.T) {
	c, _ := newTestController(t)
	seedInteraction(t, c, testGroupID, "m1")
	c.stats.GroupRequest()
	c.stats.PrivateRequest()

	session, _ := openStats(t, c)

	// The interaction reset asks with the global blast radius stated.
	outcome := tap(t, c, session, VerbStatsResetI)
	if outcome.Render == nil || outcome.Render.Screen.Kind != ScreenConfirm {
		t.Fatalf("reset must confirm: %+v", outcome.Render)
	}
	if !strings.Contains(outcome.Render.Built.Text, "GLOBAL") {
		t.Fatalf("the confirm description must state the global scope:\n%s", outcome.Render.Built.Text)
	}

	// Declining changes nothing.
	tap(t, c, session, VerbConfirmNo)
	if got := c.stats.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Period.Resets; got != 0 {
		t.Fatalf("declined reset must not touch the dataset, resets=%d", got)
	}

	// Confirming resets interaction statistics; the fresh period is empty.
	tap(t, c, session, VerbStatsResetI)
	outcome = tap(t, c, session, VerbConfirmYes)
	if got := c.stats.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Period.Resets; got != 1 {
		t.Fatalf("confirmed reset must increment the period resets, got %d", got)
	}
	if !strings.Contains(outcome.Render.Built.Text, "No interaction observations yet.") {
		t.Fatalf("the fresh period must render empty:\n%s", outcome.Render.Built.Text)
	}

	// The general reset zeroes general counters but keeps process uptime.
	c.stats.GroupRequest()
	tap(t, c, session, VerbStatsResetG)
	tap(t, c, session, VerbConfirmYes)
	general := c.stats.GeneralSnapshot()
	if general.GroupRequests != 0 || general.PrivateRequests != 0 {
		t.Fatalf("general reset must zero the counters: %+v", general)
	}
	if general.Uptime == "" {
		t.Fatalf("general reset must keep the process uptime")
	}
	// The interaction dataset survives a general reset.
	if got := c.stats.InteractionSnapshot(statistics.GlobalScope(), statistics.InteractionFilters{}).Period.Resets; got != 1 {
		t.Fatalf("general reset must not touch interaction statistics, resets=%d", got)
	}
}

func TestStatsActionsWithoutCollectorAreRejected(t *testing.T) {
	manager := NewManager(nil)
	service := adminconfig.NewService(newRecordingStore(), nil, nil)
	c := NewController(manager, service, []int64{testAdminID}, nil)

	session := mustOpen(t, c)
	session.mu.Lock()
	seq, msgID := session.Seq, session.MsgID
	session.mu.Unlock()

	// Invalid statistics actions are handled outcomes ("Unknown action"),
	// never propagated errors and never a crash.
	for _, verb := range []string{VerbStatsExport, VerbStatsResetI, VerbStatsResetG, VerbStatsModel} {
		outcome, err := c.HandleCallback(context.Background(), testAdminID, msgID, EncodeAction(verb, seq))
		if err != nil {
			t.Fatalf("%s without a collector: unexpected error %v", verb, err)
		}
		if outcome.Answer != AnswerUnknown {
			t.Fatalf("%s without a collector must answer %q, got %q", verb, AnswerUnknown, outcome.Answer)
		}
	}
}

func TestStatisticsWarnsOnFoldedSelection(t *testing.T) {
	c, _ := newTestController(t)

	// Fill the chat cap so overflow folding becomes active.
	for chat := int64(1); chat <= statistics.MaxTrackedChats+3; chat++ {
		seedInteraction(t, c, chat, "m1")
	}

	session, _ := openStats(t, c)

	// The profile filter selects a profile with no tracked buckets: bare
	// zeros are never presented as truth.
	outcome := tap(t, c, session, VerbStatsProfile)
	if !strings.Contains(outcome.Render.Built.Text, "⚠️") {
		t.Fatalf("a folded empty selection must warn:\n%s", outcome.Render.Built.Text)
	}
}

// captureStatsRenderer is a StatsReportRenderer test double: it records the
// report inputs and returns a stub payload (the controller never parses the
// PNG bytes) or a forced error.
func captureStatsRenderer(captured *[]pngreport.Report, failWith error) StatsReportRenderer {
	return func(input pngreport.Report) ([]byte, error) {
		*captured = append(*captured, input)
		if failWith != nil {
			return nil, failWith
		}

		return []byte("png-bytes"), nil
	}
}

func TestStatsExportAttachesPNGAndJSONFromOneSnapshot(t *testing.T) {
	var captured []pngreport.Report
	c, _ := newTestController(t, WithStatsReport(captureStatsRenderer(&captured, nil)))
	seedInteraction(t, c, testGroupID, "m1")
	seedInteraction(t, c, 200, "m2")

	session, _ := openStats(t, c)
	outcome := tap(t, c, session, VerbStatsExport)

	if len(captured) != 1 {
		t.Fatalf("the renderer must see exactly one report input, got %d", len(captured))
	}
	if outcome.Photo == nil || string(outcome.Photo.Content) != "png-bytes" {
		t.Fatalf("export must deliver the rendered photo: %+v", outcome.Photo)
	}
	if !strings.HasPrefix(outcome.Photo.Filename, "interaction-stats-") ||
		!strings.HasSuffix(outcome.Photo.Filename, ".png") {
		t.Fatalf("photo filename wrong: %q", outcome.Photo.Filename)
	}
	if outcome.Document == nil {
		t.Fatalf("export must deliver the JSON document")
	}

	// Single-snapshot reuse: the PNG input and the canonical JSON must
	// carry the same numbers.
	var decoded struct {
		Submission struct {
			Submitted uint64 `json:"submitted"`
		} `json:"submission"`
		Decision struct {
			Totals struct {
				EvaluatedAttempts uint64 `json:"evaluated_attempts"`
			} `json:"totals"`
		} `json:"decision"`
	}
	if err := json.Unmarshal(outcome.Document.Content, &decoded); err != nil {
		t.Fatalf("export must decode: %v", err)
	}
	snap := captured[0].Snapshot
	if snap.Submission == nil || snap.Submission.Submitted != decoded.Submission.Submitted {
		t.Fatalf("PNG input snapshot must match the JSON totals: %+v vs %d",
			snap.Submission, decoded.Submission.Submitted)
	}
	if snap.Decision.Totals.EvaluatedAttempts != decoded.Decision.Totals.EvaluatedAttempts {
		t.Fatalf("PNG input decision totals must match the JSON: %d vs %d",
			snap.Decision.Totals.EvaluatedAttempts, decoded.Decision.Totals.EvaluatedAttempts)
	}

	// No profile filter: no threshold annotations.
	if captured[0].Annotations != nil {
		t.Fatalf("an unfiltered export must not carry annotations: %+v", captured[0].Annotations)
	}
	if outcome.Message != nil {
		t.Fatalf("a successful render must not notify: %+v", outcome.Message)
	}
}

func TestStatsExportAnnotationsFollowProfileFilter(t *testing.T) {
	var captured []pngreport.Report
	c, _ := newTestController(t, WithStatsReport(captureStatsRenderer(&captured, nil)))
	seedInteraction(t, c, testGroupID, "m1")

	session, _ := openStats(t, c)

	// Cycle to talk_low (first tap lands on non_interactive).
	for i := 0; i < 4; i++ {
		tap(t, c, session, VerbStatsProfile)
	}
	tap(t, c, session, VerbStatsExport)

	if len(captured) != 1 {
		t.Fatalf("the renderer must see exactly one report input, got %d", len(captured))
	}
	annotations := captured[0].Annotations
	if annotations == nil {
		t.Fatalf("a single-profile export must carry threshold annotations")
	}
	if annotations.ProfileID != "talk_low" {
		t.Fatalf("annotations profile = %q, want talk_low", annotations.ProfileID)
	}
	// Values reflect the CURRENT preset, compared against the real profile.
	profile, ok := interactivity.ProfileByID(adminconfig.InteractionProfile("talk_low"))
	if !ok {
		t.Fatalf("talk_low must resolve")
	}
	if annotations.ReactionThreshold != profile.ReactionThreshold ||
		annotations.ReplyThreshold != profile.ReplyThreshold ||
		annotations.MaxIntrusion != profile.MaxIntrusion {
		t.Fatalf("annotation thresholds must match the preset: %+v vs %+v",
			*annotations, profile)
	}
}

func TestStatsExportRenderFailureKeepsJSON(t *testing.T) {
	var captured []pngreport.Report
	c, _ := newTestController(t, WithStatsReport(captureStatsRenderer(&captured, context.DeadlineExceeded)))
	seedInteraction(t, c, testGroupID, "m1")

	session, _ := openStats(t, c)
	outcome := tap(t, c, session, VerbStatsExport)

	// The photo is skipped, the canonical JSON still delivered, and the
	// admin told why — the failure must not break the export action.
	if outcome.Photo != nil {
		t.Fatalf("a failed render must not attach a photo: %+v", outcome.Photo)
	}
	if outcome.Document == nil {
		t.Fatalf("a failed render must still deliver the JSON document")
	}
	var decoded struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(outcome.Document.Content, &decoded); err != nil {
		t.Fatalf("the JSON export must decode: %v", err)
	}
	if decoded.Schema != statistics.InteractionSchemaName {
		t.Fatalf("schema = %q", decoded.Schema)
	}
	if outcome.Message == nil || !strings.Contains(outcome.Message.Text, "PNG report rendering failed") {
		t.Fatalf("a failed render must notify the admin: %+v", outcome.Message)
	}
}

// fakeStatsPersister scripts the durability outcome of a reset.
type fakeStatsPersister struct {
	outcome  statistics.DurableOutcome
	datasets []string
	gens     []uint64
}

func (f *fakeStatsPersister) EnsureDurable(_ context.Context, dataset string, generation uint64) statistics.DurableOutcome {
	f.datasets = append(f.datasets, dataset)
	f.gens = append(f.gens, generation)

	return f.outcome
}

func TestInteractionResetNoticeReflectsDurability(t *testing.T) {
	cases := []struct {
		name    string
		outcome statistics.DurableOutcome
		want    []string
		notWant []string
	}{
		{"durable", statistics.DurableOutcome{Durable: true, State: statistics.PersistEnabled},
			[]string{"Reset saved."}, []string{"retried", "memory only"}},
		{"temporary write failure promises a retry", statistics.DurableOutcome{State: statistics.PersistWriteFailing},
			[]string{"saving it failed", "will be retried", "previous statistics come back"}, []string{"Reset saved."}},
		{"disabled persistence promises no retry", statistics.DurableOutcome{State: statistics.PersistDisabledNewerFormat},
			[]string{"in memory only", "newer format", "will not be saved", "Previously stored data remains unchanged"}, []string{"retried", "Reset saved.", "loaded again", "after a restart"}},
		{"quarantine failure promises no retry", statistics.DurableOutcome{State: statistics.PersistDisabledQuarantineFailed},
			[]string{"in memory only", "could not be set aside", "will not be saved"}, []string{"retried", "loaded again"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			persister := &fakeStatsPersister{outcome: tc.outcome}
			c, _ := newTestController(t, WithStatsPersistence(persister))
			seedInteraction(t, c, testGroupID, "m1")
			session, _ := openStats(t, c)

			tap(t, c, session, VerbStatsResetI)
			outcome := tap(t, c, session, VerbConfirmYes)

			text := outcome.Render.Built.Text
			// An unsaved reset is a warning, never a plain success.
			mark := "⚠️ "
			if tc.outcome.Durable {
				mark = "✅ "
			}
			if !strings.HasPrefix(text, mark) || strings.Count(text, "⚠️") > 1 {
				t.Fatalf("notice must start with %q and warn at most once:\n%s", mark, text)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("notice must contain %q:\n%s", want, text)
				}
			}
			for _, bad := range tc.notWant {
				if strings.Contains(text, bad) {
					t.Fatalf("notice must not contain %q:\n%s", bad, text)
				}
			}
			if len(persister.datasets) != 1 || persister.datasets[0] != statistics.InteractionDatasetName || persister.gens[0] != 1 {
				t.Fatalf("the reset generation must be handed to the persister: %v %v", persister.datasets, persister.gens)
			}
		})
	}
}

func TestGeneralResetDoesNotTouchPersistence(t *testing.T) {
	persister := &fakeStatsPersister{outcome: statistics.DurableOutcome{Durable: true}}
	c, _ := newTestController(t, WithStatsPersistence(persister))
	c.stats.GroupRequest()
	session, _ := openStats(t, c)

	tap(t, c, session, VerbStatsResetG)
	tap(t, c, session, VerbConfirmYes)

	if len(persister.datasets) != 0 {
		t.Fatalf("general statistics are ephemeral and must not be persisted: %v", persister.datasets)
	}
}

// fixStatsClock swaps the controller's collector for a fixed-clock one, so
// the general snapshot (its uptime included) is reproducible.
func fixStatsClock(c *Controller) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	c.stats = statistics.NewCollector(statistics.Config{Now: func() time.Time { return now }})
}

type statsScreenCtxKey struct{}

func TestStatisticsScreenShowsLiveStatus(t *testing.T) {
	var calls int
	c, _ := newTestController(t, WithLiveStatus(func(context.Context) statistics.LiveStatus {
		calls++

		return statistics.LiveStatus{
			History: &statistics.HistoryStatus{
				Backend:      "remote",
				Availability: statistics.AvailabilityStatus{State: "available"},
				Daemon:       &statistics.DaemonStatus{Uptime: "1m0s"},
			},
			Alerts: &statistics.AlertsStatus{},
		}
	}))
	fixStatsClock(c)

	_, screen := openStats(t, c)
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1 per render", calls)
	}

	text := screen.Text
	general := statistics.GeneralJSON(c.stats.GeneralSnapshot())
	if !strings.HasPrefix(text, "📊 Statistics\n\n"+strings.TrimSuffix(general, "\n}")) {
		t.Errorf("the screen must open with the header and the general keys:\n%s", text)
	}
	for _, want := range []string{`"history": {`, `"alerts": {`, `"uptime"`, "🔗 Interaction"} {
		if !strings.Contains(text, want) {
			t.Errorf("statistics screen must contain %q:\n%s", want, text)
		}
	}
	if strings.Index(text, `"alerts": {`) > strings.Index(text, "🔗 Interaction") {
		t.Errorf("the JSON must come before the interaction section:\n%s", text)
	}
}

func TestStatisticsScreenLiveStatusGetsTheBuilderContext(t *testing.T) {
	var got any
	c, _ := newTestController(t, WithLiveStatus(func(ctx context.Context) statistics.LiveStatus {
		got = ctx.Value(statsScreenCtxKey{})

		return statistics.LiveStatus{}
	}))

	ctx := context.WithValue(context.Background(), statsScreenCtxKey{}, "render")
	if _, err := c.buildScreen(ctx, 1, ScreenState{Kind: ScreenStatistics}); err != nil {
		t.Fatalf("buildScreen: %v", err)
	}
	if got != "render" {
		t.Fatalf("provider must get the builder's context, got value %v", got)
	}
}

func TestStatisticsScreenWithoutLiveStatus(t *testing.T) {
	c, _ := newTestController(t)
	fixStatsClock(c)

	_, screen := openStats(t, c)

	want := "📊 Statistics\n\n" + statistics.GeneralJSON(c.stats.GeneralSnapshot()) + "\n\n🔗 Interaction"
	if !strings.HasPrefix(screen.Text, want) {
		t.Fatalf("without a provider the screen must stay unchanged:\ngot:\n%s\nwant prefix:\n%s", screen.Text, want)
	}
	if strings.Contains(screen.Text, `"history"`) || strings.Contains(screen.Text, `"alerts"`) {
		t.Fatalf("without a provider no live block is shown:\n%s", screen.Text)
	}
}

// worstCaseLiveStatus mirrors the statistics package's worst-case block:
// every field at its widest.
func worstCaseLiveStatus() statistics.LiveStatus {
	const maxInt64 = int64(9223372036854775807)
	const maxUint64 = uint64(18446744073709551615)

	now := time.Date(2026, 12, 11, 10, 11, 12, 0, time.UTC)

	return statistics.LiveStatus{
		History: &statistics.HistoryStatus{
			Backend:      "remote",
			Availability: statistics.AvailabilityStatus{State: "unavailable", Since: now},
			Conversations: &statistics.ConversationTotals{
				Streams: 1 << 62, Messages: 1 << 62, ApproxBytes: maxInt64,
				StreamEvictions: maxInt64, TrimmedMessages: maxInt64,
				SummaryCommits: maxInt64, SummaryRejections: maxInt64,
			},
			ConversationsError: "incompatible",
			ImageCache: &statistics.ImageCacheTotals{
				Entries: 1 << 62, ApproxBytes: maxInt64, Hits: maxInt64,
				Misses: maxInt64, Evictions: maxInt64,
			},
			ImageCacheError: "epoch_changed",
			Daemon: &statistics.DaemonStatus{
				BuildVersion: strings.Repeat("v", 40), Epoch: "abcdef12",
				Uptime: "1234h5m6s", Error: "unavailable",
				EpochChanges: maxInt64, ObservedFailures: maxInt64,
			},
			Gate: &statistics.GateTotals{
				Closures: maxInt64, ClosedTotal: "1234h5m6s",
				ClosedSince: now, CatchUpUpdates: maxInt64,
			},
			Outbox: &statistics.OutboxTotals{
				Depth: 1 << 62, Bytes: maxInt64, Queued: maxInt64,
				Flushed: maxInt64, Dropped: maxInt64, Lost: maxInt64,
			},
			OldMessagesSkipped: maxInt64,
		},
		Alerts: &statistics.AlertsStatus{
			Open: []statistics.OpenAlert{
				{Key: "historyd.unavailable", Since: now, Notified: true, Resolving: true},
				{Key: "historyd.incompatible", Since: now, Notified: true, Resolving: true},
			},
			Raised: maxUint64, Resolved: maxUint64, Events: maxUint64,
			Sent: maxUint64, SendFailures: maxUint64, Undelivered: maxUint64,
		},
	}
}

func TestStatisticsScreenKeepsInteractionTail(t *testing.T) {
	general := statistics.StatusJSON(statistics.GeneralSnapshot{Uptime: "1234h5m6.123456789s"}, worstCaseLiveStatus())
	view := func(lines int) *InteractionStatsView {
		summary := make([]string, lines)
		for i := range summary {
			summary[i] = "Summary line " + strconv.Itoa(i) + strings.Repeat(" ·", 30)
		}
		summary[lines-1] = "Last summary line"

		return &InteractionStatsView{
			Mode: "live", RubricVersion: 1, ScopeLabel: "Global", ProfileLabel: "All", ModelLabel: "All",
			Summary: summary, HasData: true, Warning: "Folded selection warning",
		}
	}

	t.Run("fits", func(t *testing.T) {
		screen := screenBuilder{seq: 1}.statistics(StatisticsData{General: general, Interaction: view(4)})
		if !strings.Contains(screen.Text, general) {
			t.Fatalf("a fitting worst-case block must be shown whole:\n%s", screen.Text)
		}
		for _, want := range []string{"Last summary line", "⚠️ Folded selection warning"} {
			if !strings.Contains(screen.Text, want) {
				t.Fatalf("screen must keep %q:\n%s", want, screen.Text)
			}
		}
	})

	t.Run("overflow", func(t *testing.T) {
		data := StatisticsData{General: general, Interaction: view(30)}
		screen := screenBuilder{seq: 1}.statistics(data)
		text := screen.Text

		if n := utf8.RuneCountInString(text); n > 3800 {
			t.Fatalf("screen is %d runes, budget 3800", n)
		}
		for _, want := range []string{"Last summary line", "⚠️ Folded selection warning", "Summary line 0 "} {
			if !strings.Contains(text, want) {
				t.Fatalf("the interaction section must never be cut (missing %q):\n%s", want, text)
			}
		}
		head, _, found := strings.Cut(text, "\n\n🔗 Interaction")
		if !found {
			t.Fatalf("interaction header missing:\n%s", text)
		}
		jsonPart := strings.TrimPrefix(head, "📊 Statistics\n\n")
		if !strings.HasSuffix(jsonPart, "\n…") {
			t.Fatalf("a cut JSON block must end with … on its own line:\n%s", jsonPart)
		}
		kept := strings.TrimSuffix(jsonPart, "\n…")
		if !strings.HasPrefix(general, kept+"\n") {
			t.Fatalf("the JSON must be cut at a line boundary:\n%s", kept)
		}
	})
}

func TestTruncateLines(t *testing.T) {
	t.Parallel()

	text := "{\n  \"a\": 1,\n  \"b\": 2\n}"
	for _, tc := range []struct {
		limit int
		want  string
	}{
		{limit: 100, want: text},
		{limit: len(text), want: text},
		{limit: 14, want: "{\n  \"a\": 1,\n…"},
		{limit: 13, want: "{\n  \"a\": 1,\n…"},
		{limit: 12, want: "{\n…"},
		{limit: 3, want: "{\n…"},
		{limit: 2, want: "…"},
		{limit: 1, want: "…"},
		{limit: 0, want: ""},
		{limit: -5, want: ""},
	} {
		if got := truncateLines(text, tc.limit); got != tc.want {
			t.Errorf("truncateLines(limit %d) = %q, want %q", tc.limit, got, tc.want)
		}
		if n := utf8.RuneCountInString(truncateLines(text, tc.limit)); tc.limit >= 0 && n > tc.limit {
			t.Errorf("truncateLines(limit %d) is %d runes", tc.limit, n)
		}
	}
}
