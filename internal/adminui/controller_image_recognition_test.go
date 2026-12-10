package adminui

import (
	"slices"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// The Images section names the recognizer that serves recognition, where it
// connects and with which model, and says so plainly when the selected one is
// unavailable and recognition is therefore off.
func TestImagesSectionShowsTheRecognizer(t *testing.T) {
	const reason = "no API key, set LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY"
	for name, tc := range map[string]struct {
		recognizer string
		model      string
		chatModel  string
		opts       []ControllerOption
		want       string
	}{
		"main connector": {
			recognizer: adminconfig.RecognizerOpenAICompat, model: "vision-model",
			want: "🔎 Image recognition: OpenAI-compatible · main connector · model vision-model",
		},
		"dedicated endpoint": {
			recognizer: adminconfig.RecognizerOpenAICompat, model: "vision-model",
			opts: []ControllerOption{WithImageRecognitionEndpoint("dedicated endpoint")},
			want: "🔎 Image recognition: OpenAI-compatible · dedicated endpoint · model vision-model",
		},
		"no model": {
			recognizer: adminconfig.RecognizerOpenAICompat,
			want:       "🔎 Image recognition: OpenAI-compatible · main connector · ⚠️ no model selected",
		},
		"chat model": {
			recognizer: adminconfig.RecognizerOpenAICompat, chatModel: "chat-model",
			want: "🔎 Image recognition: OpenAI-compatible · main connector · model chat-model (the chat model)",
		},
		"minimax": {
			recognizer: adminconfig.RecognizerMiniMaxVLM,
			want:       "🔎 Image recognition: MiniMax VLM",
		},
		"minimax without a key": {
			recognizer: adminconfig.RecognizerMiniMaxVLM,
			opts:       []ControllerOption{WithUnavailableOption("image_recognizer", adminconfig.RecognizerMiniMaxVLM, reason)},
			want:       "⚠️ MiniMax VLM is selected, but " + reason + ": image recognition is off.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, store := newTestController(t, tc.opts...)
			runtime := adminconfig.DefaultRuntimeSettings()
			runtime.ImageRecognizer = tc.recognizer
			store.global.Runtime = &runtime
			store.global.ImageRecognitionModel = tc.model
			store.global.ChatModel = tc.chatModel
			session := mustOpen(t, c)

			tap(t, c, session, VerbGlobalSet)
			screen := openToolsSection(t, c, session, "ti")
			if !strings.Contains(screen.Text, tc.want) {
				t.Fatalf("want %q in:\n%s", tc.want, screen.Text)
			}
		})
	}
}

// MiniMax takes no model: the image model setting is hidden while it is the
// stored recognizer, and shown again once the OpenAI-compatible one is.
func TestImageModelFollowsTheStoredRecognizer(t *testing.T) {
	c, store := newTestController(t)
	runtime := adminconfig.DefaultRuntimeSettings()
	runtime.ImageRecognizer = adminconfig.RecognizerMiniMaxVLM
	store.global.Runtime = &runtime
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	if slices.Contains(sectionFields(t, c, session, true), "image_recognition_model") {
		t.Fatal("the image model must be hidden while MiniMax is selected")
	}

	runtime.ImageRecognizer = adminconfig.RecognizerOpenAICompat
	tap(t, c, session, VerbHome)
	tap(t, c, session, VerbGlobalSet)
	if !slices.Contains(sectionFields(t, c, session, true), "image_recognition_model") {
		t.Fatal("the image model must be shown while the OpenAI-compatible recognizer is selected")
	}
}
