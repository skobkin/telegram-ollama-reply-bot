package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// diffContextLines is how many unchanged lines stay around each change.
const diffContextLines = 3

// instructionsFeature lists the decision instructions among the prompts. The
// value is the settings field of the same name.
const instructionsFeature = adminconfig.PromptFeatureDecisionInstructions

// promptScope is where a prompt applies: every chat (chatID 0) or one chat.
type promptScope struct {
	chatID int64
}

func (sc promptScope) global() bool { return sc.chatID == 0 }

// path is the URL of the scope's prompts, with rest appended.
func (sc promptScope) path(rest string) string {
	if sc.global() {
		return "/global/prompts" + rest
	}

	return fmt.Sprintf("/chats/%d/prompts%s", sc.chatID, rest)
}

// name is how pages call the scope.
func (sc promptScope) name() string {
	if sc.global() {
		return "global"
	}

	return fmt.Sprintf("chat %d", sc.chatID)
}

// globalPromptScope is the scope of the /global/prompts routes.
func globalPromptScope(*http.Request) (promptScope, bool) { return promptScope{}, true }

// chatPromptScope reads the chat from the URL. The id must be the canonical
// text of a non-zero int64; a chat the bot has not seen is fine.
func chatPromptScope(r *http.Request) (promptScope, bool) {
	id, ok := parseChatID(r.PathValue("id"))
	if !ok {
		return promptScope{}, false
	}

	return promptScope{chatID: id}, true
}

// promptFeatureFromSlug maps the URL segment to a feature: the template
// features and the decision instructions.
func promptFeatureFromSlug(slug string) (adminconfig.PromptFeature, bool) {
	feature := adminconfig.PromptFeature(slug)
	if feature == instructionsFeature || adminconfig.IsPromptFeature(feature) {
		return feature, true
	}

	return "", false
}

// promptSourceLabel is the wording of a source, as in the Telegram menu.
func promptSourceLabel(source adminconfig.PromptSource) string {
	if source == adminconfig.PromptSourceBuiltin {
		return "built-in"
	}

	return string(source)
}

// promptSourceNone marks decision instructions that are set nowhere.
const promptSourceNone adminconfig.PromptSource = "none"

func hashBody(body string) string {
	sum := sha256.Sum256([]byte(body))

	return hex.EncodeToString(sum[:])
}

// normalizeNewlines turns the CRLF a browser submits into the LF the stored
// prompts use.
func normalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// promptState is a prompt as one scope sees it.
type promptState struct {
	body   string
	source adminconfig.PromptSource
	// base is what the body is compared with, what it is called and the label
	// of its tab.
	base     string
	baseName string
	baseTab  string
	baseNone bool
}

// promptPages serves the prompt views of both scopes. Whether a save is stale
// is decided by the service, atomically with the write.
type promptPages struct {
	srv *Server
}

// inputError is a validation failure of the submitted text, as opposed to a
// failure of the bot itself.
type inputError struct{ error }

type promptHandler func(w http.ResponseWriter, r *http.Request, sc promptScope, feature adminconfig.PromptFeature)

func (s *Server) registerPromptRoutes() {
	p := &promptPages{srv: s}

	scopes := []struct {
		prefix string
		scope  func(*http.Request) (promptScope, bool)
	}{
		{"/global/prompts", globalPromptScope},
		{"/chats/{id}/prompts", chatPromptScope},
	}

	for _, sc := range scopes {
		s.handle("GET "+sc.prefix, p.serve(sc.scope, p.list))
		s.handle("GET "+sc.prefix+"/{feature}", p.serve(sc.scope, p.edit))
		s.handle("POST "+sc.prefix+"/{feature}", p.serve(sc.scope, p.save))
		s.handle("POST "+sc.prefix+"/{feature}/preview", p.serve(sc.scope, p.preview))
		s.handle("POST "+sc.prefix+"/{feature}/reset", p.serve(sc.scope, p.reset))
	}
}

// serve resolves the scope and the feature of a request, answering 404 for
// either that does not exist.
func (p *promptPages) serve(scopeOf func(*http.Request) (promptScope, bool), h promptHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sc, ok := scopeOf(r)
		if !ok {
			p.notFound(w, r)

			return
		}

		var feature adminconfig.PromptFeature

		if slug := r.PathValue("feature"); slug != "" {
			if feature, ok = promptFeatureFromSlug(slug); !ok {
				p.notFound(w, r)

				return
			}
		}

		h(w, r, sc, feature)
	}
}

