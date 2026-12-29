package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// panel is the part of the page holding one comparison, "" when it is absent.
func panel(body, key string) string {
	_, rest, ok := strings.Cut(body, `class="diff-panel diff-panel-`+key+`"`)
	if !ok {
		return ""
	}

	rest, _, _ = strings.Cut(rest, `class="diff-panel `)
	rest, _, _ = strings.Cut(rest, `</section>`)

	return rest
}

func (p *promptHarness) preview(path, body, before string, extra ...string) *httpRecorder {
	p.t.Helper()

	form := url.Values{"body": {body}, "before": {before}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}

	return p.postForm(path+"/preview", form)
}

func (p *promptHarness) mustSetPrompt(feature adminconfig.PromptFeature, chatID int64, body string) {
	p.t.Helper()

	if err := p.svc.SetPrompt(context.Background(), feature, chatID, body, testAdminID); err != nil {
		p.t.Fatal(err)
	}
}

func (p *promptHarness) mustSetInstructions(body string) {
	p.t.Helper()

	if err := p.svc.SetGlobalSetting(context.Background(), "decision_instructions", body, testAdminID); err != nil {
		p.t.Fatal(err)
	}
}

func (p *promptHarness) resetWrites() {
	p.spy.mu.Lock()
	defer p.spy.mu.Unlock()

	p.spy.calls = nil
}

func TestPromptEditorComparesWithBaseAndSaved(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Global line.")

	body := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "Against built-in", "Against saved", `name="diff_tab" value="base" id="diff-tab-base" form="prompt-form" checked`,
		`name="diff_tab" value="saved" id="diff-tab-saved" form="prompt-form">`, `id="prompt-form"`)
	mustContain(t, panel(body, "base"), "+ Global line.", "- Be brief.")
	mustContain(t, panel(body, "saved"), "same as the saved text")

	p.mustSetPrompt(adminconfig.PromptFeatureChat, testChatID, "Chat line.")
	body = p.getPage(chatPath(testChatID, "/chat")).Body.String()
	mustContain(t, body, "Against global text", "Against saved")
	mustContain(t, panel(body, "base"), "- Global line.", "+ Chat line.")
}

func TestPromptEditorComparisonsForInstructions(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetInstructions("Global rule.")

	body := p.getPage("/global/prompts/decision_instructions").Body.String()
	mustContain(t, body, "Against no instructions", "Against saved")

	path := chatPath(testChatID, "/decision_instructions")
	body = p.getPage(path).Body.String()
	mustNotContain(t, body, "Against saved", `name="diff_tab"`)

	if rec := p.save(path, "Chat rule.", p.beforeOf(path)); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", rec.Code)
	}

	mustContain(t, p.getPage(path).Body.String(), "Against global instructions", "Against saved")
}

func TestPromptEditorChatTemplateWithoutAGlobalOne(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetPrompt(adminconfig.PromptFeatureChat, testChatID, "Chat line.")

	body := p.getPage(chatPath(testChatID, "/chat")).Body.String()
	mustContain(t, body, "Against built-in", "Against saved")
	mustContain(t, panel(body, "base"), "- Be brief.", "+ Chat line.")
}

func TestPromptEditorNamesTheComparisonRadios(t *testing.T) {
	p := newPromptHarness(t)
	const legend = `<legend class="visually-hidden">Compare the text with</legend>`

	mustNotContain(t, p.getPage("/global/prompts/chat").Body.String(), legend)

	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Global.")
	mustContain(t, p.getPage("/global/prompts/chat").Body.String(), `<fieldset class="diff-tabs">`, legend)
}

