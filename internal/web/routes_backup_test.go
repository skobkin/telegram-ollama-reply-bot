package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/backup"
	"telegram-ollama-reply-bot/internal/interactivity"
)

const (
	backupPass      = "correct horse battery"
	otherBackupPass = "another passphrase 42"

	// testEndpoint and testToken stand for deployment values that live in
	// the environment: they must never reach a backup file.
	testEndpoint = "https://secret-endpoint.example.test/v1"
	testToken    = "tok-0123456789-secret"
)

// syncBuffer is a log sink that tests read while handlers write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// backupEnv is a signed-in web server over a real SQLite store.
type backupEnv struct {
	*settingsEnv

	logs *syncBuffer
}

func newBackupEnv(t *testing.T) *backupEnv {
	t.Helper()

	logs := &syncBuffer{}
	deployment := adminconfig.Deployment{ImageRecognitionEndpoint: testEndpoint}
	deployment.MarkUnavailable("search_providers", "tavily", "no API key "+testToken)

	env := newSettingsEnv(t, func(deps *Deps) {
		deps.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		deps.Deployment = deployment
		deps.UnreadEnv = []string{"SOME_UNREAD_VARIABLE"}
	})

	return &backupEnv{settingsEnv: env, logs: logs}
}

// postMultipart posts a multipart form with the file field "backup" (when
// file is not nil) and the session's CSRF token (unless fields has its own).
func (e *backupEnv) postMultipart(path string, fields map[string]string, file []byte, opts ...reqOpt) *httpRecorder {
	e.t.Helper()

	return postMultipartAs(e.harness, e.csrf, path, fields, file, append([]reqOpt{withCookies(e.session)}, opts...)...)
}

func postMultipartAs(h *harness, csrf, path string, fields map[string]string, file []byte, opts ...reqOpt) *httpRecorder {
	h.t.Helper()

	var body bytes.Buffer

	mw := multipart.NewWriter(&body)

	if _, ok := fields["csrf"]; !ok && csrf != "" {
		_ = mw.WriteField("csrf", csrf)
	}

	for name, value := range fields {
		_ = mw.WriteField(name, value)
	}

	if file != nil {
		part, err := mw.CreateFormFile("backup", "bot-settings.torbak")
		if err != nil {
			h.t.Fatalf("create form file: %v", err)
		}

		_, _ = part.Write(file)
	}

	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, testPublicURL+path, &body)
	req.RemoteAddr = "192.0.2.10:4321"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", testPublicURL)

	for _, o := range opts {
		o(req)
	}

	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)

	return rec
}

// export posts the export form and returns the response.
func (e *backupEnv) export(passphrase string, unencrypted bool) *httpRecorder {
	e.t.Helper()

	form := url.Values{"passphrase": {passphrase}, "passphrase_confirm": {passphrase}}
	if unencrypted {
		form.Set("unencrypted", "1")
	}

	return e.postForm("/global/backup/export", form)
}

func (e *backupEnv) exportFile(passphrase string) []byte {
	e.t.Helper()

	rec := e.export(passphrase, passphrase == "")
	if rec.Code != http.StatusOK {
		e.t.Fatalf("export = %d: %s", rec.Code, rec.Body.String())
	}

	return rec.Body.Bytes()
}

func (e *backupEnv) importFile(file []byte, passphrase string) *httpRecorder {
	e.t.Helper()

	return e.postMultipart("/global/backup/import", map[string]string{"passphrase": passphrase}, file)
}

// seed gives the configuration a recognisable state.
func (e *backupEnv) seed(language string) {
	e.t.Helper()

	ctx := context.Background()

	for field, value := range map[string]string{"language": language, "chat_model": "model-a", "decision_instructions": "be kind"} {
		if err := e.service.SetGlobalSetting(ctx, field, value, testAdminID); err != nil {
			e.t.Fatalf("seed %s: %v", field, err)
		}
	}

	if err := e.service.SetChatSetting(ctx, -1001, "language", "French", testAdminID); err != nil {
		e.t.Fatalf("seed chat: %v", err)
	}

	if err := e.service.SetAllowlist(ctx, -1001, true, testAdminID); err != nil {
		e.t.Fatalf("seed allowlist: %v", err)
	}
}