func (p *promptPages) notFound(w http.ResponseWriter, r *http.Request) {
	p.srv.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such prompt.")
}

// fail logs an internal failure of a prompt action and shows the error page.
func (p *promptPages) fail(w http.ResponseWriter, r *http.Request, action string, sc promptScope, feature adminconfig.PromptFeature, err error) {
	p.srv.logger.Error("web prompt action failed", "action", action, "feature", string(feature), "chat_id", sc.chatID, "error", err)
	p.srv.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. The bot's log has the details.")
}

// state loads a prompt as the scope sees it, with its diff base.
func (p *promptPages) state(ctx context.Context, sc promptScope, feature adminconfig.PromptFeature) (promptState, error) {
	if feature == instructionsFeature {
		return p.instructionsState(ctx, sc)
	}

	admin := p.srv.deps.Admin

	body, source, err := admin.ActivePrompt(ctx, feature, sc.chatID)
	if err != nil {
		return promptState{}, err
	}

	st := promptState{body: body, source: source}

	if sc.global() {
		st.base, _ = admin.BuiltinPrompt(feature)
		st.baseName, st.baseTab = "the built-in template", "Against built-in"

		return st, nil
	}

	st.base, source, err = admin.ActivePrompt(ctx, feature, 0)
	if err != nil {
		return promptState{}, err
	}

	st.baseName, st.baseTab = "the global template", "Against global text"
	if source == adminconfig.PromptSourceBuiltin {
		st.baseName, st.baseTab = "the built-in template", "Against built-in"
	}

	return st, nil
}

// instructionsState reads the decision instructions the way the Telegram menu
// does: the global value, and for a chat its own value when it has one.
func (p *promptPages) instructionsState(ctx context.Context, sc promptScope) (promptState, error) {
	admin := p.srv.deps.Admin

	global, err := admin.Store().GetGlobalSettings(ctx)
	if err != nil {
		return promptState{}, err
	}

	st := promptState{body: global.DecisionInstructions, source: promptSourceNone}
	if st.body != "" {
		st.source = adminconfig.PromptSourceGlobal
	}

	if sc.global() {
		st.baseNone, st.baseName, st.baseTab = true, "no instructions", "Against no instructions"

		return st, nil
	}

	st.base = global.DecisionInstructions
	st.baseName, st.baseTab, st.baseNone = "the global instructions", "Against global instructions", st.base == ""

	if st.baseNone {
		st.baseName, st.baseTab = "no instructions", "Against no instructions"
	}

	view, err := admin.EffectiveChatConfig(ctx, sc.chatID)
	if err != nil {
		return promptState{}, err
	}

	for _, f := range view.Fields {
		if f.Spec.Name == string(instructionsFeature) && f.Overridden {
			st.body, st.source = f.Effective, adminconfig.PromptSourceChat
		}
	}

	return st, nil
}

// PromptRow is one prompt on the list page.
type PromptRow struct {
	Href     string
	Label    string
	Source   string
	Override bool
	Note     string
}

// PromptsData is the data of prompts.html.
type PromptsData struct {
	Name     string
	Global   bool
	ChatID   int64
	Rows     []PromptRow
	ChatHref string
}

func (p *promptPages) list(w http.ResponseWriter, r *http.Request, sc promptScope, _ adminconfig.PromptFeature) {
	ctx := r.Context()

	overview, err := p.srv.deps.Admin.PromptOverview(ctx, sc.chatID)
	if err != nil {
		p.fail(w, r, "list", sc, "", err)

		return
	}

	instructions, err := p.instructionsState(ctx, sc)
	if err != nil {
		p.fail(w, r, "list", sc, "", err)

		return
	}

	rows := make([]PromptRow, 0, len(overview)+1)
	for _, st := range overview {
		rows = append(rows, PromptRow{
			Href:     sc.path("/" + string(st.Feature)),
			Label:    adminconfig.PromptFeatureLabel(st.Feature),
			Source:   promptSourceLabel(st.Effective),
			Override: !sc.global() && st.HasChatStored,
		})
	}

	rows = append(rows, PromptRow{
		Href:     sc.path("/" + string(instructionsFeature)),
		Label:    adminconfig.PromptFeatureLabel(instructionsFeature),
		Source:   promptSourceLabel(instructions.source),
		Override: !sc.global() && instructions.source == adminconfig.PromptSourceChat,
		Note:     "Guidance for the decision model that chooses when to join in.",
	})

	data := PromptsData{Name: sc.name(), Global: sc.global(), ChatID: sc.chatID, Rows: rows}
	if !sc.global() {
		data.ChatHref = fmt.Sprintf("/chats/%d", sc.chatID)
	}

	p.srv.page(w, r, "prompts", data)
}

