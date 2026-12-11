package adminconfig

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDeploymentFieldHidden(t *testing.T) {
	t.Parallel()

	previewsOff := GlobalSettings{ShowReplyPreviews: false}
	previewsOn := GlobalSettings{ShowReplyPreviews: true}
	minimax := GlobalSettings{Runtime: &RuntimeSettings{ImageRecognizer: RecognizerMiniMaxVLM}}
	compat := GlobalSettings{Runtime: &RuntimeSettings{ImageRecognizer: RecognizerOpenAICompat}}

	tests := []struct {
		name     string
		d        Deployment
		field    string
		global   bool
		settings GlobalSettings
		want     bool
	}{
		{"preview master off hides preview_mode in chat scope", Deployment{}, "preview_mode", false, previewsOff, true},
		{"preview master off hides keep_tool_history in chat scope", Deployment{}, "keep_tool_history", false, previewsOff, true},
		{"preview master off keeps keep_tool_history in global scope", Deployment{}, "keep_tool_history", true, previewsOff, false},
		{"preview master on shows preview_mode", Deployment{}, "preview_mode", false, previewsOn, false},
		{"preview master off leaves other chat fields", Deployment{}, "chat_model", false, previewsOff, false},
		{"minimax hides the recognition model", Deployment{}, "image_recognition_model", true, minimax, true},
		{"openai-compatible shows the recognition model", Deployment{}, "image_recognition_model", true, compat, false},
		{"default recognizer shows the recognition model", Deployment{}, "image_recognition_model", true, GlobalSettings{}, false},
		{"no search hides the permission", Deployment{HideWebSearch: true}, "web_search_enabled", true, previewsOn, true},
		{"no search hides the providers", Deployment{HideWebSearch: true}, "search_providers", true, previewsOn, true},
		{"search shown by default", Deployment{}, "web_search_enabled", true, previewsOn, false},
		{"no generation hides the permission", Deployment{HideImageGeneration: true}, "image_generation_enabled", false, previewsOn, true},
		{"no generation hides the model", Deployment{HideImageGeneration: true}, "image_generation_model", true, previewsOn, true},
		{"no generation hides the cooldown", Deployment{HideImageGeneration: true}, "image_generation_cooldown", true, previewsOn, true},
		{"no generation hides the timeout", Deployment{HideImageGeneration: true}, "image_generation_timeout", true, previewsOn, true},
		{"no generation hides the concurrency", Deployment{HideImageGeneration: true}, "image_generation_max_concurrent", true, previewsOn, true},
		{"generation shown by default", Deployment{}, "image_generation_enabled", true, previewsOn, false},
		{"hide flags leave unrelated fields", Deployment{HideWebSearch: true, HideImageGeneration: true}, "chat_model", true, previewsOn, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.d.FieldHidden(tc.field, tc.global, tc.settings); got != tc.want {
				t.Fatalf("FieldHidden(%q, global=%v) = %v, want %v", tc.field, tc.global, got, tc.want)
			}
		})
	}
}

func TestDeploymentUnavailableReason(t *testing.T) {
	t.Parallel()

	d := Deployment{Unavailable: map[string]map[string]string{
		"image_recognizer": {RecognizerMiniMaxVLM: "no key"},
	}}
	if reason, ok := d.UnavailableReason("image_recognizer", RecognizerMiniMaxVLM); !ok || reason != "no key" {
		t.Fatalf("got %q, %v", reason, ok)
	}
	if _, ok := d.UnavailableReason("image_recognizer", RecognizerOpenAICompat); ok {
		t.Fatal("an unlisted option is available")
	}
	if _, ok := d.UnavailableReason("other", "x"); ok {
		t.Fatal("an unlisted field has nothing unavailable")
	}
	if _, ok := (Deployment{}).UnavailableReason("image_recognizer", "x"); ok {
		t.Fatal("a zero deployment has nothing unavailable")
	}
}

