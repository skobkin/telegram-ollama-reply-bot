package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/persistence/sqlite"
)

const (
	builtinChatBody      = "You are {{.Name}}.\nBe brief.\nBe kind."
	builtinSummarizeBody = "Summarize.\nKeep it short."
	builtinImageBody     = "Describe the picture."
	testChatID           = int64(-1001234567890)
)

// spyStore records which admin wrote what, on top of a real store.
type spyStore struct {
	adminconfig.Store

	mu    sync.Mutex
	calls []string

	// reads counts the store reads by name; hooks[name][n] runs, once, as the
	// n-th read starts (so a test can change the store between a page's read
	// and the service's re-check).
	reads map[string]int
	hooks map[string]map[int]func()
}

// onRead runs fn as the n-th read called name starts, counted from now.
func (s *spyStore) onRead(name string, n int, fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reads = map[string]int{}
	s.hooks = map[string]map[int]func(){name: {n: fn}}
}

func (s *spyStore) readStarts(name string) {
	s.mu.Lock()
	s.reads[name]++
	fn := s.hooks[name][s.reads[name]]
	s.mu.Unlock()

	if fn != nil {
		fn()
	}
}

func (s *spyStore) GetPromptTemplate(ctx context.Context, f adminconfig.PromptFeature, chatID int64) (string, bool, error) {
	s.readStarts("prompt")

	return s.Store.GetPromptTemplate(ctx, f, chatID)
}

func (s *spyStore) GetGlobalSettings(ctx context.Context) (adminconfig.GlobalSettings, error) {
	s.readStarts("global")

	return s.Store.GetGlobalSettings(ctx)
}

func (s *spyStore) record(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.calls = append(s.calls, fmt.Sprintf(format, args...))
}

func (s *spyStore) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.calls...)
}

func (s *spyStore) SetPromptTemplate(ctx context.Context, f adminconfig.PromptFeature, chatID int64, body string, actor int64) error {
	s.record("set-prompt %s %d actor=%d", f, chatID, actor)

	return s.Store.SetPromptTemplate(ctx, f, chatID, body, actor)
}

func (s *spyStore) ClearPromptTemplate(ctx context.Context, f adminconfig.PromptFeature, chatID int64) error {
	s.record("clear-prompt %s %d", f, chatID)

	return s.Store.ClearPromptTemplate(ctx, f, chatID)
}

func (s *spyStore) SetGlobalField(ctx context.Context, field, value string, actor int64) error {
	s.record("set-global %s actor=%d", field, actor)

	return s.Store.SetGlobalField(ctx, field, value, actor)
}

func (s *spyStore) ApplySettingChanges(ctx context.Context, chatID int64, changes []adminconfig.StoredChange, actor int64) error {
	for _, c := range changes {
		s.record("apply %s %d actor=%d", c.Field, chatID, actor)
	}

	return s.Store.ApplySettingChanges(ctx, chatID, changes, actor)
}

func (s *spyStore) SetChatField(ctx context.Context, chatID int64, field, value string, actor int64) error {
	s.record("set-chat %s %d actor=%d", field, chatID, actor)

	return s.Store.SetChatField(ctx, chatID, field, value, actor)
}

func (s *spyStore) ClearChatField(ctx context.Context, chatID int64, field string, actor int64) error {
	s.record("clear-chat %s %d", field, chatID)

	return s.Store.ClearChatField(ctx, chatID, field, actor)
}

type promptHarness struct {
	*harness

	svc     *adminconfig.Service
	spy     *spyStore
	session *http.Cookie
	csrf    string
	logs    *bytes.Buffer
}

