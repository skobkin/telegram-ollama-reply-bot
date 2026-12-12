package web

import (
	"os"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// fieldBlock is the markup of one field on the global settings page.
func fieldBlock(t *testing.T, page, name string) string {
	t.Helper()

	start := strings.Index(page, `id="`+fieldAnchor(name)+`"`)
	if start < 0 {
		t.Fatalf("no field %s on the page", name)
	}

	end := strings.Index(page[start:], `name="before.`+name+`"`)
	if end < 0 {
		t.Fatalf("field %s has no end marker", name)
	}

	return page[start : start+end]
}

func TestWidthClassOfEveryKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		spec adminconfig.FieldSpec
		want string
	}{
		{"int", adminconfig.FieldSpec{Kind: adminconfig.KindInt}, "short"},
		{"duration", adminconfig.FieldSpec{Kind: adminconfig.KindDuration}, "short"},
		{"size", adminconfig.FieldSpec{Kind: adminconfig.KindByteSize}, "short"},
		{"short string", adminconfig.FieldSpec{Kind: adminconfig.KindString, MaxLen: 64}, ""},
		{"string at the limit", adminconfig.FieldSpec{Kind: adminconfig.KindString, MaxLen: 256}, ""},
		{"long string", adminconfig.FieldSpec{Kind: adminconfig.KindString, MaxLen: 257}, "wide"},
		{"character name", mustSpec(t, "character_name"), ""},
		{"user agent", mustSpec(t, "fetch_user_agent"), "wide"},
		{"multiline", mustSpec(t, "decision_instructions"), "wide"},
		{"unlimited string", adminconfig.FieldSpec{Kind: adminconfig.KindString}, ""},
		{"enum", adminconfig.FieldSpec{Kind: adminconfig.KindEnum}, ""},
		{"bool", adminconfig.FieldSpec{Kind: adminconfig.KindBool}, ""},
		{"list", adminconfig.FieldSpec{Kind: adminconfig.KindList}, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := (fieldView{Spec: tt.spec}).Width(); got != tt.want {
				t.Errorf("Width() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPresetsMarkTheChipMatchingTheCurrentValue(t *testing.T) {
	t.Parallel()

	duration := mustSpec(t, "processing_timeout")

	tests := []struct {
		name    string
		spec    adminconfig.FieldSpec
		current string
		want    []presetView
	}{
		{
			"duration", duration, "1m",
			[]presetView{{"30s", "30s", false}, {"1m", "1m", true}, {"1m30s", "1m30s", false}, {"3m", "3m", false}},
		},
		{
			"another spelling of a preset", duration, "1m0s",
			[]presetView{{"30s", "30s", false}, {"1m", "1m", true}, {"1m30s", "1m30s", false}, {"3m", "3m", false}},
		},
		{
			"no preset matches", duration, "45s",
			[]presetView{{"30s", "30s", false}, {"1m", "1m", false}, {"1m30s", "1m30s", false}, {"3m", "3m", false}},
		},
		{
			"unparsable input", duration, "soon",
			[]presetView{{"30s", "30s", false}, {"1m", "1m", false}, {"1m30s", "1m30s", false}, {"3m", "3m", false}},
		},
		{
			"size is typed readably", mustSpec(t, "decision_input_budget_bytes"), "96 KiB",
			[]presetView{{"64 KiB", "64 KiB", false}, {"96 KiB", "96 KiB", true}, {"256 KiB", "256 KiB", false}},
		},
		{
			"int chips carry the number only", mustSpec(t, "history_window"), "15",
			[]presetView{{"10", "10", false}, {"15", "15", true}, {"30", "30", false}},
		},
		{
			"zero duration keeps its typable form and its label", mustSpec(t, "sticker_proactive_cooldown"), "0s",
			[]presetView{{"0s", "Off", true}, {"30s", "30s", false}, {"2m", "2m", false}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := (fieldView{Spec: tt.spec, Current: tt.current}).Presets()
			if len(got) != len(tt.want) {
				t.Fatalf("presets = %+v, want %+v", got, tt.want)
			}

			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("preset %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}

	for _, spec := range []adminconfig.FieldSpec{mustSpec(t, "language"), mustSpec(t, "default_interactivity_mode")} {
		if got := (fieldView{Spec: spec}).Presets(); got != nil {
			t.Errorf("%s has presets %+v", spec.Name, got)
		}
	}
}

func TestMetaJoinsTheConstraintsAndTheInheritedValue(t *testing.T) {
	t.Parallel()

	spec := mustSpec(t, "processing_timeout")

	tests := []struct {
		name string
		view fieldView
		want []string
	}{
		{"global", fieldView{Spec: spec, Global: true}, []string{spec.ConstraintsLine()}},
		{"chat inherits", fieldView{Spec: spec, Inherited: "30s"}, []string{spec.ConstraintsLine(), "Global value: 30s"}},
		{"chat overrides", fieldView{Spec: spec, Overridden: true, Inherited: "30s"}, []string{spec.ConstraintsLine()}},
		{"nothing to say", fieldView{Spec: mustSpec(t, "language"), Global: true}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := tt.view.Meta()
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("Meta() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIntSettingRendersANumberInputWithItsRange(t *testing.T) {
	t.Parallel()

	block := fieldBlock(t, newSettingsEnv(t, nil).settingsPage().Body.String(), "history_window")

	for _, want := range []string{
		`type="number"`, `inputmode="numeric"`, `min="0"`, `max="200"`, `step="1"`,
		`class="input--short"`, `name="f.history_window" value="15"`,
		`<span class="unit">messages</span>`,
		`<p class="field-meta"><span>Range 0–200 messages · default 15 messages</span></p>`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("history_window lacks %q in:\n%s", want, block)
		}
	}

	if strings.Contains(block, "<datalist") || strings.Contains(block, ` list="`) {
		t.Errorf("an int with presets must not use a datalist:\n%s", block)
	}

	// The unit-less int has no suffix.
	plain := fieldBlock(t, newSettingsEnv(t, nil).settingsPage().Body.String(), "tool_loop_max_iterations")
	if strings.Contains(plain, `class="unit"`) {
		t.Errorf("tool_loop_max_iterations has a unit suffix:\n%s", plain)
	}
}

func TestDurationSettingRendersChipsAndAPlainHintWithoutScript(t *testing.T) {
	t.Parallel()

	block := fieldBlock(t, newSettingsEnv(t, nil).settingsPage().Body.String(), "processing_timeout")

	for _, want := range []string{
		`type="text"`, `class="input--short"`, `name="f.processing_timeout" value="30s"`,
		`<div class="chips js-only" role="group" aria-label="Presets for Processing timeout">`,
		`<button type="button" class="chip" data-preset="30s" aria-pressed="true">30s</button>`,
		`<button type="button" class="chip" data-preset="1m" aria-pressed="false">1m</button>`,
		`<button type="button" class="chip" data-preset="1m30s" aria-pressed="false">1m30s</button>`,
		`<p class="field-presets-text" data-nojs-only>Presets: 30s · 1m · 1m30s · 3m</p>`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("processing_timeout lacks %q in:\n%s", want, block)
		}
	}

	if strings.Contains(block, "<datalist") || strings.Contains(block, ` list="`) {
		t.Errorf("a duration with presets must not use a datalist:\n%s", block)
	}

	if strings.Contains(block, `type="number"`) {
		t.Errorf("a duration must stay a text input:\n%s", block)
	}
}

func TestSizeSettingChipsFillTheReadableSpelling(t *testing.T) {
	t.Parallel()

	block := fieldBlock(t, newSettingsEnv(t, nil).settingsPage().Body.String(), "fetch_max_body_bytes")

	for _, want := range []string{
		`name="f.fetch_max_body_bytes" value="2 MiB"`,
		`data-preset="1 MiB" aria-pressed="false">1 MiB</button>`,
		`data-preset="2 MiB" aria-pressed="true">2 MiB</button>`,
		`data-preset="8 MiB" aria-pressed="false">8 MiB</button>`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("fetch_max_body_bytes lacks %q in:\n%s", want, block)
		}
	}
}

func TestZeroPresetKeepsItsTypableValueAndLabel(t *testing.T) {
	t.Parallel()

	block := fieldBlock(t, newSettingsEnv(t, nil).settingsPage().Body.String(), "sticker_proactive_cooldown")

	if want := `data-preset="0s" aria-pressed="false">Off</button>`; !strings.Contains(block, want) {
		t.Errorf("lacks %q in:\n%s", want, block)
	}
}

func TestOtherControlsKeepTheirMarkup(t *testing.T) {
	t.Parallel()

	page := newSettingsEnv(t, nil).settingsPage().Body.String()

	agent := fieldBlock(t, page, "fetch_user_agent")
	if !strings.Contains(agent, `type="text" class="input--wide"`) || strings.Contains(agent, `class="chips`) {
		t.Errorf("the user agent must be a wide text input without chips:\n%s", agent)
	}

	language := fieldBlock(t, page, "language")
	if strings.Contains(language, "input--") || strings.Contains(language, `class="chips`) {
		t.Errorf("a short string keeps the default width:\n%s", language)
	}
}

func TestChipsAndPresetsDoNotChangeThePostedForm(t *testing.T) {
	t.Parallel()

	env := newSettingsEnv(t, nil)
	form := browserForm(t, env.settingsPage().Body.String())

	for name, want := range map[string]string{
		"f.history_window":       "15",
		"f.processing_timeout":   "30s",
		"f.fetch_max_body_bytes": "2 MiB",
	} {
		if got := form[name]; len(got) != 1 || got[0] != want {
			t.Errorf("%s posts %q, want one value %q", name, got, want)
		}
	}

	if got := form["data-preset"]; got != nil {
		t.Errorf("a chip posts a value: %q", got)
	}
}

func TestStylesheetKnowsTheNewClasses(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("ui/static/app.css")
	if err != nil {
		t.Fatalf("read stylesheet: %v", err)
	}

	css := string(raw)
	for _, want := range []string{".chip", ".chips", ".input--short", ".input--wide", ".field-meta", "html:not(.js) .js-only", ".unit", ".control-row"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}
