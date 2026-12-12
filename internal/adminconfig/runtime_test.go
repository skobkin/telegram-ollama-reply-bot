package adminconfig

import (
	"testing"
	"time"
)

func TestDefaultRuntimeSettingsKeepTodaysDefaults(t *testing.T) {
	got := DefaultRuntimeSettings()
	want := RuntimeSettings{
		ToolLoopMaxIterations:        6,
		StickerProactiveCooldown:     30 * time.Second,
		ProcessingTimeout:            30 * time.Second,
		HistoryWindow:                15,
		HistorySummaryThreshold:      5,
		DecisionHistoryLimit:         10,
		DecisionTimeout:              60 * time.Second,
		DecisionInputBudgetBytes:     96 << 10,
		AutoSummaryMinTextLength:     2000,
		AutoSummaryURLCooldown:       12 * time.Hour,
		AutoSummaryMaxLinks:          3,
		ImageRecognizer:              RecognizerOpenAICompat,
		ImageGenerationCooldown:      60 * time.Second,
		ImageGenerationTimeout:       60 * time.Second,
		ImageGenerationMaxConcurrent: 2,
		SearchProviders:              nil,
		ContentExtractors:            []string{ExtractorReadability, ExtractorTrafilatura, ExtractorDomDistiller},
		FetchTimeout:                 10 * time.Second,
		FetchMaxBodyBytes:            2 << 20,
		FetchMaxRedirects:            5,
		FetchUserAgent:               DefaultFetchUserAgent,
		LogLevel:                     LogLevelInfo,
		AuditRetentionDays:           180,

		ScheduledTasksMaxPerChat:         5,
		ScheduledTasksPauseAfterFailures: 3,
		ScheduledTaskTimeout:             0,
	}
	if !got.Equal(want) {
		t.Fatalf("defaults drifted:\n got %+v\nwant %+v", got, want)
	}
}

func TestImageGenerationDeadlineShortfall(t *testing.T) {
	cases := []struct {
		name       string
		processing time.Duration
		generation time.Duration
		wantShort  bool
		wantRec    time.Duration
	}{
		{"default 30s turn cannot fit a 60s generation", 30 * time.Second, 60 * time.Second, true, 90 * time.Second},
		{"exactly the recommendation fits", 90 * time.Second, 60 * time.Second, false, 90 * time.Second},
		{"just below the recommendation", 89 * time.Second, 60 * time.Second, true, 90 * time.Second},
		{"a short generation fits the turn", 60 * time.Second, 20 * time.Second, false, 50 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtime := DefaultRuntimeSettings()
			runtime.ProcessingTimeout = tc.processing
			runtime.ImageGenerationTimeout = tc.generation

			recommended, short := runtime.ImageGenerationDeadlineShortfall()
			if short != tc.wantShort || recommended != tc.wantRec {
				t.Fatalf("shortfall = (%s, %v), want (%s, %v)", recommended, short, tc.wantRec, tc.wantShort)
			}
		})
	}
}

func TestRuntimeFieldSpecsAreComplete(t *testing.T) {
	defaults := DefaultRuntimeSettings()
	seen := map[string]bool{}
	for _, spec := range RuntimeFieldSpecs() {
		if seen[spec.Name] {
			t.Fatalf("duplicate runtime field %q", spec.Name)
		}
		seen[spec.Name] = true
		if spec.Label == "" || spec.Help == "" {
			t.Fatalf("runtime field %q needs a label and a help text", spec.Name)
		}
		value, ok := defaults.FieldValue(spec.Name)
		if !ok {
			t.Fatalf("runtime field %q has no value accessor", spec.Name)
		}
		if value != spec.Default {
			t.Fatalf("runtime field %q: default settings give %q, spec default is %q", spec.Name, value, spec.Default)
		}
		if canonical, err := spec.ParseAndValidate(spec.Default); err != nil || canonical != spec.Default {
			t.Fatalf("runtime field %q: default %q is not canonical (%q, %v)", spec.Name, spec.Default, canonical, err)
		}
		for _, preset := range spec.Presets {
			if canonical, err := spec.ParseAndValidate(preset); err != nil || canonical != preset {
				t.Fatalf("runtime field %q: preset %q is not a canonical valid value (%q, %v)", spec.Name, preset, canonical, err)
			}
		}
	}
	if len(seen) != 26 {
		t.Fatalf("expected 26 runtime fields, got %d", len(seen))
	}
}

func TestRuntimeSettingsSetFieldValueRoundTrip(t *testing.T) {
	cases := map[string]string{
		"tool_loop_max_iterations":        "10",
		"processing_timeout":              "1m30s",
		"decision_input_budget_bytes":     "262144",
		"search_providers":                "kagi,tavily",
		"content_extractors":              "trafilatura",
		"fetch_user_agent":                "TestAgent/1.0",
		"log_level":                       "debug",
		"image_recognizer":                "minimax_vlm",
		"sticker_proactive_cooldown":      "0s",
		"image_generation_max_concurrent": "4",
		"audit_retention_days":            "0",
	}
	settings := DefaultRuntimeSettings()
	for name, value := range cases {
		if err := settings.SetFieldValue(name, value); err != nil {
			t.Fatalf("set %s=%q: %v", name, value, err)
		}
		got, ok := settings.FieldValue(name)
		if !ok || got != value {
			t.Fatalf("%s: want %q, got %q (ok=%v)", name, value, got, ok)
		}
	}
	if settings.ProcessingTimeout != 90*time.Second || settings.DecisionInputBudgetBytes != 256<<10 {
		t.Fatalf("typed values not applied: %+v", settings)
	}
	if err := settings.SetFieldValue("no_such_field", "1"); err == nil {
		t.Fatalf("expected an unknown field to be rejected")
	}
	if _, ok := settings.FieldValue("character_name"); ok {
		t.Fatalf("non-runtime fields must not resolve through RuntimeSettings")
	}
}

func TestRuntimeFieldSpecLookup(t *testing.T) {
	spec, ok := RuntimeFieldSpec("fetch_max_redirects")
	if !ok || spec.Kind != KindInt || spec.Min != 1 || spec.Max != 20 {
		t.Fatalf("unexpected spec: %+v ok=%v", spec, ok)
	}
	if _, ok := RuntimeFieldSpec("language"); ok {
		t.Fatalf("language is not a runtime field")
	}
}