// state is the configuration without its export time.
func (e *backupEnv) state() string {
	e.t.Helper()

	snap, err := e.service.ExportSnapshot(context.Background())
	if err != nil {
		e.t.Fatalf("export snapshot: %v", err)
	}

	snap.ExportedAt = time.Time{}

	encoded, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		e.t.Fatalf("encode snapshot: %v", err)
	}

	return string(encoded)
}

var tokenInput = regexp.MustCompile(`name="token" value="([^"]+)"`)

func reviewToken(t *testing.T, body string) string {
	t.Helper()

	m := tokenInput.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no pending token in page: %.800s", body)
	}

	return m[1]
}

func (e *backupEnv) apply(token string) *httpRecorder {
	e.t.Helper()

	return e.postForm("/global/backup/apply", url.Values{"token": {token}, "confirm": {"1"}})
}

func TestBackupPageHasBothCardsAndTheNavEntry(t *testing.T) {
	env := newBackupEnv(t)

	rec := env.get("/global/backup", withCookies(env.session))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /global/backup = %d", rec.Code)
	}

	body := rec.Body.String()

	for _, want := range []string{
		`action="/global/backup/export"`, `action="/global/backup/import"`, `enctype="multipart/form-data"`,
		`accept=".torbak"`, `autocomplete="new-password"`, `autocomplete="current-password"`,
		`name="unencrypted"`, "Export without encryption", "Review import", "chat IDs, including private chats",
		"does <strong>not</strong> hold",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	if strings.Contains(body, `type="password" value`) {
		t.Error("a passphrase input carries a value")
	}

	primary, secondary := navRows(t, body)
	if !strings.Contains(secondary, `<a href="/global/backup" aria-current="page">Backup</a>`) {
		t.Errorf("subnav does not mark Backup: %s", secondary)
	}

	if !strings.Contains(primary, `<a href="/global/settings" aria-current="true">Settings</a>`) {
		t.Errorf("primary nav does not mark Settings: %s", primary)
	}

	// After Prompts.
	if strings.Index(secondary, "Prompts") > strings.Index(secondary, "Backup") {
		t.Errorf("Backup is not after Prompts: %s", secondary)
	}
}

func TestBackupPostsEnforceOriginAndCSRF(t *testing.T) {
	env := newBackupEnv(t)

	file := env.exportFile("")
	form := map[string]string{"passphrase": "", "confirm": "1", "token": "x"}

	for _, path := range []string{"/global/backup/export", "/global/backup/import", "/global/backup/apply", "/global/backup/cancel"} {
		path := path

		t.Run(path, func(t *testing.T) {
			var upload []byte
			if strings.HasSuffix(path, "import") {
				upload = file
			}

			// A foreign origin is refused before anything else.
			rec := env.postMultipart(path, form, upload, withHeader("Origin", "https://evil.example"))
			if rec.Code != http.StatusForbidden {
				t.Errorf("foreign origin: status %d", rec.Code)
			}

			// No origin and no referer.
			rec = env.postMultipart(path, form, upload, func(r *http.Request) { r.Header.Del("Origin") })
			if rec.Code != http.StatusForbidden {
				t.Errorf("no origin: status %d", rec.Code)
			}

			// A missing and a wrong token.
			rec = postMultipartAs(env.harness, "", path, form, upload, withCookies(env.session))
			if rec.Code != http.StatusForbidden {
				t.Errorf("missing csrf: status %d", rec.Code)
			}

			rec = postMultipartAs(env.harness, "wrong-token", path, form, upload, withCookies(env.session))
			if rec.Code != http.StatusForbidden {
				t.Errorf("wrong csrf: status %d", rec.Code)
			}

			// No session: sign-in redirect, nothing runs.
			rec = postMultipartAs(env.harness, env.csrf, path, form, upload)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
				t.Errorf("no session: %d %q", rec.Code, rec.Header().Get("Location"))
			}
		})
	}

	// The same holds for a plain urlencoded form.
	rec := env.post("/global/backup/cancel", url.Values{"csrf": {"nope"}}, withCookies(env.session))
	if rec.Code != http.StatusForbidden {
		t.Errorf("urlencoded wrong csrf: %d", rec.Code)
	}

	if env.srv.pending.count() != 0 {
		t.Errorf("refused requests left %d pending imports", env.srv.pending.count())
	}
}