func newPromptHarness(t *testing.T) *promptHarness {
	t.Helper()

	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "bot.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() { _ = store.Close() })

	// A new database is seeded with the real global templates; these tests
	// start from "nothing stored" so that the built-in ones are in effect.
	for _, f := range []adminconfig.PromptFeature{adminconfig.PromptFeatureChat, adminconfig.PromptFeatureSummarize, adminconfig.PromptFeatureImageRecognition} {
		if err := store.ClearPromptTemplate(context.Background(), f, 0); err != nil {
			t.Fatalf("clear seeded prompt: %v", err)
		}
	}

	spy := &spyStore{Store: store, reads: map[string]int{}}
	svc := adminconfig.NewService(spy, adminconfig.BuiltinTemplates{
		adminconfig.PromptFeatureChat:             builtinChatBody,
		adminconfig.PromptFeatureSummarize:        builtinSummarizeBody,
		adminconfig.PromptFeatureImageRecognition: builtinImageBody,
	}, nil)

	auth := &fakeAuth{userID: testAdminID}
	clock := &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}

	logs := &bytes.Buffer{}

	srv, err := newServer(Deps{
		Admin:     svc,
		AdminIDs:  []int64{testAdminID},
		BuildInfo: BuildInfo{AppName: "test-bot", Version: "v1.2.3"},
		Now:       clock.now,
		Logger:    slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}, Options{PublicURL: testPublicURL, Auth: auth})
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}

	h := &harness{t: t, srv: srv, auth: auth, clock: clock}
	session := h.signIn()

	return &promptHarness{harness: h, svc: svc, spy: spy, session: session, csrf: h.csrfFor(session), logs: logs}
}

func (p *promptHarness) getPage(path string) *httpRecorder {
	p.t.Helper()

	return p.get(path, withCookies(p.session))
}

func (p *promptHarness) postForm(path string, form url.Values) *httpRecorder {
	p.t.Helper()

	form.Set("csrf", p.csrf)

	return p.post(path, form, withCookies(p.session))
}

func (p *promptHarness) save(path, body, before string) *httpRecorder {
	p.t.Helper()

	return p.postForm(path, url.Values{"body": {body}, "before": {before}})
}

var beforeInput = regexp.MustCompile(`name="before" value="([0-9a-f]{64})"`)

// beforeOf reads the stale-protection hash the editor was rendered with.
func (p *promptHarness) beforeOf(path string) string {
	p.t.Helper()

	rec := p.getPage(path)
	if rec.Code != http.StatusOK {
		p.t.Fatalf("GET %s = %d", path, rec.Code)
	}

	m := beforeInput.FindStringSubmatch(rec.Body.String())
	if m == nil {
		p.t.Fatalf("no before hash in %s: %s", path, rec.Body.String())
	}

	return m[1]
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:])
}

func (p *promptHarness) storedPrompt(feature adminconfig.PromptFeature, chatID int64) (string, bool) {
	p.t.Helper()

	body, ok, err := p.spy.GetPromptTemplate(context.Background(), feature, chatID)
	if err != nil {
		p.t.Fatalf("get prompt: %v", err)
	}

	return body, ok
}

func chatPath(id int64, rest string) string { return fmt.Sprintf("/chats/%d/prompts%s", id, rest) }

// mustContain wants each text in the page as the HTML has it or as a browser
// shows it (html/template writes the diff's "+" as "&#43;").
func mustContain(t *testing.T, body string, wants ...string) {
	t.Helper()

	shown := html.UnescapeString(body)

	for _, w := range wants {
		if !strings.Contains(body, w) && !strings.Contains(shown, w) {
			t.Errorf("page does not contain %q:\n%s", w, body)
		}
	}
}

func mustNotContain(t *testing.T, body string, nots ...string) {
	t.Helper()

	for _, n := range nots {
		if strings.Contains(body, n) {
			t.Errorf("page contains %q:\n%s", n, body)
		}
	}
}

