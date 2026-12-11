package adminui

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// Help texts make section screens long; every one must stay within one
// Telegram message.
func TestSectionScreensFitOneMessage(t *testing.T) {
	c, store := newTestController(t)
	store.global.ShowReplyPreviews = true
	session := mustOpen(t, c)
	tap(t, c, session, VerbGlobalSet)

	for _, path := range sectionPaths {
		var screen *Screen
		for _, code := range path {
			screen = tap(t, c, session, VerbSection, code).Render.Built
		}
		if n := utf8.RuneCountInString(screen.Text); n > 4096 {
			t.Errorf("section %v is %d characters", path, n)
		}
		for range path {
			tap(t, c, session, VerbBack)
		}
	}
}

// openGlobalField walks hub → sections → field editor of the global scope.
func openGlobalField(t *testing.T, c *Controller, session *Session, code string, sections ...string) *Screen {
	t.Helper()

	tap(t, c, session, VerbGlobalSet)
	for _, section := range sections {
		tap(t, c, session, VerbSection, section)
	}

	return tap(t, c, session, VerbField, code).Render.Built
}

func lastWrite(store *recordingStore) string {
	calls := store.writeCalls()
	if len(calls) == 0 {
		return ""
	}

	return calls[len(calls)-1]
}

func TestHubLinksTheNewSections(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	global := screenButtons(tap(t, c, session, VerbGlobalSet).Render.Built)
	for _, label := range []string{"💬 Replies & history ›", "📰 Link summaries ›", "🛠 Tools ›", "⚙ System ›"} {
		if !strings.Contains(global, label) {
			t.Errorf("global hub lacks %q:\n%s", label, global)
		}
	}

	tap(t, c, session, VerbHome)
	chat := screenButtons(openChatHub(t, c, session))
	if strings.Contains(chat, "System") {
		t.Errorf("the System section is global-only:\n%s", chat)
	}
	if outcome := tap(t, c, session, VerbSection, "sy"); outcome.Answer != AnswerUnknown {
		t.Errorf("opening System in a chat must be refused, got %+v", outcome)
	}
}

func TestToolsIsASubHub(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	tools := screenButtons(tap(t, c, session, VerbSection, "tl").Render.Built)
	for _, label := range []string{"⚙ General ›", "🔍 Web ›", "🖼 Images ›"} {
		if !strings.Contains(tools, label) {
			t.Errorf("tools lacks %q:\n%s", label, tools)
		}
	}
	web := tap(t, c, session, VerbSection, "tw").Render.Built
	if !strings.Contains(screenButtons(web), "Fetch timeout: 10s ›") {
		t.Errorf("web section:\n%s", screenButtons(web))
	}
	if back := tap(t, c, session, VerbBack).Render.Built; !strings.Contains(screenButtons(back), "🔍 Web ›") {
		t.Errorf("back from a child returns to the sub-hub:\n%s", screenButtons(back))
	}

	// A child section opens only from its parent.
	tap(t, c, session, VerbHome)
	tap(t, c, session, VerbGlobalSet)
	if outcome := tap(t, c, session, VerbSection, "tw"); outcome.Answer != AnswerUnknown {
		t.Errorf("a child section must not open from the hub, got %+v", outcome)
	}
}

func TestSectionsExplainTheirSettings(t *testing.T) {
	c, _ := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	replies := tap(t, c, session, VerbSection, "rs").Render.Built
	spec, _ := adminconfig.RuntimeFieldSpec("processing_timeout")
	for _, want := range []string{spec.Help, "Range 10s–15m · default 30s"} {
		if !strings.Contains(replies.Text, want) {
			t.Errorf("section text lacks %q:\n%s", want, replies.Text)
		}
	}
}