func TestExportPassphraseRules(t *testing.T) {
	env := newBackupEnv(t)

	for _, tc := range []struct {
		name string
		form url.Values
		want string
	}{
		{"empty without the checkbox", url.Values{"passphrase": {""}, "passphrase_confirm": {""}}, "Enter a passphrase, or tick"},
		{"short", url.Values{"passphrase": {"short"}, "passphrase_confirm": {"short"}}, "at least 8 characters"},
		{"mismatch", url.Values{"passphrase": {backupPass}, "passphrase_confirm": {backupPass + "x"}}, "do not match"},
		{"confirmation only", url.Values{"passphrase": {""}, "passphrase_confirm": {backupPass}, "unencrypted": {"1"}}, "do not match"},
		{"passphrase and the unencrypted box", url.Values{"passphrase": {backupPass}, "passphrase_confirm": {backupPass}, "unencrypted": {"1"}}, "Clear the passphrase or untick"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.postForm("/global/backup/export", tc.form)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status %d, want 422", rec.Code)
			}

			body := rec.Body.String()
			if !strings.Contains(body, tc.want) {
				t.Errorf("page lacks %q", tc.want)
			}

			if rec.Header().Get("Content-Disposition") != "" {
				t.Error("a refused export offers a download")
			}

			// The fields are re-rendered empty: the passphrase is never echoed.
			for _, secret := range []string{backupPass, "short"} {
				if strings.Contains(body, `value="`+secret) {
					t.Errorf("page echoes the passphrase %q", secret)
				}
			}
		})
	}
}

func TestExportDownloadHeadersAndContents(t *testing.T) {
	env := newBackupEnv(t)
	env.seed("German")

	rec := env.export(backupPass, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	h := rec.Header()
	if got := h.Get("Content-Type"); got != "application/octet-stream" {
		t.Errorf("Content-Type = %q", got)
	}

	if got, want := h.Get("Content-Disposition"), `attachment; filename="bot-settings-20260102-030405.torbak"`; got != want {
		t.Errorf("Content-Disposition = %q, want %q", got, want)
	}

	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	// Encrypted: the plain text is nowhere in the file.
	if bytes.Contains(rec.Body.Bytes(), []byte("German")) {
		t.Error("the encrypted file contains a setting value in clear")
	}

	if _, _, err := backup.Decode(context.Background(), rec.Body.Bytes(), "wrong"); err == nil {
		t.Error("decoded with the wrong passphrase")
	}

	payload, encrypted, err := backup.Decode(context.Background(), rec.Body.Bytes(), backupPass)
	if err != nil || !encrypted {
		t.Fatalf("decode: encrypted=%v err=%v", encrypted, err)
	}

	snap, err := adminconfig.DecodeSnapshot(payload)
	if err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}

	if snap.AppVersion != "v1.2.3" {
		t.Errorf("app_version = %q, want the build version", snap.AppVersion)
	}

	if snap.Global["language"] != "German" {
		t.Errorf("language = %q", snap.Global["language"])
	}

	// Deployment and environment values are not configuration.
	for _, secret := range []string{testEndpoint, testToken, "SOME_UNREAD_VARIABLE", "secret-endpoint"} {
		if strings.Contains(string(payload), secret) {
			t.Errorf("the export contains the environment value %q", secret)
		}
	}
}

func TestUnencryptedExportNeedsTheCheckbox(t *testing.T) {
	env := newBackupEnv(t)

	rec := env.export("", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}

	_, encrypted, err := backup.Decode(context.Background(), rec.Body.Bytes(), "")
	if err != nil || encrypted {
		t.Fatalf("decode: encrypted=%v err=%v", encrypted, err)
	}
}

func TestExportThatCouldNotBeImportedIsRefused(t *testing.T) {
	env := newBackupEnv(t)
	ctx := context.Background()

	// Incompressible chat overrides past the file size limit.
	for i := range 500 {
		value := randomText(t, 4000)
		if err := env.service.SetChatSetting(ctx, int64(-2000-i), "decision_instructions", value, testAdminID); err != nil {
			t.Fatalf("seed chat %d: %v", i, err)
		}
	}

	rec := env.export("", true)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}

	if rec.Header().Get("Content-Disposition") != "" || !strings.Contains(rec.Body.String(), "too large to export") {
		t.Errorf("no warning instead of a file: %.300s", rec.Body.String())
	}
}