// With nothing stored in the scope the saved text is the base: one comparison.
func TestPromptEditorShowsOneComparisonWhenNothingIsStored(t *testing.T) {
	p := newPromptHarness(t)

	body := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "same as the built-in")
	mustNotContain(t, body, "Against saved", `name="diff_tab"`, "diff-panel-saved")

	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Global.")

	body = p.getPage(chatPath(testChatID, "/chat")).Body.String()
	mustNotContain(t, body, "Against saved", `name="diff_tab"`, "diff-panel-saved")

	// A preview of an edit still compares with the only base.
	body = p.preview(chatPath(testChatID, "/chat"), "Draft.", sha("Global.")).Body.String()
	mustContain(t, panel(body, "base"), "- Global.", "+ Draft.")
}

func TestPromptEditorHasAPreviewButton(t *testing.T) {
	p := newPromptHarness(t)

	body := p.getPage("/global/prompts/chat").Body.String()
	preview := strings.Index(body, `formaction="/global/prompts/chat/preview" formnovalidate`)
	save := strings.Index(body, ">Save</button>")

	// Preview comes first: Enter on a comparison's radio submits the form with
	// its first button, which must not be the one that writes.
	if preview < 0 || save < 0 || preview > save {
		t.Errorf("preview button at %d, save at %d:\n%s", preview, save, body)
	}
}

func TestPromptPreviewComparesTheDraftAndWritesNothing(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Saved line.")
	p.resetWrites()

	rec := p.preview("/global/prompts/chat", "Zebra draft.", sha("Saved line."))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	mustContain(t, body, ">\nZebra draft.</textarea>", `name="before" value="`+sha("Saved line.")+`"`)
	mustContain(t, panel(body, "base"), "+ Zebra draft.", "- Be brief.")
	mustContain(t, panel(body, "saved"), "+ Zebra draft.", "- Saved line.")
	mustNotContain(t, body, "changed since", "flash-error")

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}

}

// Validation errors can quote the template, so an invalid text is checked too.
func TestPromptPreviewLogsAndAuditsNothing(t *testing.T) {
	p := newPromptHarness(t)
	spy := &auditSpy{}
	p.svc.SetAuditRecorder(spy)

	for _, text := range []string{"Zebra draft.", "Zebra {{.Zebra", "{{.Name | Zebra}}"} {
		if rec := p.preview("/global/prompts/chat", text, sha(builtinChatBody)); rec.Code != http.StatusOK {
			t.Fatalf("preview = %d", rec.Code)
		}
	}

	if out := p.logs.String(); strings.Contains(out, "Zebra") || strings.Contains(out, "web prompt") {
		t.Errorf("a preview must log nothing:\n%s", out)
	}

	if events, _ := spy.recorded(); len(events) != 0 {
		t.Errorf("audit events = %+v, want none", events)
	}
}

// The posted hash stays, so a save after a preview is still refused when the
// text changed since the editor was opened.
func TestPromptPreviewKeepsThePostedHashAndWarns(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")
	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Another admin text.")
	p.resetWrites()

	rec := p.preview("/global/prompts/chat", "My text.", before)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, body, "changed since", `name="before" value="`+before+`"`, "My text.</textarea>",
		`<a href="/global/prompts/chat">Open the editor again</a>`)
	// The page answers a POST: reloading it would send the old hash again.
	mustNotContain(t, body, "reload")
	mustContain(t, panel(body, "saved"), "- Another admin text.", "+ My text.")

	if rec = p.save("/global/prompts/chat", "My text.", before); rec.Code != http.StatusConflict {
		t.Errorf("save after preview = %d, want 409", rec.Code)
	}

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}
}

func TestPromptPreviewOfAnInvalidTextShowsTheError(t *testing.T) {
	p := newPromptHarness(t)

	for text, want := range map[string]string{
		"Broken {{.Name": "parse template chat",
		"":               "must not be empty",
		strings.Repeat("a", adminconfig.PromptBodyLimit+1): "the limit is",
	} {
		rec := p.preview("/global/prompts/chat", text, sha(builtinChatBody))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: preview = %d, want 200", want, rec.Code)
		}

		body := rec.Body.String()
		mustContain(t, body, "flash-error", want)
		mustContain(t, panel(body, "base"), "- Be brief.")
	}
}