func TestPromptsRequireSignIn(t *testing.T) {
	h := newHarness(t)

	for _, path := range []string{"/global/prompts", "/global/prompts/chat", chatPath(testChatID, ""), chatPath(testChatID, "/chat")} {
		rec := h.get(path)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
			t.Errorf("GET %s signed out = %d to %q, want redirect to sign-in", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestGlobalPromptsList(t *testing.T) {
	p := newPromptHarness(t)

	rec := p.getPage("/global/prompts")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, body,
		`href="/global/prompts/chat"`, `href="/global/prompts/summarize"`,
		`href="/global/prompts/image_recognition"`, `href="/global/prompts/decision_instructions"`,
		"Image recognition", "Decision instructions", "built-in", "none")
	mustNotContain(t, body, "chat override")

	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "Stored.", testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := p.svc.SetGlobalSetting(context.Background(), "decision_instructions", "Be quiet.", testAdminID); err != nil {
		t.Fatal(err)
	}

	body = p.getPage("/global/prompts").Body.String()
	if strings.Count(body, ">global<") != 2 {
		t.Errorf("want the chat prompt and the instructions to read global:\n%s", body)
	}
}

func TestChatPromptsListMarksOverrides(t *testing.T) {
	p := newPromptHarness(t)
	ctx := context.Background()

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureSummarize, testChatID, "Chat summary.", testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := p.svc.SetChatSetting(ctx, testChatID, "decision_instructions", "Chat rules.", testAdminID); err != nil {
		t.Fatal(err)
	}

	rec := p.getPage(chatPath(testChatID, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, body, fmt.Sprintf(`href="/chats/%d/prompts/summarize"`, testChatID), "chat override")

	if got := strings.Count(body, "chat override"); got != 2 {
		t.Errorf("chat override marks = %d, want 2 (summarize and instructions)", got)
	}
}

func TestPromptEditorShowsBodyHashAndEscapes(t *testing.T) {
	p := newPromptHarness(t)

	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "<b>x</b> & {{.Name}}", testAdminID); err != nil {
		t.Fatal(err)
	}

	rec := p.getPage("/global/prompts/chat")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, body, `<textarea`, `name="body"`, "&lt;b&gt;x&lt;/b&gt; &amp; {{.Name}}", `name="before" value="`+sha("<b>x</b> & {{.Name}}")+`"`,
		`name="csrf" value="`)
	mustNotContain(t, body, "<b>x</b>")
}

func TestPromptEditorKeepsLeadingNewline(t *testing.T) {
	p := newPromptHarness(t)

	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "\nlead", testAdminID); err != nil {
		t.Fatal(err)
	}

	// The browser drops one newline right after <textarea>; the page adds
	// one, so the stored text comes back unchanged.
	mustContain(t, p.getPage("/global/prompts/chat").Body.String(), "<textarea name=\"body\"", ">\n\nlead</textarea>")
}

func TestGlobalPromptDiffAgainstBuiltin(t *testing.T) {
	p := newPromptHarness(t)

	body := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "same as the built-in")
	mustNotContain(t, body, "diff-add", "diff-del")

	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "You are {{.Name}}.\nBe terse.\nBe kind.", testAdminID); err != nil {
		t.Fatal(err)
	}

	body = p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "built-in", `diff-del`, "- Be brief.", `diff-add`, "+ Be terse.", "  You are {{.Name}}.")
	mustNotContain(t, body, "same as the built-in")
}

func TestChatPromptDiffAgainstEffectiveGlobal(t *testing.T) {
	p := newPromptHarness(t)
	ctx := context.Background()

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "Global line.\nShared.", testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, testChatID, "Chat line.\nShared.", testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage(chatPath(testChatID, "/chat")).Body.String()
	mustContain(t, body, "global template", "- Global line.", "+ Chat line.", "  Shared.")

	// Without a global template the base is the built-in one.
	if err := p.svc.RestoreBuiltinGlobalPrompt(ctx, adminconfig.PromptFeatureChat, 7); err != nil {
		t.Fatal(err)
	}

	body = p.getPage(chatPath(testChatID, "/chat")).Body.String()
	mustContain(t, body, "built-in template", "- Be brief.", "- Be kind.")
}

func TestPromptDiffTooLarge(t *testing.T) {
	p := newPromptHarness(t)

	big := strings.Repeat("x\n", maxDiffLines+5)
	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, big, testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "too large to diff")
	mustNotContain(t, body, "diff-add")
}

func TestPromptDiffCollapsesLongUnchangedRuns(t *testing.T) {
	p := newPromptHarness(t)

	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}

	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureSummarize, 0, strings.Join(lines, "\n"), testAdminID); err != nil {
		t.Fatal(err)
	}

	lines[30] = "changed"
	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureSummarize, testChatID, strings.Join(lines, "\n"), testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage(chatPath(testChatID, "/summarize")).Body.String()
	mustContain(t, body, "unchanged lines", "+ changed", "- line 30")
	mustNotContain(t, body, "line 5</span>", "line 55</span>")
}

func TestSaveGlobalPromptUsesActorAndRedirects(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")

	rec := p.save("/global/prompts/chat", "Hello {{.Name}}.\r\nSecond line.", before)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/global/prompts/chat" {
		t.Fatalf("save = %d to %q, want 303 back to the editor: %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}

	body, ok := p.storedPrompt(adminconfig.PromptFeatureChat, 0)
	if !ok || body != "Hello {{.Name}}.\nSecond line." {
		t.Errorf("stored = %q (found %v), want line endings normalized", body, ok)
	}

	if got := p.spy.writes(); len(got) != 1 || got[0] != fmt.Sprintf("set-prompt chat 0 actor=%d", testAdminID) {
		t.Errorf("writes = %v, want one set-prompt with the session user as actor", got)
	}

	page := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, page, "Template saved.")
}

