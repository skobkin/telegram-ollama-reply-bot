package adminui

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// Image generation is a tool permission, so it lives in the Tools section next
// to web search; the generation model lives with the models.
func TestImageGenerationPermissionInTools(t *testing.T) {
	c, store := newTestController(t)
	store.global.ImageGenerationEnabled = true
	session := mustOpen(t, c)
	chat := strconv.FormatInt(testGroupID, 10)

	openChatHub(t, c, session)
	tools := openToolsSection(t, c, session, "ti")
	if !strings.Contains(screenButtons(tools), "Image generation: On · global ›") || !strings.Contains(tools.Text, "billed per image") {
		t.Fatalf("tools section: %q\n%s", tools.Text, screenButtons(tools))
	}

	tap(t, c, session, VerbField, "ig")
	tap(t, c, session, VerbValue, "ig", "off")
	tools = requireSection(t, tap(t, c, session, VerbBack), "ti")
	if !strings.Contains(screenButtons(tools), "Image generation: Off · override ›") {
		t.Fatalf("override must show its source:\n%s", screenButtons(tools))
	}
	tap(t, c, session, VerbField, "ig")
	tap(t, c, session, VerbValue, "ig", "inh")

	store.assertCalls(t,
		"SetChatField:"+chat+":image_generation_enabled=false",
		"ClearChatField:"+chat+":image_generation_enabled",
	)
}

// Without a generation backend in the environment, neither the permission nor
// the model is offered anywhere. Stored values are untouched.
func TestImageGenerationSettingsHiddenWithoutBackend(t *testing.T) {
	c, store := newTestController(t, WithHiddenImageGeneration())
	store.global.ImageGenerationEnabled = true
	store.global.ImageGenerationModel = "MiniMax-H3-Image"
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	for _, path := range [][]string{{"md"}, {"tl", "ti"}} {
		var screen *Screen
		for _, code := range path {
			screen = tap(t, c, session, VerbSection, code).Render.Built
		}
		if strings.Contains(screen.Text+screenButtons(screen), "Image generation") {
			t.Fatalf("section %v must hide image generation: %q\n%s", path, screen.Text, screenButtons(screen))
		}
		for range path {
			tap(t, c, session, VerbBack)
		}
	}

	if !store.global.ImageGenerationEnabled || store.global.ImageGenerationModel != "MiniMax-H3-Image" {
		t.Fatal("hiding is render-time only: stored values must stay untouched")
	}
}

// The Images section warns when the processing timeout cannot fit a full
// generation, and says nothing when it can or when generation is absent.
func TestImagesSectionWarnsAboutAShortProcessingTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		processing time.Duration
		hidden     bool
		want       bool
	}{
		"too short":   {processing: 30 * time.Second, want: true},
		"long enough": {processing: 2 * time.Minute, want: false},
		"no backend":  {processing: 30 * time.Second, hidden: true, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			var opts []ControllerOption
			if tc.hidden {
				opts = append(opts, WithHiddenImageGeneration())
			}
			c, store := newTestController(t, opts...)
			runtime := adminconfig.DefaultRuntimeSettings()
			runtime.ProcessingTimeout = tc.processing
			store.global.Runtime = &runtime
			session := mustOpen(t, c)

			tap(t, c, session, VerbGlobalSet)
			screen := openToolsSection(t, c, session, "ti")
			got := strings.Contains(screen.Text, "⚠️ Processing timeout 30s is shorter than 1m30s")
			if got != tc.want {
				t.Fatalf("warning shown = %v, want %v: %q", got, tc.want, screen.Text)
			}
		})
	}
}

// The generation model is a global, manually entered string with no
// environment route: an unset value reads "none", the editor never offers a
// backend model picker, and a stored value can be cleared.
func TestImageGenerationModelEditor(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	models := tap(t, c, session, VerbSection, "md").Render.Built
	if !strings.Contains(screenButtons(models), "Image generation model: none ›") {
		t.Fatalf("an unset model must render as none:\n%s", screenButtons(models))
	}

	editor := tap(t, c, session, VerbField, "gm")
	if editor.Render == nil || editor.Render.Screen.Kind != ScreenFieldEditor {
		t.Fatalf("field tap must open the editor: %+v", editor.Render)
	}
	buttons := screenButtons(editor.Render.Built)
	if strings.Contains(buttons, "Backend models") {
		t.Fatalf("the generation model has no backend discovery list: %q", buttons)
	}
	if !strings.Contains(buttons, "Enter model ID") {
		t.Fatalf("manual entry must be offered: %q", buttons)
	}
	if strings.Contains(buttons, "↺ Reset to default (none)") {
		t.Fatalf("an unset model has nothing to clear: %q", buttons)
	}

	store.global.ImageGenerationModel = "MiniMax-H3-Image"
	tap(t, c, session, VerbBack)
	editor = tap(t, c, session, VerbField, "gm")
	if !strings.Contains(editor.Render.Built.Text, "Effective: MiniMax-H3-Image") {
		t.Fatalf("the editor must show the stored model: %q", editor.Render.Built.Text)
	}
	if !strings.Contains(screenButtons(editor.Render.Built), "↺ Reset to default (none)") {
		t.Fatalf("a stored model must be clearable: %q", screenButtons(editor.Render.Built))
	}

	cleared := tap(t, c, session, VerbClearGlobal, "gm")
	if !strings.Contains(cleared.Render.Built.Text, "Image generation model cleared.") {
		t.Fatalf("the notice must not mention an environment route: %q", cleared.Render.Built.Text)
	}
	store.assertCalls(t, "SetGlobalField:image_generation_model=")
	if store.global.ImageGenerationModel != "" {
		t.Fatalf("expected the model to be cleared, got %q", store.global.ImageGenerationModel)
	}
}

func TestImageGenerationFieldCodesRoundTrip(t *testing.T) {
	for name, code := range map[string]string{
		"image_generation_enabled": "ig",
		"image_generation_model":   "gm",
	} {
		got, ok := FieldCode(name)
		if !ok || got != code {
			t.Fatalf("FieldCode(%q) = %q, %v; want %q", name, got, ok, code)
		}
		for _, global := range []bool{true, false} {
			if name == "image_generation_model" && !global {
				continue // global-only field
			}
			resolved, ok := FieldName(code, global)
			if !ok || resolved != name {
				t.Fatalf("FieldName(%q, global=%v) = %q, %v; want %q", code, global, resolved, ok, name)
			}
		}
	}
}