func TestPromptPreviewKeepsTheSelectedComparison(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Saved.")

	body := p.preview("/global/prompts/chat", "Draft.", sha("Saved."), "diff_tab", "saved").Body.String()
	mustContain(t, body, `id="diff-tab-saved" form="prompt-form" checked`)
	mustContain(t, body, `id="diff-tab-base" form="prompt-form">`)

	body = p.preview("/global/prompts/chat", "Draft.", sha("Saved."), "diff_tab", "nope").Body.String()
	mustContain(t, body, `id="diff-tab-base" form="prompt-form" checked`)

	// A save that fails validation keeps it too.
	rec := p.postForm("/global/prompts/chat", url.Values{"body": {"{{"}, "before": {sha("Saved.")}, "diff_tab": {"saved"}})
	mustContain(t, rec.Body.String(), `id="diff-tab-saved" form="prompt-form" checked`)
}

func TestRefusedSaveComparesTheSubmittedText(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "Saved.")

	rec := p.save("/global/prompts/chat", "Broken {{.Name", sha("Saved."))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, panel(body, "base"), "+ Broken {{.Name")
	mustContain(t, panel(body, "saved"), "- Saved.", "+ Broken {{.Name")
}

func TestPromptPreviewIgnoresLineEndingsAndTrimsInstructions(t *testing.T) {
	p := newPromptHarness(t)
	p.mustSetPrompt(adminconfig.PromptFeatureChat, 0, "One.\nTwo.")

	body := p.preview("/global/prompts/chat", "One.\r\nTwo.", sha("One.\nTwo.")).Body.String()
	mustContain(t, panel(body, "saved"), "same as the saved text")

	body = p.preview("/global/prompts/chat", strings.ReplaceAll(builtinChatBody, "\n", "\r\n"), sha("One.\nTwo.")).Body.String()
	mustContain(t, panel(body, "base"), "same as the built-in")

	p.mustSetInstructions("Rule.")

	body = p.preview("/global/prompts/decision_instructions", "  Rule.\r\n\r\n", sha("Rule.")).Body.String()
	mustContain(t, panel(body, "saved"), "same as the saved text")
	// The editor keeps what was typed.
	mustContain(t, body, "  Rule.\n\n</textarea>")
}

// Each comparison has its own line limit.
func TestPromptPreviewLineLimitPerComparison(t *testing.T) {
	p := newPromptHarness(t)
	big := strings.Repeat("x\n", maxDiffLines+5)
	p.mustSetPrompt(adminconfig.PromptFeatureSummarize, 0, big)

	body := p.preview("/global/prompts/summarize", "Short.", sha(big)).Body.String()
	mustContain(t, panel(body, "base"), "+ Short.")
	mustContain(t, panel(body, "saved"), "too large to diff")
}

func TestPromptPreviewNeedsSessionCSRFAndSameOrigin(t *testing.T) {
	p := newPromptHarness(t)
	form := url.Values{"body": {"x"}, "before": {sha(builtinChatBody)}}

	if rec := p.post("/global/prompts/chat/preview", form, withCookies(p.session)); rec.Code != http.StatusForbidden {
		t.Errorf("without csrf = %d, want 403", rec.Code)
	}

	form.Set("csrf", p.csrf)

	if rec := p.post("/global/prompts/chat/preview", form, withCookies(p.session), withHeader("Origin", "https://evil.example.test")); rec.Code != http.StatusForbidden {
		t.Errorf("foreign origin = %d, want 403", rec.Code)
	}

	if rec := p.post("/global/prompts/chat/preview", form); rec.Code != http.StatusSeeOther {
		t.Errorf("signed out = %d, want redirect", rec.Code)
	}

	for _, path := range []string{"/global/prompts/nope", "/chats/0/prompts/chat"} {
		if rec := p.preview(path, "x", sha("")); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s/preview = %d, want 404", path, rec.Code)
		}
	}
}