func TestDurationEditorOffersPresetsAndInput(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)

	editor := openGlobalField(t, c, session, "pt", "rs")
	if !strings.Contains(editor.Text, "Range 10s–15m · default 30s") {
		t.Fatalf("editor text: %q", editor.Text)
	}
	if !strings.Contains(screenButtons(editor), "● 30s") || !strings.Contains(screenButtons(editor), "○ 1m") {
		t.Fatalf("editor buttons:\n%s", screenButtons(editor))
	}

	tap(t, c, session, VerbValue, "pt", "1m")
	if got := lastWrite(store); got != "SetGlobalField:processing_timeout=1m" {
		t.Fatalf("preset write: %q", got)
	}

	outcome := tap(t, c, session, VerbString, "pt")
	if outcome.Input == nil || !strings.Contains(outcome.Input.Text, "Range 10s–15m") || !strings.Contains(outcome.Input.Text, "2m30s") {
		t.Fatalf("input prompt: %+v", outcome.Input)
	}
	replyText(t, c, 91, "150s")
	if got := lastWrite(store); got != "SetGlobalField:processing_timeout=2m30s" {
		t.Fatalf("typed write: %q", got)
	}
}

func TestDurationEditorRejectsValuesOutOfRange(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openGlobalField(t, c, session, "pt", "rs")

	before := len(store.writeCalls())
	tap(t, c, session, VerbValue, "pt", "1s")
	tap(t, c, session, VerbValue, "pt", "soon")
	if len(store.writeCalls()) != before {
		t.Fatalf("invalid presets must not be stored: %q", store.writeCalls()[before:])
	}
}

func TestByteSizeInputAcceptsUnits(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openGlobalField(t, c, session, "fb", "tl", "tw")

	tap(t, c, session, VerbString, "fb")
	replyText(t, c, 92, "4MiB")
	if got := lastWrite(store); got != "SetGlobalField:fetch_max_body_bytes=4194304" {
		t.Fatalf("byte size write: %q", got)
	}
}

func TestListEditorTogglesAndReorders(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)

	editor := openGlobalField(t, c, session, "ce", "tl", "tw")
	if !strings.Contains(screenButtons(editor), "✅ Readability") {
		t.Fatalf("list editor:\n%s", screenButtons(editor))
	}

	tap(t, c, session, VerbListUp, "ce", "trafilatura")
	if got := lastWrite(store); got != "SetGlobalField:content_extractors=trafilatura,readability,domdistiller" {
		t.Fatalf("move up: %q", got)
	}
	tap(t, c, session, VerbListDown, "ce", "trafilatura")
	if got := lastWrite(store); got != "SetGlobalField:content_extractors=readability,trafilatura,domdistiller" {
		t.Fatalf("move down: %q", got)
	}
	tap(t, c, session, VerbListToggle, "ce", "readability")
	tap(t, c, session, VerbListToggle, "ce", "domdistiller")
	if got := lastWrite(store); got != "SetGlobalField:content_extractors=trafilatura" {
		t.Fatalf("toggle off: %q", got)
	}

	before := len(store.writeCalls())
	screen := tap(t, c, session, VerbListToggle, "ce", "trafilatura").Render.Built
	if len(store.writeCalls()) != before || !strings.Contains(screen.Text, "at least 1") {
		t.Fatalf("the last entry must stay: writes %q, text %q", store.writeCalls()[before:], screen.Text)
	}

	tap(t, c, session, VerbListToggle, "ce", "readability")
	if got := lastWrite(store); got != "SetGlobalField:content_extractors=trafilatura,readability" {
		t.Fatalf("toggle on appends: %q", got)
	}
}

func TestUnavailableOptionsAreShownAndRefused(t *testing.T) {
	const reason = "no API key, set LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY"
	c, store := newTestController(t,
		WithUnavailableOption("image_recognizer", adminconfig.RecognizerMiniMaxVLM, reason),
		WithUnavailableOption("search_providers", adminconfig.SearchProviderKagi, "no API key"),
	)
	session := mustOpen(t, c)

	editor := openGlobalField(t, c, session, "rz", "tl", "ti")
	if !strings.Contains(screenButtons(editor), "🚫 MiniMax VLM") || !strings.Contains(editor.Text, reason) {
		t.Fatalf("recognizer editor:\n%s\n%s", editor.Text, screenButtons(editor))
	}
	before := len(store.writeCalls())
	screen := tap(t, c, session, VerbValue, "rz", adminconfig.RecognizerMiniMaxVLM).Render.Built
	if len(store.writeCalls()) != before || !strings.Contains(screen.Text, reason) {
		t.Fatalf("unavailable enum value must be refused: writes %q text %q", store.writeCalls()[before:], screen.Text)
	}

	tap(t, c, session, VerbHome)
	editor = openGlobalField(t, c, session, "sp", "tl", "tw")
	if !strings.Contains(screenButtons(editor), "🚫 Kagi") {
		t.Fatalf("providers editor:\n%s", screenButtons(editor))
	}
	tap(t, c, session, VerbListToggle, "sp", adminconfig.SearchProviderKagi)
	if len(store.writeCalls()) != before {
		t.Fatalf("unavailable list entry must be refused: %q", store.writeCalls()[before:])
	}
	tap(t, c, session, VerbListToggle, "sp", adminconfig.SearchProviderTavily)
	if got := lastWrite(store); got != "SetGlobalField:search_providers=tavily" {
		t.Fatalf("available provider: %q", got)
	}
}