func randomText(t *testing.T, n int) string {
	t.Helper()

	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	raw := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		t.Fatal(err)
	}

	for i, b := range raw {
		raw[i] = alphabet[int(b)%len(alphabet)]
	}

	return string(raw)
}

func TestRoundTripRestoresTheExportedState(t *testing.T) {
	for _, tc := range []struct {
		name, passphrase string
	}{{"encrypted", backupPass}, {"unencrypted", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newBackupEnv(t)
			env.seed("German")

			if err := env.service.SetPrompt(context.Background(), adminconfig.PromptFeatureChat, 0, "custom {{.Name}}", testAdminID); err != nil {
				t.Logf("prompt not set (validator): %v", err)
			}

			before := env.state()
			file := env.exportFile(tc.passphrase)

			// Change everything the backup carries.
			env.seed("Spanish")

			if err := env.service.SetAllowlist(context.Background(), -77, true, testAdminID); err != nil {
				t.Fatal(err)
			}

			if env.state() == before {
				t.Fatal("the configuration did not change")
			}

			review := env.importFile(file, tc.passphrase)
			if review.Code != http.StatusOK {
				t.Fatalf("import = %d: %s", review.Code, review.Body.String())
			}

			body := review.Body.String()
			for _, want := range []string{"Review import", "Spanish", "German", "Global settings", "Removed from the allowlist", "chat -77", "v1.2.3"} {
				if !strings.Contains(body, want) {
					t.Errorf("review lacks %q", want)
				}
			}

			if tc.passphrase == "" && !strings.Contains(body, "not encrypted") {
				t.Error("an unencrypted file is not warned about")
			}

			if tc.passphrase != "" && strings.Contains(body, "not encrypted") {
				t.Error("an encrypted file is warned about")
			}

			if env.state() == before {
				t.Fatal("the review already changed the configuration")
			}

			applied := env.apply(reviewToken(t, body))
			if applied.Code != http.StatusSeeOther || applied.Header().Get("Location") != "/global/settings" {
				t.Fatalf("apply = %d %q: %s", applied.Code, applied.Header().Get("Location"), applied.Body.String())
			}

			if env.state() != before {
				t.Error("the restored configuration differs from the exported one")
			}

			if !strings.Contains(env.settingsPage().Body.String(), "Configuration restored from backup.") {
				t.Error("no confirmation flash on the settings page")
			}

			if env.srv.pending.count() != 0 {
				t.Error("the pending import outlived the apply")
			}

			// The same token is spent.
			if again := env.apply(reviewToken(t, body)); again.Code != http.StatusNotFound {
				t.Errorf("a spent token applied again: %d", again.Code)
			}
		})
	}
}

func TestImportRefusalsDoNotTellWrongPassphraseFromDamage(t *testing.T) {
	env := newBackupEnv(t)
	file := env.exportFile(backupPass)

	damaged := bytes.Clone(file)
	damaged[len(damaged)-1] ^= 0xFF

	const message = "The passphrase is wrong or the file is damaged."

	var bodies []string

	for name, attempt := range map[string]*httpRecorder{
		"wrong passphrase": env.importFile(file, otherBackupPass),
		"damaged file":     env.importFile(damaged, backupPass),
	} {
		if attempt.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d", name, attempt.Code)
		}

		if !strings.Contains(attempt.Body.String(), message) {
			t.Errorf("%s: no common message", name)
		}

		bodies = append(bodies, attempt.Body.String())
	}

	// Same page apart from the per-request tokens.
	if stripTokens(bodies[0]) != stripTokens(bodies[1]) {
		t.Error("the two refusals render differently")
	}

	if env.srv.pending.count() != 0 {
		t.Error("a refused import left a pending import")
	}
}

var csrfValueInput = regexp.MustCompile(`name="csrf" value="[^"]*"`)

func stripTokens(body string) string { return csrfValueInput.ReplaceAllString(body, "") }