func TestSaveChatPrompt(t *testing.T) {
	p := newPromptHarness(t)
	path := chatPath(testChatID, "/summarize")

	rec := p.save(path, "Chat summary.", p.beforeOf(path))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != path {
		t.Fatalf("save = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if body, ok := p.storedPrompt(adminconfig.PromptFeatureSummarize, testChatID); !ok || body != "Chat summary." {
		t.Errorf("chat prompt = %q (found %v)", body, ok)
	}

	if _, ok := p.storedPrompt(adminconfig.PromptFeatureSummarize, 0); ok {
		t.Error("a chat save must not write the global prompt")
	}
}

func TestSaveInvalidTemplateShowsErrorAndStoresNothing(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")

	rec := p.save("/global/prompts/chat", "Broken {{.Name", before)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, body, "parse template chat", "Broken {{.Name</textarea>", `name="before" value="`+before+`"`)

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}
}

func TestSaveRejectsEmptyAndOversizedBodies(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")

	for name, body := range map[string]string{
		"empty":      "  \n ",
		"oversized":  strings.Repeat("a", adminconfig.PromptBodyLimit+1),
		"oversized2": strings.Repeat("é", adminconfig.PromptBodyLimit/2+1),
	} {
		rec := p.save("/global/prompts/chat", body, before)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, want 422", name, rec.Code)
		}
	}

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}
}

func TestSaveStaleEditorIsNotWritten(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")

	// Another admin (or the Telegram menu) saves in the meantime.
	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "Another admin text.", testAdminID+1); err != nil {
		t.Fatal(err)
	}

	p.spy.mu.Lock()
	p.spy.calls = nil
	p.spy.mu.Unlock()

	rec := p.save("/global/prompts/chat", "My text.", before)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}

	body := rec.Body.String()
	mustContain(t, body, "changed since", "Another admin text.", `name="before" value="`+sha("Another admin text.")+`"`)
	mustNotContain(t, body, "My text.")

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}

	// Submitting again from the refreshed editor goes through.
	rec = p.save("/global/prompts/chat", "My text.", sha("Another admin text."))
	if rec.Code != http.StatusSeeOther {
		t.Errorf("save from the refreshed editor = %d, want 303", rec.Code)
	}
}

func TestSaveWithoutBeforeIsStale(t *testing.T) {
	p := newPromptHarness(t)

	rec := p.postForm("/global/prompts/chat", url.Values{"body": {"x"}})
	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}
}

// Saving the text already in effect writes nothing: a copy of the built-in
// template would stop following the built-in one.
func TestSaveUnchangedBodyWritesNothing(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")

	rec := p.save("/global/prompts/chat", builtinChatBody, before)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}

	mustContain(t, p.getPage("/global/prompts/chat").Body.String(), "No changes")
}

func TestResetPromptPerScope(t *testing.T) {
	p := newPromptHarness(t)
	ctx := context.Background()

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "Global.", testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, testChatID, "Chat.", testAdminID); err != nil {
		t.Fatal(err)
	}

	// The chat reset removes only the chat template.
	rec := p.postForm(chatPath(testChatID, "/chat/reset"), url.Values{})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != chatPath(testChatID, "/chat") {
		t.Fatalf("chat reset = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if _, ok := p.storedPrompt(adminconfig.PromptFeatureChat, testChatID); ok {
		t.Error("the chat template must be gone")
	}

	if body, ok := p.storedPrompt(adminconfig.PromptFeatureChat, 0); !ok || body != "Global." {
		t.Errorf("global template = %q (found %v), want it kept", body, ok)
	}

	mustContain(t, p.getPage(chatPath(testChatID, "/chat")).Body.String(), "Chat template removed")

	// The global reset restores the built-in one.
	rec = p.postForm("/global/prompts/chat/reset", url.Values{})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/global/prompts/chat" {
		t.Fatalf("global reset = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	if _, ok := p.storedPrompt(adminconfig.PromptFeatureChat, 0); ok {
		t.Error("the global template must be gone")
	}

	mustContain(t, p.getPage("/global/prompts/chat").Body.String(), "Built-in template restored")
}