func TestRuntimeFieldsResetToDefault(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	editor := openGlobalField(t, c, session, "fu", "tl", "tw")
	if strings.Contains(screenButtons(editor), "Reset to default") {
		t.Fatalf("a default value offers no reset:\n%s", screenButtons(editor))
	}

	tap(t, c, session, VerbString, "fu")
	replyText(t, c, 93, "TestAgent/1.0")
	tap(t, c, session, VerbBack)
	editor = tap(t, c, session, VerbField, "fu").Render.Built
	if !strings.Contains(screenButtons(editor), "↺ Reset to default") {
		t.Fatalf("a changed value offers a reset:\n%s", screenButtons(editor))
	}
	tap(t, c, session, VerbClearGlobal, "fu")
	if got := lastWrite(store); got != "SetGlobalField:fetch_user_agent="+adminconfig.DefaultFetchUserAgent {
		t.Fatalf("reset write: %q", got)
	}
}

func TestChatImageRecognitionOverride(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)
	openChatHub(t, c, session)
	tap(t, c, session, VerbSection, "tl")
	images := tap(t, c, session, VerbSection, "ti").Render.Built
	if !strings.Contains(screenButtons(images), "Image recognition: On · global ›") {
		t.Fatalf("chat images section:\n%s", screenButtons(images))
	}
	tap(t, c, session, VerbField, "ir")
	tap(t, c, session, VerbValue, "ir", "off")
	if got := lastWrite(store); !strings.HasSuffix(got, ":image_recognition_enabled=false") {
		t.Fatalf("chat override write: %q", got)
	}
}

func TestRuntimeCallbacksFitTelegramLimit(t *testing.T) {
	for _, spec := range adminconfig.RuntimeFieldSpecs() {
		code, ok := FieldCode(spec.Name)
		if !ok {
			t.Fatalf("%s has no code", spec.Name)
		}
		values := slices.Clone(spec.Presets)
		for _, option := range spec.Enum {
			values = append(values, option.Value)
		}
		for _, value := range values {
			for _, verb := range []string{VerbValue, VerbListToggle, VerbListUp, VerbListDown} {
				if data := EncodeAction(verb, 4294967295, code, value); len(data) > MaxCallbackBytes {
					t.Fatalf("%s is %d bytes", data, len(data))
				}
			}
		}
	}
}

func TestDescribeImagesBeforeDecidingToggles(t *testing.T) {
	c, store := newTestController(t)
	session := mustOpen(t, c)

	tap(t, c, session, VerbGlobalSet)
	if !slices.Contains(sectionFields(t, c, session, true), "describe_images_before_deciding") {
		t.Fatal("the global Interactivity section must offer the switch")
	}
	tap(t, c, session, VerbField, "dd")
	tap(t, c, session, VerbValue, "dd", "on")
	if got := lastWrite(store); !strings.HasSuffix(got, ":describe_images_before_deciding=true") {
		t.Fatalf("global write: %q", got)
	}

	tap(t, c, session, VerbHome)
	openChatHub(t, c, session)
	tap(t, c, session, VerbSection, "ia")
	tap(t, c, session, VerbField, "dd")
	tap(t, c, session, VerbValue, "dd", "off")
	if got := lastWrite(store); !strings.HasSuffix(got, ":describe_images_before_deciding=false") {
		t.Fatalf("chat override write: %q", got)
	}
}