func TestImportRefusals(t *testing.T) {
	env := newBackupEnv(t)
	plain := env.exportFile("")
	encrypted := env.exportFile(backupPass)

	badVersion := bytes.Clone(plain)
	badVersion[8] = 9

	for _, tc := range []struct {
		name       string
		file       []byte
		passphrase string
		status     int
		want       string
	}{
		{"not a backup", []byte("hello, this is not a backup file at all"), "", 422, "This is not a backup file."},
		{"unsupported version", badVersion, "", 422, "file format version this bot does not read"},
		{"passphrase required", encrypted, "", 422, "This file is encrypted. Enter its passphrase."},
		{"passphrase for an unencrypted file", plain, backupPass, 422, "This file is not encrypted. Clear the passphrase to import it."},
		{"no file", nil, "", 422, "Choose a backup file"},
		{"oversize", make([]byte, backup.MaxFileSize+1), "", 413, "too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := env.importFile(tc.file, tc.passphrase)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}

			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("page lacks %q: %.400s", tc.want, rec.Body.String())
			}

			if env.srv.pending.count() != 0 {
				t.Error("a refused import left a pending import")
			}
		})
	}
}

// The upload is removed after the request, also when it was refused.
func TestUploadTemporaryFilesAreRemoved(t *testing.T) {
	env := newBackupEnv(t)

	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)

	// Past the in-memory limit, so the multipart reader spills to disk, and
	// past the file size limit.
	rec := env.importFile(make([]byte, maxFormMemory+4096), "")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 0 {
		t.Errorf("%d temporary files left in %s", len(entries), dir)
	}
}

func TestInvalidContentIsRefusedWithEveryProblem(t *testing.T) {
	env := newBackupEnv(t)

	snap, err := env.service.ExportSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	snap.Global["language"] = strings.Repeat("x", 500)
	snap.Global["default_interactivity_mode"] = "nonsense"
	snap.Access.Policy = "everyone"

	payload, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}

	file, err := backup.Encode(context.Background(), payload, "")
	if err != nil {
		t.Fatal(err)
	}

	before := env.state()

	rec := env.importFile(file, "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{"global language", "global default_interactivity_mode", "access"} {
		if !strings.Contains(body, want) {
			t.Errorf("problem list lacks %q: %s", want, body)
		}
	}

	if env.state() != before || env.srv.pending.count() != 0 {
		t.Error("an invalid file changed something")
	}
}

func TestReviewListsRemovedPromptsWithTheirFallback(t *testing.T) {
	env := newBackupEnv(t)
	ctx := context.Background()

	// A fresh database holds the migration-seeded global prompts.
	templates, err := env.store.ListPromptTemplates(ctx)
	if err != nil || len(templates) == 0 {
		t.Fatalf("seeded prompts: %d, %v", len(templates), err)
	}

	snap, err := env.service.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}

	snap.Prompts = nil

	payload, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}

	file, err := backup.Encode(ctx, payload, "")
	if err != nil {
		t.Fatal(err)
	}

	rec := env.importFile(file, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	if got := strings.Count(body, "removed — falls back to the built-in prompt"); got != len(templates) {
		t.Errorf("%d removed prompts listed, want %d", got, len(templates))
	}

	for _, label := range []string{"Chat", "Summarize", "Image recognition"} {
		if !strings.Contains(body, "<td>"+label+"</td>") {
			t.Errorf("prompt %q is not listed", label)
		}
	}
}

func TestReviewShowsChatOverridesRemovalsAndUnavailableOptions(t *testing.T) {
	env := newBackupEnv(t)
	env.seed("German")

	ctx := context.Background()

	snap, err := env.service.ExportSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}

	snap.Chats = nil
	snap.Global["search_providers"] = "tavily"

	payload, err := adminconfig.EncodeSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}

	file, err := backup.Encode(ctx, payload, "")
	if err != nil {
		t.Fatal(err)
	}

	rec := env.importFile(file, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	body := rec.Body.String()
	for _, want := range []string{"Chats losing all overrides", "chat -1001", "override removed", "Not usable in this deployment", "no API key"} {
		if !strings.Contains(body, want) {
			t.Errorf("review lacks %q", want)
		}
	}
}