func TestDeploymentRecognizerStatus(t *testing.T) {
	t.Parallel()

	compat := func(model, chat string) GlobalSettings {
		return GlobalSettings{ImageRecognitionModel: model, ChatModel: chat}
	}
	tests := []struct {
		name     string
		d        Deployment
		settings GlobalSettings
		want     string
	}{
		{"main connector with image model", Deployment{}, compat("vis", "chat"),
			"🔎 Image recognition: OpenAI-compatible · main connector · model vis"},
		{"dedicated endpoint with chat model fallback", Deployment{ImageRecognitionEndpoint: "dedicated endpoint"}, compat("", "chat"),
			"🔎 Image recognition: OpenAI-compatible · dedicated endpoint · model chat (the chat model)"},
		{"no model", Deployment{}, compat("", ""),
			"🔎 Image recognition: OpenAI-compatible · main connector · ⚠️ no model selected"},
		{"minimax", Deployment{}, GlobalSettings{Runtime: &RuntimeSettings{ImageRecognizer: RecognizerMiniMaxVLM}},
			"🔎 Image recognition: MiniMax VLM"},
		{"unavailable recognizer", Deployment{Unavailable: map[string]map[string]string{
			"image_recognizer": {RecognizerMiniMaxVLM: "no API key"},
		}}, GlobalSettings{Runtime: &RuntimeSettings{ImageRecognizer: RecognizerMiniMaxVLM}},
			"⚠️ MiniMax VLM is selected, but no API key: image recognition is off."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.d.RecognizerStatus(tc.settings); got != tc.want {
				t.Fatalf("RecognizerStatus = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeploymentSectionStatus(t *testing.T) {
	t.Parallel()

	if lines := (Deployment{}).SectionStatus("pe", GlobalSettings{}); len(lines) != 0 {
		t.Fatalf("only the Images section has a status, got %v", lines)
	}

	lines := (Deployment{}).SectionStatus("ti", GlobalSettings{})
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "🔎 Image recognition:") {
		t.Fatalf("Images must lead with the recognizer line, got %v", lines)
	}

	short := GlobalSettings{Runtime: &RuntimeSettings{}}
	*short.Runtime = DefaultRuntimeSettings()
	short.Runtime.ProcessingTimeout = short.Runtime.ImageGenerationTimeout
	withWarning := (Deployment{}).SectionStatus("ti", short)
	if len(withWarning) != 2 || !strings.Contains(withWarning[1], "Processing timeout") ||
		!strings.Contains(withWarning[1], "Raise it in 💬 Replies & history.") {
		t.Fatalf("a short processing timeout must warn, got %v", withWarning)
	}

	// Without a generation backend the deadline warning is moot.
	if got := (Deployment{HideImageGeneration: true}).SectionStatus("ti", short); len(got) != 1 {
		t.Fatalf("hidden generation must drop the deadline warning, got %v", got)
	}
}

func TestDeploymentRecognizerState(t *testing.T) {
	t.Parallel()

	got := (Deployment{ImageRecognitionEndpoint: "dedicated endpoint"}).RecognizerState(GlobalSettings{ChatModel: "chat"})
	want := RecognizerState{
		Label: "OpenAI-compatible", OpenAICompat: true, Endpoint: "dedicated endpoint", Model: "chat", ModelFromChat: true,
	}
	if got != want {
		t.Fatalf("chat model fallback = %+v, want %+v", got, want)
	}

	got = (Deployment{}).RecognizerState(GlobalSettings{ImageRecognitionModel: "vis", ChatModel: "chat"})
	if got.Model != "vis" || got.ModelFromChat || got.Endpoint != "main connector" {
		t.Fatalf("own model = %+v", got)
	}

	if got = (Deployment{}).RecognizerState(GlobalSettings{}); got.Model != "" || !got.OpenAICompat {
		t.Fatalf("no model = %+v", got)
	}

	unavailable := Deployment{Unavailable: map[string]map[string]string{"image_recognizer": {RecognizerMiniMaxVLM: "no API key"}}}
	got = unavailable.RecognizerState(GlobalSettings{Runtime: &RuntimeSettings{ImageRecognizer: RecognizerMiniMaxVLM}})
	if !got.Unavailable || got.UnavailableReason != "no API key" || got.Label != "MiniMax VLM" || got.OpenAICompat {
		t.Fatalf("unavailable = %+v", got)
	}
}

func TestDeploymentImageGenerationShortfall(t *testing.T) {
	t.Parallel()

	short := GlobalSettings{Runtime: &RuntimeSettings{}}
	*short.Runtime = DefaultRuntimeSettings()
	short.Runtime.ProcessingTimeout = short.Runtime.ImageGenerationTimeout

	got, isShort := (Deployment{}).ImageGenerationShortfall(short)
	if !isShort || got.ProcessingTimeout != short.Runtime.ProcessingTimeout || got.Recommended <= got.ProcessingTimeout {
		t.Fatalf("shortfall = %+v, %v", got, isShort)
	}

	if _, isShort = (Deployment{HideImageGeneration: true}).ImageGenerationShortfall(short); isShort {
		t.Fatal("hidden generation must not report a shortfall")
	}

	long := GlobalSettings{Runtime: &RuntimeSettings{}}
	*long.Runtime = DefaultRuntimeSettings()
	long.Runtime.ProcessingTimeout = 15 * time.Minute

	if _, isShort = (Deployment{}).ImageGenerationShortfall(long); isShort {
		t.Fatal("a long processing timeout must not report a shortfall")
	}
}

func TestGlobalWarnings(t *testing.T) {
	t.Parallel()

	healthy := GlobalSettings{ChatModel: "chat"}
	if got := GlobalWarnings(healthy, Deployment{}); len(got) != 0 {
		t.Fatalf("healthy settings warn about %v", got)
	}

	// All three together, in the order the Telegram dashboard and hub show them.
	all := GlobalSettings{
		DefaultInteractionProfile: ProfileTalkLow,
		Runtime:                   &RuntimeSettings{LogLevel: LogLevelDebug},
	}
	want := []string{
		"No chat model is selected: the bot cannot reply.",
		"Debug logging is on: logs carry more detail than usual.",
		"No decision model: decision features stay off in this scope.",
	}
	if got := GlobalWarnings(all, Deployment{}); !slices.Equal(got, want) {
		t.Fatalf("warnings = %q, want %q", got, want)
	}
	if got := GlobalWarningFlagsFor(all); got != (GlobalWarningFlags{NoChatModel: true, DebugLogging: true, NoDecisionModel: true}) {
		t.Fatalf("flags = %+v", got)
	}

	// Each one alone.
	noModel := GlobalWarnings(GlobalSettings{}, Deployment{})
	if !slices.Equal(noModel, want[:1]) {
		t.Fatalf("missing chat model: %q", noModel)
	}
	debug := GlobalSettings{ChatModel: "chat", Runtime: &RuntimeSettings{LogLevel: LogLevelDebug}}
	if got := GlobalWarnings(debug, Deployment{}); !slices.Equal(got, want[1:2]) {
		t.Fatalf("debug logging: %q", got)
	}
	interactive := GlobalSettings{ChatModel: "chat", DefaultInteractionProfile: ProfileTalkLow}
	if got := GlobalWarnings(interactive, Deployment{}); !slices.Equal(got, want[2:]) {
		t.Fatalf("interactive profile without a decision model: %q", got)
	}
	interactive.SystemOneModel = "d1"
	if got := GlobalWarnings(interactive, Deployment{}); len(got) != 0 {
		t.Fatalf("a decision model clears the warning, got %q", got)
	}
}

func TestMissingDecisionModel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		profile, model string
		want           bool
	}{
		{"", "", false}, // empty means non-interactive
		{string(ProfileNonInteractive), "", false},
		{string(ProfileReactionsLow), "", true},
		{string(ProfileTalkHigh), "d1", false},
	}
	for _, tc := range tests {
		if got := MissingDecisionModel(tc.profile, tc.model); got != tc.want {
			t.Errorf("MissingDecisionModel(%q, %q) = %v, want %v", tc.profile, tc.model, got, tc.want)
		}
	}
}