func TestResetButtonOnlyWhereSomethingIsStored(t *testing.T) {
	p := newPromptHarness(t)
	ctx := context.Background()

	mustNotContain(t, p.getPage("/global/prompts/chat").Body.String(), "/global/prompts/chat/reset")
	mustNotContain(t, p.getPage(chatPath(testChatID, "/chat")).Body.String(), "/reset")

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "Global.", testAdminID); err != nil {
		t.Fatal(err)
	}

	// A global template is no chat override.
	mustContain(t, p.getPage("/global/prompts/chat").Body.String(), `action="/global/prompts/chat/reset"`, "Restore the built-in template")
	mustNotContain(t, p.getPage(chatPath(testChatID, "/chat")).Body.String(), "/reset")

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, testChatID, "Chat.", testAdminID); err != nil {
		t.Fatal(err)
	}

	mustContain(t, p.getPage(chatPath(testChatID, "/chat")).Body.String(), fmt.Sprintf(`action="/chats/%d/prompts/chat/reset"`, testChatID), "Use the global template")
}

func TestDecisionInstructionsGlobal(t *testing.T) {
	p := newPromptHarness(t)
	path := "/global/prompts/decision_instructions"

	body := p.getPage(path).Body.String()
	mustContain(t, body, "Decision instructions", "No decision instructions are set.")

	rec := p.save(path, "  Stay out of arguments.\r\nBe brief.  \n", p.beforeOf(path))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}

	settings, err := p.spy.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if settings.DecisionInstructions != "Stay out of arguments.\nBe brief." {
		t.Errorf("stored = %q, want trimmed text with LF endings", settings.DecisionInstructions)
	}

	if got := p.spy.writes(); len(got) != 1 || got[0] != fmt.Sprintf("apply decision_instructions 0 actor=%d", testAdminID) {
		t.Errorf("writes = %v", got)
	}

	mustContain(t, p.getPage(path).Body.String(), "Instructions saved.", "+ Stay out of arguments.", "no instructions")

	// Reset clears the global value (the menu's "reset to default (none)").
	rec = p.postForm(path+"/reset", url.Values{})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reset = %d", rec.Code)
	}

	settings, _ = p.spy.GetGlobalSettings(context.Background())
	if settings.DecisionInstructions != "" {
		t.Errorf("instructions after reset = %q, want none", settings.DecisionInstructions)
	}

	mustContain(t, p.getPage(path).Body.String(), "Decision instructions cleared.")
}

func TestDecisionInstructionsChat(t *testing.T) {
	p := newPromptHarness(t)
	ctx := context.Background()
	path := chatPath(testChatID, "/decision_instructions")

	if err := p.svc.SetGlobalSetting(ctx, "decision_instructions", "Global rule.", testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage(path).Body.String()
	mustContain(t, body, "Global rule.", "same as the global instructions")

	rec := p.save(path, "Chat rule.", p.beforeOf(path))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}

	view, err := p.svc.EffectiveChatConfig(ctx, testChatID)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range view.Fields {
		if f.Spec.Name == "decision_instructions" && (!f.Overridden || f.Effective != "Chat rule.") {
			t.Errorf("chat instructions = %q (overridden %v)", f.Effective, f.Overridden)
		}
	}

	if got := p.spy.writes(); got[len(got)-1] != fmt.Sprintf("apply decision_instructions %d actor=%d", testChatID, testAdminID) {
		t.Errorf("writes = %v", got)
	}

	body = p.getPage(path).Body.String()
	mustContain(t, body, "- Global rule.", "+ Chat rule.", `action="/chats/-1001234567890/prompts/decision_instructions/reset"`, "Use the global instructions")

	// The reset drops the chat override and leaves the global value.
	rec = p.postForm(path+"/reset", url.Values{})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reset = %d", rec.Code)
	}

	if got := p.spy.writes(); got[len(got)-1] != fmt.Sprintf("clear-chat decision_instructions %d", testChatID) {
		t.Errorf("writes = %v", got)
	}

	mustContain(t, p.getPage(path).Body.String(), "Chat instructions removed", "Global rule.")
}