func TestApplyNeedsConfirmationAndTheTokenOfThisSession(t *testing.T) {
	env := newBackupEnv(t)
	env.seed("German")
	file := env.exportFile("")

	env.seed("Spanish")

	changed := env.state()

	token := reviewToken(t, env.importFile(file, "").Body.String())

	// Without confirm=1 nothing happens and the pending import stays.
	rec := env.postForm("/global/backup/apply", url.Values{"token": {token}})
	if rec.Code != http.StatusSeeOther || env.state() != changed || env.srv.pending.count() != 1 {
		t.Errorf("unconfirmed apply: %d, state changed=%v, pending=%d", rec.Code, env.state() != changed, env.srv.pending.count())
	}

	// A wrong token, and none.
	for _, bad := range []string{"", "nope", token + "x"} {
		if rec := env.apply(bad); rec.Code != http.StatusNotFound || env.state() != changed {
			t.Errorf("token %q: status %d", bad, rec.Code)
		}
	}

	// Another signed-in session cannot use this session's token.
	other := env.signIn()
	otherCSRF := env.csrfFor(other)

	rec = env.post("/global/backup/apply", url.Values{"csrf": {otherCSRF}, "token": {token}, "confirm": {"1"}}, withCookies(other))
	if rec.Code != http.StatusNotFound || env.state() != changed {
		t.Fatalf("another session's token: status %d, changed=%v", rec.Code, env.state() != changed)
	}

	// The legitimate session still can.
	if rec := env.apply(token); rec.Code != http.StatusSeeOther {
		t.Fatalf("own token: status %d", rec.Code)
	}

	if env.state() == changed {
		t.Error("the apply changed nothing")
	}
}

func TestPendingImportExpires(t *testing.T) {
	env := newBackupEnv(t)
	env.seed("German")
	file := env.exportFile("")

	env.seed("Spanish")

	token := reviewToken(t, env.importFile(file, "").Body.String())

	env.clock.advance(pendingImportTTL - time.Minute)

	// Still alive: a fresh review would show it; apply a copy of the check.
	if _, ok := env.srv.pending.get(sessionIDOf(t, env), token); !ok {
		t.Fatal("the pending import expired early")
	}

	env.clock.advance(2 * time.Minute)

	changed := env.state()
	if rec := env.apply(token); rec.Code != http.StatusNotFound || env.state() != changed {
		t.Fatalf("expired apply: status %d", rec.Code)
	}

	if env.srv.pending.count() != 0 {
		t.Error("the expired import is still held")
	}
}

func sessionIDOf(t *testing.T, env *backupEnv) string {
	t.Helper()

	sess, ok := env.srv.currentSession(func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(env.session)

		return r
	}())
	if !ok {
		t.Fatal("session not found")
	}

	return sess.ID
}

func TestStaleApplyShowsAFreshReviewAndKeepsTheImport(t *testing.T) {
	env := newBackupEnv(t)
	env.seed("German")
	file := env.exportFile("")

	env.seed("Spanish")

	token := reviewToken(t, env.importFile(file, "").Body.String())

	// Someone changes the configuration after the review.
	if err := env.service.SetGlobalSetting(context.Background(), "language", "Italian", testAdminID+1); err != nil {
		t.Fatal(err)
	}

	changed := env.state()

	rec := env.apply(token)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Nothing was imported") || !strings.Contains(body, "Italian") {
		t.Errorf("the fresh review does not show the new state: %.600s", body)
	}

	if env.state() != changed {
		t.Fatal("a stale apply wrote")
	}

	fresh := reviewToken(t, body)
	if fresh == token {
		t.Fatal("the stale review kept its token")
	}

	// A repeated submit of the old confirmation (a double click) is refused.
	if rec := env.apply(token); rec.Code != http.StatusNotFound || env.state() != changed {
		t.Fatalf("the spent token applied: status %d", rec.Code)
	}

	// Confirming the fresh review applies the same snapshot.
	if rec := env.apply(fresh); rec.Code != http.StatusSeeOther {
		t.Fatalf("second apply: %d: %s", rec.Code, rec.Body.String())
	}

	if !strings.Contains(env.state(), `"language":"German"`) {
		t.Error("the snapshot was not applied")
	}
}

func TestCancelDropsThePendingImport(t *testing.T) {
	env := newBackupEnv(t)
	file := env.exportFile("")

	env.seed("Spanish")

	token := reviewToken(t, env.importFile(file, "").Body.String())

	rec := env.postForm("/global/backup/cancel", url.Values{})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/global/backup" {
		t.Fatalf("cancel = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	if env.srv.pending.count() != 0 {
		t.Error("the import is still pending")
	}

	if rec := env.apply(token); rec.Code != http.StatusNotFound {
		t.Errorf("apply after cancel: %d", rec.Code)
	}
}

