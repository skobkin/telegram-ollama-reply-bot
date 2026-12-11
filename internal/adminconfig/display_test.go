package adminconfig

import (
	"testing"
	"time"
)

func TestDisplayValue(t *testing.T) {
	t.Parallel()

	spec := func(name string) FieldSpec {
		for _, s := range append(GlobalFieldSpecs(), ChatFieldSpecs()...) {
			if s.Name == name {
				return s
			}
		}
		t.Fatalf("no field %q", name)

		return FieldSpec{}
	}
	tests := []struct {
		field string
		raw   string
		want  string
	}{
		{"show_reply_previews", "true", "On"},
		{"show_reply_previews", "false", "Off"},
		{"show_reply_previews", "", "Off"},
		{"web_search_enabled", "true", "On"},
		{"interaction_profile", "", InteractionProfileLabel(ProfileNonInteractive)},
		{"default_interactivity_mode", "", UnsetValue},
		{"chat_model", "", "⚠️ none selected"},
		{"chat_model", "gpt", "gpt"},
		{"summarize_model", "", "the chat model"},
		{"image_recognition_model", "", "the chat model"},
		{"image_generation_model", "", "none"},
		{"systemone_model", "", "unconfigured"},
		{"character_name", "", UnsetValue},
	}
	for _, tc := range tests {
		got := DisplayValue(spec(tc.field), tc.raw)
		if got != tc.want {
			t.Errorf("DisplayValue(%s, %q) = %q, want %q", tc.field, tc.raw, got, tc.want)
		}
	}

	if got, want := DisplayValue(spec("processing_timeout"), (90*time.Second).String()), spec("processing_timeout").FormatValue((90 * time.Second).String()); got != want {
		t.Errorf("duration = %q, want %q", got, want)
	}
}