func TestDecisionInstructionsValidation(t *testing.T) {
	p := newPromptHarness(t)
	path := "/global/prompts/decision_instructions"
	before := p.beforeOf(path)

	for name, body := range map[string]string{
		"empty":    "   ",
		"too long": strings.Repeat("a", 4001),
	} {
		rec := p.save(path, body, before)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, want 422", name, rec.Code)
		}
	}

	// Instructions are plain text: template syntax is stored as written.
	rec := p.save(path, "Use {{braces}} freely.", before)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("template syntax in instructions = %d, want it accepted", rec.Code)
	}
}

func TestPromptUnknownFeatureAndBadChatIDAre404(t *testing.T) {
	p := newPromptHarness(t)

	for _, path := range []string{
		"/global/prompts/nope",
		"/global/prompts/Chat",
		chatPath(testChatID, "/nope"),
		"/chats/abc/prompts",
		"/chats/0/prompts",
		"/chats/0/prompts/chat",
		"/chats/+5/prompts",
		"/chats/007/prompts",
		"/chats/99999999999999999999/prompts",
		"/chats/1.5/prompts/chat",
	} {
		if rec := p.getPage(path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}

	for _, path := range []string{
		"/global/prompts/nope", "/global/prompts/nope/reset",
		"/chats/abc/prompts/chat", "/chats/0/prompts/chat/reset", chatPath(testChatID, "/nope/reset"),
	} {
		if rec := p.postForm(path, url.Values{"body": {"x"}, "before": {sha("")}}); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}
}

func TestPromptForUnseenChatAndNegativeIDIsFine(t *testing.T) {
	p := newPromptHarness(t)

	for _, id := range []int64{424242, -100777} {
		if rec := p.getPage(chatPath(id, "")); rec.Code != http.StatusOK {
			t.Errorf("chat %d list = %d, want 200", id, rec.Code)
		}

		if rec := p.getPage(chatPath(id, "/chat")); rec.Code != http.StatusOK {
			t.Errorf("chat %d editor = %d, want 200", id, rec.Code)
		}
	}
}

func TestPromptWritesNeedCSRFAndSameOrigin(t *testing.T) {
	p := newPromptHarness(t)

	form := url.Values{"body": {"x"}, "before": {sha(builtinChatBody)}}

	// No token.
	if rec := p.post("/global/prompts/chat", form, withCookies(p.session)); rec.Code != http.StatusForbidden {
		t.Errorf("without csrf = %d, want 403", rec.Code)
	}

	// Foreign origin with a valid token.
	form.Set("csrf", p.csrf)

	if rec := p.post("/global/prompts/chat", form, withCookies(p.session), withHeader("Origin", "https://evil.example.test")); rec.Code != http.StatusForbidden {
		t.Errorf("foreign origin = %d, want 403", rec.Code)
	}

	if rec := p.post("/global/prompts/chat/reset", url.Values{}, withCookies(p.session)); rec.Code != http.StatusForbidden {
		t.Errorf("reset without csrf = %d, want 403", rec.Code)
	}

	if got := p.spy.writes(); len(got) != 0 {
		t.Errorf("writes = %v, want none", got)
	}
}

func TestPromptPagesLoadNoThirdPartyOrInlineScript(t *testing.T) {
	p := newPromptHarness(t)

	for _, path := range []string{"/global/prompts", "/global/prompts/chat", chatPath(testChatID, ""), chatPath(testChatID, "/chat")} {
		body := p.getPage(path).Body.String()
		if strings.Contains(body, "http://") || strings.Contains(body, "https://") {
			t.Errorf("%s references an external URL", path)
		}

		if strings.Count(body, "<script") != 1 { // the layout's own app.js
			t.Errorf("%s has %d script tags, want only the layout's", path, strings.Count(body, "<script"))
		}
	}
}

// The page's own stale check passed, but the text changes before the service
// writes: the service refuses, and nothing of the admin's text is stored.
func TestSaveRacingWithAnotherWriteIsRefusedByTheService(t *testing.T) {
	p := newPromptHarness(t)
	before := p.beforeOf("/global/prompts/chat")

	// Read 1 is the page's, read 2 the service's compare-and-set.
	p.spy.onRead("prompt", 2, func() {
		if err := p.spy.Store.SetPromptTemplate(context.Background(), adminconfig.PromptFeatureChat, 0, "Raced in.", testAdminID+1); err != nil {
			t.Error(err)
		}
	})

	rec := p.save("/global/prompts/chat", "My text.", before)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	mustContain(t, rec.Body.String(), "changed since", "Raced in.")

	if body, _ := p.storedPrompt(adminconfig.PromptFeatureChat, 0); body != "Raced in." {
		t.Errorf("stored = %q, want the other admin's text", body)
	}
}

func TestSaveInstructionsRacingWithAnotherWriteIsRefused(t *testing.T) {
	p := newPromptHarness(t)
	path := "/global/prompts/decision_instructions"
	before := p.beforeOf(path)

	p.spy.onRead("global", 2, func() {
		if err := p.spy.Store.SetGlobalField(context.Background(), "decision_instructions", "Raced in.", testAdminID+1); err != nil {
			t.Error(err)
		}
	})

	rec := p.save(path, "My rule.", before)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	mustContain(t, rec.Body.String(), "changed since", "Raced in.")

	settings, err := p.spy.GetGlobalSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if settings.DecisionInstructions != "Raced in." {
		t.Errorf("instructions = %q, want the other admin's text", settings.DecisionInstructions)
	}
}

// A chat editor shows the global text until the chat has its own; a change of
// the global text under it is stale.
func TestChatSaveIsStaleWhenTheGlobalTextChanged(t *testing.T) {
	p := newPromptHarness(t)
	ctx := context.Background()
	path := chatPath(testChatID, "/chat")

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "Global v1.", testAdminID); err != nil {
		t.Fatal(err)
	}

	before := p.beforeOf(path)

	if err := p.svc.SetPrompt(ctx, adminconfig.PromptFeatureChat, 0, "Global v2.", testAdminID+1); err != nil {
		t.Fatal(err)
	}

	rec := p.save(path, "Chat text.", before)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}

	mustContain(t, rec.Body.String(), "Global v2.")

	if _, ok := p.storedPrompt(adminconfig.PromptFeatureChat, testChatID); ok {
		t.Error("nothing may be stored for the chat")
	}
}