// diffView is a rendered diff row.
type diffView struct {
	Class   string
	Mark    string
	Text    string
	Skipped int
}

// The comparisons of the editor, as the values of its diff_tab radios.
const (
	diffTabBase  = "base"
	diffTabSaved = "saved"
)

// promptDiff is one comparison of the text in the editor.
type promptDiff struct {
	// Key is the tab's value, Tab its label and Against what the text is
	// compared with.
	Key     string
	Tab     string
	Against string
	// None marks a base of no text at all.
	None     bool
	Same     bool
	TooLarge bool
	Rows     []diffView
}

// diffOf compares draft with base. Line endings do not count, and equal texts
// are the same whatever their size.
func diffOf(base, draft string) promptDiff {
	base, draft = normalizeNewlines(base), normalizeNewlines(draft)

	var d promptDiff

	switch {
	case base == draft:
		d.Same = true
	case !diffFits(base, draft):
		d.TooLarge = true
	default:
		for _, row := range collapseDiff(lineDiff(base, draft), diffContextLines) {
			d.Rows = append(d.Rows, newDiffView(row))
		}
	}

	return d
}

// PromptEditData is the data of prompt_edit.html.
type PromptEditData struct {
	Name           string
	ListHref       string
	Action         string
	Label          string
	IsInstructions bool
	// Body is what the text area holds; Before is the hash of the saved text
	// the editor was opened with.
	Body   string
	Before string
	Source string
	Limit  int
	NoBody bool
	// Error is a validation message, Notice that the saved text has changed
	// under the editor, ReopenHref the link to open it again.
	Error      string
	Notice     string
	ReopenHref string

	// Diffs compares Body with the base and, when the scope stores a text of
	// its own, with that; Tab is the selected one.
	Diffs []promptDiff
	Tab   string

	CanReset     bool
	ResetPath    string
	ResetLabel   string
	ResetWarning string
}

// editData is the editor with body in its text area, compared with what st
// holds; an unknown tab selects the comparison with the base.
func (p *promptPages) editData(sc promptScope, feature adminconfig.PromptFeature, st promptState, body, tab string) PromptEditData {
	d := PromptEditData{
		Name:           sc.name(),
		ListHref:       sc.path(""),
		Action:         sc.path("/" + string(feature)),
		Label:          adminconfig.PromptFeatureLabel(feature),
		IsInstructions: feature == instructionsFeature,
		Body:           body,
		Before:         hashBody(st.body),
		Source:         promptSourceLabel(st.source),
		Limit:          adminconfig.PromptBodyLimit,
		NoBody:         feature == instructionsFeature && st.body == "",
		Tab:            diffTabBase,
	}

	if d.IsInstructions {
		d.Limit = p.instructionsLimit(sc)
	}

	own := adminconfig.PromptSourceGlobal
	if !sc.global() {
		own = adminconfig.PromptSourceChat
	}

	// Saving trims the instructions, so compare what would be stored.
	draft := body
	if d.IsInstructions {
		draft = strings.TrimSpace(draft)
	}

	base := diffOf(st.base, draft)
	base.Key, base.Tab, base.Against, base.None = diffTabBase, st.baseTab, st.baseName, st.baseNone
	d.Diffs = []promptDiff{base}

	// With nothing stored here the saved text is the base itself, and there
	// is nothing to reset.
	if st.source != own {
		return d
	}

	saved := diffOf(st.body, draft)
	saved.Key, saved.Tab, saved.Against = diffTabSaved, "Against saved", "the saved text"
	d.Diffs = append(d.Diffs, saved)

	if tab == diffTabSaved {
		d.Tab = diffTabSaved
	}

	d.CanReset = true
	d.ResetPath = sc.path("/" + string(feature) + "/reset")
	d.ResetLabel, d.ResetWarning = resetTexts(sc, feature)

	return d
}

func newDiffView(row diffRow) diffView {
	switch {
	case row.Skipped > 0:
		return diffView{Class: "diff-skip", Skipped: row.Skipped}
	case row.Op == '+':
		return diffView{Class: "diff-add", Mark: "+", Text: row.Text}
	case row.Op == '-':
		return diffView{Class: "diff-del", Mark: "-", Text: row.Text}
	default:
		return diffView{Class: "diff-eq", Mark: " ", Text: row.Text}
	}
}