func TestPendingImportEndsWithTheSession(t *testing.T) {
	env := newBackupEnv(t)
	file := env.exportFile("")

	env.seed("Spanish")

	token := reviewToken(t, env.importFile(file, "").Body.String())
	if env.srv.pending.count() != 1 {
		t.Fatalf("pending = %d", env.srv.pending.count())
	}

	// A new upload replaces the earlier one: one slot per session.
	token2 := reviewToken(t, env.importFile(file, "").Body.String())
	if token2 == token || env.srv.pending.count() != 1 {
		t.Fatalf("second upload: same token=%v pending=%d", token2 == token, env.srv.pending.count())
	}

	if rec := env.postForm("/auth/logout", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("logout = %d", rec.Code)
	}

	if env.srv.pending.count() != 0 {
		t.Error("the pending import outlived the sign-out")
	}
}

func TestPendingImportEndsWithAnExpiredSession(t *testing.T) {
	env := newBackupEnv(t)
	file := env.exportFile("")

	env.importFile(file, "")

	env.clock.advance(sessionIdleTimeout + time.Minute)

	// The next request finds the session expired and removes it.
	if rec := env.get("/status", withCookies(env.session)); rec.Code != http.StatusSeeOther {
		t.Fatalf("expired session answered %d", rec.Code)
	}

	if env.srv.pending.count() != 0 {
		t.Error("the pending import outlived its session")
	}
}

func TestPassphraseNeverReachesAResponseOrALog(t *testing.T) {
	env := newBackupEnv(t)
	env.seed("German")

	var bodies []string

	collect := func(rec *httpRecorder) { bodies = append(bodies, rec.Body.String()) }

	// Refused export (mismatch), successful export, wrong passphrase import,
	// downgrade-guard import, successful review, apply.
	collect(env.postForm("/global/backup/export", url.Values{"passphrase": {backupPass}, "passphrase_confirm": {"different value"}}))

	exported := env.export(backupPass, false)
	if exported.Code != http.StatusOK {
		t.Fatalf("export = %d", exported.Code)
	}

	file := exported.Body.Bytes()

	env.seed("Spanish")

	collect(env.importFile(file, otherBackupPass))
	collect(env.importFile(env.exportFile(""), otherBackupPass))

	review := env.importFile(file, backupPass)
	collect(review)

	collect(env.apply(reviewToken(t, review.Body.String())))

	logs := env.logs.String()

	for _, secret := range []string{backupPass, otherBackupPass, "different value"} {
		for i, body := range bodies {
			if strings.Contains(body, secret) {
				t.Errorf("response %d contains the passphrase %q", i, secret)
			}
		}

		if strings.Contains(logs, secret) {
			t.Errorf("the log contains the passphrase %q", secret)
		}
	}

	// One Info line per outcome, with counts only.
	for _, want := range []string{"web backup exported", "web backup import refused", "web backup import reviewed", "web backup import applied"} {
		if !strings.Contains(logs, want) {
			t.Errorf("no log line %q in:\n%s", want, logs)
		}
	}

	// The counts include the custom profiles of the snapshot.
	if got := strings.Count(logs, "profiles="); got < 3 {
		t.Errorf("%d backup log lines carry the profile count, want the export, review and apply lines:\n%s", got, logs)
	}

	for _, forbidden := range []string{"German", "chat_model", "model-a", "be kind", fmt.Sprint(testAdminID)} {
		if strings.Contains(logs, forbidden) {
			t.Errorf("the log contains %q:\n%s", forbidden, logs)
		}
	}
}

func TestReviewOfAnIdenticalFileOffersNoApply(t *testing.T) {
	env := newBackupEnv(t)

	rec := env.importFile(env.exportFile(""), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "would change nothing") || strings.Contains(body, `action="/global/backup/apply"`) {
		t.Errorf("an identical file offers an apply: %.500s", body)
	}
}