// A stored text with CRLF line endings that has the built-in text's words is
// the same text: no diff of every line.
func TestPromptWithOtherLineEndingsIsTheSameAsTheBase(t *testing.T) {
	p := newPromptHarness(t)

	crlf := strings.ReplaceAll(builtinChatBody, "\n", "\r\n")
	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, crlf, testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "same as the built-in")
	mustNotContain(t, body, "diff-line")
}

// Equal texts are the same however long they are.
func TestEqualLargeTextsAreNotTooLargeToDiff(t *testing.T) {
	p := newPromptHarness(t)

	big := strings.Repeat("x\n", maxDiffLines+5)
	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, big, testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage(chatPath(testChatID, "/chat")).Body.String()
	mustContain(t, body, "same as the global template")
	mustNotContain(t, body, "too large to diff")
}

// The diff lines are separated by newlines, so copying them or showing them
// without the stylesheet keeps one line per row.
func TestDiffLinesAreSeparatedByNewlines(t *testing.T) {
	p := newPromptHarness(t)

	if err := p.svc.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "You are {{.Name}}.\nBe terse.\nBe kind.", testAdminID); err != nil {
		t.Fatal(err)
	}

	body := p.getPage("/global/prompts/chat").Body.String()
	mustContain(t, body, "</span>\n<span class=\"diff-line")
}

// Prompt writes leave an Info line like the other web writes: the feature and
// the chat, never the prompt text and never the admin.
func TestPromptSaveAndResetAreLoggedWithoutTextOrActor(t *testing.T) {
	p := newPromptHarness(t)

	const marker = "Zebra-marker-text."

	path := chatPath(testChatID, "/summarize")

	p.save(path, marker, p.beforeOf(path))
	p.postForm(path+"/reset", url.Values{})
	p.save("/global/prompts/chat", marker, p.beforeOf("/global/prompts/chat"))
	p.postForm("/global/prompts/chat/reset", url.Values{})

	out := p.logs.String()

	for _, want := range []string{
		"web prompt saved", "web prompt reset", "feature=summarize", fmt.Sprintf("chat_id=%d", testChatID), "feature=chat", "chat_id=0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}

	if strings.Contains(out, "Zebra") || strings.Contains(out, "admin=") || strings.Contains(out, "actor") {
		t.Errorf("log carries prompt text or the admin:\n%s", out)
	}
}