// resetTexts is the button label and the warning of a scope's reset, worded
// as the Telegram menu's confirmations are.
func resetTexts(sc promptScope, feature adminconfig.PromptFeature) (label, warning string) {
	switch {
	case feature == instructionsFeature && sc.global():
		return "Clear the instructions", "Reset the global decision instructions to none? Chats with their own instructions keep them."
	case feature == instructionsFeature:
		return "Use the global instructions", "Use the global decision instructions? The chat's own instructions will be deleted."
	case sc.global():
		return "Restore the built-in template", "Restore the built-in template? The stored global template will be deleted; every chat using it sees the built-in one."
	default:
		return "Use the global template", "Use the global template? The chat's own template will be deleted; the chat falls back to the global template."
	}
}

// instructionsLimit is the byte limit of the decision instructions field.
func (p *promptPages) instructionsLimit(sc promptScope) int {
	if spec, err := instructionsSpec(sc); err == nil {
		return spec.MaxLen
	}

	return adminconfig.PromptBodyLimit
}

func instructionsSpec(sc promptScope) (adminconfig.FieldSpec, error) {
	specs := adminconfig.GlobalFieldSpecs()
	if !sc.global() {
		specs = adminconfig.ChatFieldSpecs()
	}

	for _, spec := range specs {
		if spec.Name == string(instructionsFeature) {
			return spec, nil
		}
	}

	return adminconfig.FieldSpec{}, fmt.Errorf("no settings field %q", instructionsFeature)
}

func (p *promptPages) edit(w http.ResponseWriter, r *http.Request, sc promptScope, feature adminconfig.PromptFeature) {
	st, err := p.state(r.Context(), sc, feature)
	if err != nil {
		p.fail(w, r, "load", sc, feature, err)

		return
	}

	p.srv.page(w, r, "prompt_edit", p.editData(sc, feature, st, st.body, ""))
}

// validate checks a submitted body and returns what would be stored. A failure
// of the text is an inputError; any other error is the bot's own.
func (p *promptPages) validate(sc promptScope, feature adminconfig.PromptFeature, body string) (string, error) {
	if feature == instructionsFeature {
		spec, err := instructionsSpec(sc)
		if err != nil {
			return "", err
		}

		stored, err := spec.ParseAndValidate(body)
		if err != nil {
			return "", inputError{err}
		}

		return stored, nil
	}

	if len(body) > adminconfig.PromptBodyLimit {
		return "", inputError{fmt.Errorf("the text is %d bytes; the limit is %d", len(body), adminconfig.PromptBodyLimit)}
	}

	if err := p.srv.deps.Admin.ValidatePromptBody(feature, body); err != nil {
		return "", inputError{err}
	}

	return body, nil
}

// staleEditor shows the current text of a prompt after a refused save.
func (p *promptPages) staleEditor(w http.ResponseWriter, r *http.Request, sc promptScope, feature adminconfig.PromptFeature) {
	st, err := p.state(r.Context(), sc, feature)
	if err != nil {
		p.fail(w, r, "save", sc, feature, err)

		return
	}

	data := p.editData(sc, feature, st, st.body, "")
	data.Notice = "This text changed since you opened the editor, so your changes were not saved. The current text is shown; make your changes again."
	p.srv.pageStatus(w, r, http.StatusConflict, "prompt_edit", data)
}