func TestMultipartSavesAreStillPostFormValues(t *testing.T) {
	// The CSRF middleware parses the multipart body before the handler: the
	// fields it read must still be visible to the handler.
	env := newBackupEnv(t)

	rec := env.postMultipart("/global/backup/export", map[string]string{"unencrypted": "1"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("multipart export = %d: %s", rec.Code, rec.Body.String())
	}
}

// A chunked body (no Content-Length) over the listener's cap fails while the
// middleware reads the form: it is a 413, not an out-of-date form.
func TestChunkedBodyOverTheCapIsTooLarge(t *testing.T) {
	env := newBackupEnv(t)

	const limit = 64 << 10

	var body bytes.Buffer

	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf", env.csrf)
	part, _ := mw.CreateFormFile("backup", "big.torbak")
	_, _ = part.Write(make([]byte, 4*limit))
	_ = mw.Close()

	capped := func(r *http.Request) {
		r.ContentLength = -1
		r.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(bytes.NewReader(body.Bytes())), limit)
	}

	req := httptest.NewRequest(http.MethodPost, testPublicURL+"/global/backup/import", nil)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", testPublicURL)
	req.AddCookie(env.session)
	capped(req)

	rec := httptest.NewRecorder()
	env.srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413: %.300s", rec.Code, rec.Body.String())
	}

	if strings.Contains(rec.Body.String(), "out of date") {
		t.Error("an oversize body is reported as an out-of-date form")
	}

	if env.srv.pending.count() != 0 {
		t.Error("an oversize body left a pending import")
	}
}

// A client that goes away during the key derivation is not an error: no
// Error log, no 500 page.
func TestClientAbortIsNotAnError(t *testing.T) {
	env := newBackupEnv(t)
	file := env.exportFile(backupPass)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	abort := func(r *http.Request) { *r = *r.WithContext(ctx) }

	for name, rec := range map[string]*httpRecorder{
		"export": env.post("/global/backup/export", url.Values{
			"csrf": {env.csrf}, "passphrase": {backupPass}, "passphrase_confirm": {backupPass},
		}, withCookies(env.session), abort),
		"import": env.postMultipart("/global/backup/import", map[string]string{"passphrase": backupPass}, file, abort),
	} {
		if rec.Code == http.StatusInternalServerError {
			t.Errorf("%s: a cancelled request answered 500", name)
		}
	}

	logs := env.logs.String()
	if strings.Contains(logs, "level=ERROR") || strings.Contains(logs, "web backup failed") {
		t.Errorf("a client abort was logged as an error:\n%s", logs)
	}

	if !strings.Contains(logs, "cancelled by the client") {
		t.Errorf("the abort left no debug line:\n%s", logs)
	}

	if env.srv.pending.count() != 0 {
		t.Error("an aborted import left a pending import")
	}
}

// A file with custom interaction profiles: the review lists them (and shows
// the settings that use them by name, although the catalog does not know them
// yet), and applying restores profiles and settings together.
func TestReviewAndApplyCarryCustomInteractionProfiles(t *testing.T) {
	env := newBackupEnv(t)
	env.service.SetBuiltinProfileSource(interactivity.BuiltinProfileDefinition)

	ctx := context.Background()

	created, err := env.service.CreateProfile(ctx, adminconfig.ProfileTalkLow, "Lively", testAdminID)
	if err != nil {
		t.Fatal(err)
	}

	if err := env.service.SetGlobalSetting(ctx, "default_interaction_profile", string(created.ID), testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := env.service.SetChatSetting(ctx, -1001, "interaction_profile", string(created.ID), testAdminID); err != nil {
		t.Fatal(err)
	}

	before := env.state()
	file := env.exportFile("")

	// Start over: another profile, the settings back at built-ins.
	if err := env.service.SetGlobalSetting(ctx, "default_interaction_profile", "talk_high", testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := env.service.SetChatSetting(ctx, -1001, "interaction_profile", "reactions_low", testAdminID); err != nil {
		t.Fatal(err)
	}

	if err := env.service.DeleteProfile(ctx, created.ID, testAdminID); err != nil {
		t.Fatal(err)
	}

	review := env.importFile(file, "")
	if review.Code != http.StatusOK {
		t.Fatalf("import = %d: %s", review.Code, review.Body.String())
	}

	body := review.Body.String()
	for _, want := range []string{"Custom interaction profiles (1)", "<th scope=\"row\">Lively</th>", "added", "<td class=\"new\">Lively</td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("review lacks %q", want)
		}
	}

	if strings.Contains(body, adminconfig.DeletedProfileLabel) {
		t.Error("the review calls a profile of the file deleted")
	}

	if applied := env.apply(reviewToken(t, body)); applied.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d: %s", applied.Code, applied.Body.String())
	}

	if env.state() != before {
		t.Error("the restored configuration differs from the exported one")
	}
}