func (p *promptPages) save(w http.ResponseWriter, r *http.Request, sc promptScope, feature adminconfig.PromptFeature) {
	ctx := r.Context()

	st, err := p.state(ctx, sc, feature)
	if err != nil {
		p.fail(w, r, "save", sc, feature, err)

		return
	}

	// The text changed since the editor was rendered (another admin, or the
	// Telegram menu): show the current text and write nothing.
	if r.PostFormValue("before") != hashBody(st.body) {
		p.staleEditor(w, r, sc, feature)

		return
	}

	body := normalizeNewlines(r.PostFormValue("body"))

	stored, err := p.validate(sc, feature, body)
	if err != nil {
		var input inputError
		if !errors.As(err, &input) {
			p.fail(w, r, "save", sc, feature, err)

			return
		}

		data := p.editData(sc, feature, st, body, r.PostFormValue("diff_tab"))
		data.Error = input.Error()
		p.srv.pageStatus(w, r, http.StatusUnprocessableEntity, "prompt_edit", data)

		return
	}

	back := sc.path("/" + string(feature))

	// Saving the text already in effect would freeze a copy of the built-in
	// or global text for nothing.
	if stored == st.body {
		p.srv.flash(r, Flash{Kind: "warn", Text: "No changes to save."})
		http.Redirect(w, r, back, http.StatusSeeOther)

		return
	}

	// The service re-checks that the text is still the one read above and
	// writes under its lock, so a change made in between is refused.
	err = p.write(ctx, sc, feature, st, stored, adminID(r))

	var stale *adminconfig.StaleFieldsError

	switch {
	case errors.Is(err, adminconfig.ErrPromptChanged), errors.As(err, &stale):
		p.staleEditor(w, r, sc, feature)

		return
	case err != nil:
		p.fail(w, r, "save", sc, feature, err)

		return
	}

	notice := "Template saved."
	if feature == instructionsFeature {
		notice = "Instructions saved."
	}

	p.srv.logger.Info("web prompt saved", "feature", string(feature), "chat_id", sc.chatID)
	p.srv.flash(r, Flash{Kind: "ok", Text: notice})
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// preview shows the submitted text with its comparisons and writes nothing.
func (p *promptPages) preview(w http.ResponseWriter, r *http.Request, sc promptScope, feature adminconfig.PromptFeature) {
	st, err := p.state(r.Context(), sc, feature)
	if err != nil {
		p.fail(w, r, "preview", sc, feature, err)

		return
	}

	body := normalizeNewlines(r.PostFormValue("body"))
	data := p.editData(sc, feature, st, body, r.PostFormValue("diff_tab"))

	if _, err := p.validate(sc, feature, body); err != nil {
		var input inputError
		if !errors.As(err, &input) {
			p.fail(w, r, "preview", sc, feature, err)

			return
		}

		data.Error = input.Error()
	}

	// The form keeps the hash it was opened with, so that a save after the
	// preview is still refused when the text changed in between.
	data.Before = r.PostFormValue("before")
	if data.Before != hashBody(st.body) {
		data.Notice = "This text changed since you opened the editor, and saving will be refused. " +
			"Copy your text, open the editor again and make your changes there."
		data.ReopenHref = data.Action
	}

	p.srv.page(w, r, "prompt_edit", data)
}

// write stores body, provided the text is still the one in st.
func (p *promptPages) write(ctx context.Context, sc promptScope, feature adminconfig.PromptFeature, st promptState, body string, actor int64) error {
	admin := p.srv.deps.Admin

	if feature != instructionsFeature {
		return admin.SetPromptIfUnchanged(ctx, feature, sc.chatID, st.body, body, actor)
	}

	change := []adminconfig.SettingChange{{Field: string(feature), Value: body}}

	if sc.global() {
		change[0].Before = adminconfig.StoredValue{Set: true, Value: st.body}

		return admin.ApplyGlobalChanges(ctx, change, actor)
	}

	// A chat that has no instructions of its own has no stored value to
	// compare; the editor then showed the global text.
	if st.source == adminconfig.PromptSourceChat {
		change[0].Before = adminconfig.StoredValue{Set: true, Value: st.body}
	}

	return admin.ApplyChatChanges(ctx, sc.chatID, change, actor)
}

func (p *promptPages) reset(w http.ResponseWriter, r *http.Request, sc promptScope, feature adminconfig.PromptFeature) {
	ctx := r.Context()
	admin := p.srv.deps.Admin

	var (
		err    error
		notice string
	)

	switch {
	case feature == instructionsFeature && sc.global():
		err = admin.ClearGlobalSetting(ctx, string(feature), adminID(r))
		notice = "Decision instructions cleared."
	case feature == instructionsFeature:
		err = admin.ClearChatOverride(ctx, sc.chatID, string(feature), adminID(r))
		notice = "Chat instructions removed — using the global ones."
	case sc.global():
		err = admin.RestoreBuiltinGlobalPrompt(ctx, feature, adminID(r))
		notice = "Built-in template restored."
	default:
		err = admin.ResetChatPrompt(ctx, feature, sc.chatID, adminID(r))
		notice = "Chat template removed — using the global template."
	}

	if err != nil {
		p.fail(w, r, "reset", sc, feature, err)

		return
	}

	p.srv.logger.Info("web prompt reset", "feature", string(feature), "chat_id", sc.chatID)
	p.srv.flash(r, Flash{Kind: "ok", Text: notice})
	http.Redirect(w, r, sc.path("/"+string(feature)), http.StatusSeeOther)
}
