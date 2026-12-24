package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"telegram-ollama-reply-bot/internal/stickers"
)

// StickerCatalog is what the sticker pages need from the sticker service. The
// actor ID is the signed-in administrator, for the audit trail.
type StickerCatalog interface {
	Sets() []stickers.SetSummary
	Status() stickers.Status
	SetView(name string) (stickers.SetView, bool)
	UpdateEntry(ctx context.Context, set, fileUniqueID string, edit stickers.EntryEdit, version string, actorID int64) (stickers.Entry, error)
}

// stickersPath is the set list; each set lives under it by its name, and each
// sticker under its set by its file unique ID.
const stickersPath = "/global/stickers"

// stickersPerPage is the page size of a set.
const stickersPerPage = 50

// The state filter values of a set, which are also the states of a sticker.
const (
	stickerAll        = "all"
	stickerActive     = "active"
	stickerIncomplete = "incomplete"
	stickerDisabled   = "disabled"
	stickerMissing    = "missing"
	// stickerSetOff is a sticker that is ready but whose set is disabled; no
	// filter value selects it.
	stickerSetOff = "set-off"
)

var stickerFilters = []struct{ Value, Label string }{
	{stickerAll, "All"},
	{stickerActive, "Active"},
	{stickerIncomplete, "Incomplete"},
	{stickerDisabled, "Disabled"},
	{stickerMissing, "Not in Telegram"},
}

// stickerStateOf is the state of an entry, in the order the set counts use,
// with the label and pill class it is shown with.
func stickerStateOf(e stickers.Entry, setEnabled bool) (state, label, class string) {
	switch {
	case !e.Available:
		return stickerMissing, "Not in Telegram", "pill--error"
	case !e.Complete():
		return stickerIncomplete, "Incomplete", "pill--warn"
	case !e.Enabled:
		return stickerDisabled, "Disabled", "pill--off"
	case !setEnabled:
		return stickerSetOff, "Set disabled", "pill--off"
	default:
		return stickerActive, "Active", "pill--ok"
	}
}

// stickerPosition is where in a set's list a sticker was opened from, so that
// saving and Cancel lead back there.
type stickerPosition struct {
	state string
	page  int
}

// stickerPositionOf reads the position from the query or the form; a value
// that is not one of the list's own falls back to the default.
func stickerPositionOf(get func(string) string) stickerPosition {
	pos := stickerPosition{state: stickerAll, page: max(1, atoiOr(get("page"), 1))}
	for _, f := range stickerFilters {
		if get("state") == f.Value {
			pos.state = f.Value
		}
	}

	return pos
}

// query is the position as a query string, empty at the defaults.
func (p stickerPosition) query() string {
	v := url.Values{}
	if p.state != stickerAll {
		v.Set("state", p.state)
	}
	if p.page > 1 {
		v.Set("page", strconv.Itoa(p.page))
	}
	if enc := v.Encode(); enc != "" {
		return "?" + enc
	}

	return ""
}

func stickerSetHref(set string) string { return stickersPath + "/" + url.PathEscape(set) }

func stickerHref(set, fileUniqueID string) string {
	return stickerSetHref(set) + "/" + url.PathEscape(fileUniqueID)
}

func (s *Server) registerStickerRoutes() {
	s.handle("GET "+stickersPath, s.stickerList)
	s.handle("GET "+stickersPath+"/{set}", s.stickerSet)
	s.handle("GET "+stickersPath+"/{set}/{sticker}", s.stickerEdit)
	s.handle("POST "+stickersPath+"/{set}/{sticker}", s.stickerSave)
}

// stickerNotFound never echoes what was asked for.
func (s *Server) stickerNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such sticker set or sticker.")
}

// stickersOff reports (and answers) that no sticker catalog is wired.
func (s *Server) stickersOff(w http.ResponseWriter, r *http.Request) bool {
	if s.deps.Stickers != nil {
		return false
	}
	s.stickerNotFound(w, r)

	return true
}

type stickerListData struct {
	Status stickers.Status
	Rows   []stickerSetRow
}

type stickerSetRow struct {
	stickers.SetSummary

	Href string
}

func (s *Server) stickerList(w http.ResponseWriter, r *http.Request) {
	if s.stickersOff(w, r) {
		return
	}

	data := stickerListData{Status: s.deps.Stickers.Status()}
	for _, sum := range s.deps.Stickers.Sets() {
		data.Rows = append(data.Rows, stickerSetRow{SetSummary: sum, Href: stickerSetHref(sum.Name)})
	}
	s.page(w, r, "stickers", data)
}

type stickerSetData struct {
	Title, Name string
	Enabled     bool
	TelegramURL string
	Synced      string
	Action      string
	Filters     []scheduleOption
	Filtered    bool
	Rows        []stickerRow
	// Total is the number of stickers matching the filter.
	Total, Page, Pages int
	PrevHref, NextHref string
}

type stickerRow struct {
	Number               int
	Emoji                string
	ID, Description      string
	Tags                 []string
	State, StateClass    string
	Href                 string
	Link, LinkAccessible string
}

func telegramSetURL(set string) string { return "https://t.me/addstickers/" + url.PathEscape(set) }

func (s *Server) stickerSet(w http.ResponseWriter, r *http.Request) {
	if s.stickersOff(w, r) {
		return
	}

	view, ok := s.deps.Stickers.SetView(r.PathValue("set"))
	if !ok {
		s.stickerNotFound(w, r)

		return
	}

	name := view.Summary.Name
	pos := stickerPositionOf(r.URL.Query().Get)
	matching := view.Entries
	if pos.state != stickerAll {
		matching = slices.DeleteFunc(slices.Clone(view.Entries), func(e stickers.Entry) bool {
			state, _, _ := stickerStateOf(e, view.Summary.Enabled)

			return state != pos.state
		})
	}

	data := stickerSetData{
		Title: view.Summary.Title, Name: name, Enabled: view.Summary.Enabled, TelegramURL: telegramSetURL(name),
		Synced: view.SyncedAt.UTC().Format(scheduleTimeFmt) + " UTC", Action: stickerSetHref(name),
		Filtered: pos.state != stickerAll, Total: len(matching),
		Pages: max(1, (len(matching)+stickersPerPage-1)/stickersPerPage),
	}
	for _, f := range stickerFilters {
		data.Filters = append(data.Filters, scheduleOption{Value: f.Value, Label: f.Label, Selected: f.Value == pos.state})
	}

	pos.page = min(pos.page, data.Pages)
	data.Page = pos.page
	if pos.page > 1 {
		data.PrevHref = data.Action + stickerPosition{pos.state, pos.page - 1}.query()
	}
	if pos.page < data.Pages {
		data.NextHref = data.Action + stickerPosition{pos.state, pos.page + 1}.query()
	}

	start := (pos.page - 1) * stickersPerPage
	for _, e := range matching[start:min(start+stickersPerPage, len(matching))] {
		_, label, class := stickerStateOf(e, view.Summary.Enabled)
		// A sticker no longer in Telegram opens read-only.
		action := "Edit"
		if !e.Available {
			action = "View"
		}
		data.Rows = append(data.Rows, stickerRow{
			Number: e.Position, Emoji: e.Emoji, ID: e.SemanticID, Description: e.Description, Tags: e.Tags,
			State: label, StateClass: class, Href: stickerHref(name, e.FileUniqueID) + pos.query(),
			Link: action, LinkAccessible: action + " sticker " + strconv.Itoa(e.Position),
		})
	}

	s.page(w, r, "sticker_set", data)
}

// stickerForm is the editor's input, kept as typed.
type stickerForm struct {
	SemanticID, Description, Tags string
	Enabled                       bool
}

func stickerFormOf(e stickers.Entry) stickerForm {
	return stickerForm{SemanticID: e.SemanticID, Description: e.Description, Tags: strings.Join(e.Tags, ", "), Enabled: e.Enabled}
}

// edit is the form as an edit of current. The tags input is split at commas,
// except that an untouched one keeps the stored tags: a tag imported from YAML
// may itself hold a comma.
func (f stickerForm) edit(current stickers.Entry) stickers.EntryEdit {
	tags := current.Tags
	if f.Tags != stickerFormOf(current).Tags {
		tags = nil
		for _, tag := range strings.Split(f.Tags, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				tags = append(tags, tag)
			}
		}
	}

	return stickers.EntryEdit{SemanticID: f.SemanticID, Description: f.Description, Tags: tags, Enabled: f.Enabled}
}

type stickerEditData struct {
	SetTitle, SetName  string
	TelegramURL        string
	Number             int
	Emoji              string
	State, StateClass  string
	Missing            bool
	Form               stickerForm
	Version            string
	FilterState        string
	Page               int
	Action, Back       string
	Notice             string
	Errors             []string
	MaxDescription     int
	MaxTags, MaxTagLen int
}

// stickerTarget is the sticker a request addresses, as it is now.
type stickerTarget struct {
	set   stickers.SetView
	entry stickers.Entry
}

// resolveSticker finds the set and sticker named in the URL. ok is false once
// the response has been written.
func (s *Server) resolveSticker(w http.ResponseWriter, r *http.Request) (stickerTarget, bool) {
	view, ok := s.deps.Stickers.SetView(r.PathValue("set"))
	if ok {
		id := r.PathValue("sticker")
		if i := slices.IndexFunc(view.Entries, func(e stickers.Entry) bool { return e.FileUniqueID == id }); i >= 0 {
			return stickerTarget{set: view, entry: view.Entries[i]}, true
		}
	}
	s.stickerNotFound(w, r)

	return stickerTarget{}, false
}

// stickerEditView is the editor of target with the given input and version.
func stickerEditView(target stickerTarget, pos stickerPosition, form stickerForm, version string) stickerEditData {
	set, e := target.set.Summary, target.entry
	_, label, class := stickerStateOf(e, set.Enabled)

	return stickerEditData{
		SetTitle: set.Title, SetName: set.Name, TelegramURL: telegramSetURL(set.Name),
		Number: e.Position, Emoji: e.Emoji, State: label, StateClass: class, Missing: !e.Available,
		Form: form, Version: version, FilterState: pos.state, Page: pos.page,
		Action: stickerHref(set.Name, e.FileUniqueID), Back: stickerSetHref(set.Name) + pos.query(),
		MaxDescription: stickers.MaxDescriptionRunes, MaxTags: stickers.MaxTags, MaxTagLen: stickers.MaxTagRunes,
	}
}

func (s *Server) stickerEdit(w http.ResponseWriter, r *http.Request) {
	if s.stickersOff(w, r) {
		return
	}
	target, ok := s.resolveSticker(w, r)
	if !ok {
		return
	}

	pos := stickerPositionOf(r.URL.Query().Get)
	s.page(w, r, "sticker_edit", stickerEditView(target, pos, stickerFormOf(target.entry), target.entry.Version()))
}

// stickerSave saves the editor form. Nothing is logged but the set name, the
// outcome and, for a failure, its cause, which holds no annotation or file ID.
func (s *Server) stickerSave(w http.ResponseWriter, r *http.Request) {
	if s.stickersOff(w, r) {
		return
	}
	target, ok := s.resolveSticker(w, r)
	if !ok {
		return
	}

	set := target.set.Summary.Name
	pos := stickerPositionOf(r.PostFormValue)
	form := stickerForm{
		SemanticID: r.PostFormValue("semantic_id"), Description: r.PostFormValue("description"),
		Tags: r.PostFormValue("tags"), Enabled: r.PostFormValue("enabled") == "1",
	}
	version := r.PostFormValue("version")

	saved, err := s.deps.Stickers.UpdateEntry(r.Context(), set, target.entry.FileUniqueID, form.edit(target.entry), version, adminID(r))

	var invalid *stickers.ValidationError

	switch {
	case err == nil:
		outcome, flash := "saved", Flash{Kind: "ok", Text: "Sticker saved."}
		if saved.Version() == version {
			outcome, flash = "unchanged", Flash{Kind: "warn", Text: "Nothing changed."}
		}
		s.logger.Info("web sticker edit", "set", set, "outcome", outcome)
		s.flash(r, flash)
		http.Redirect(w, r, stickerSetHref(set)+pos.query(), http.StatusSeeOther)
	case errors.As(err, &invalid):
		data := stickerEditView(target, pos, form, version)
		// The service words a malformed ID as its regular expression.
		idErr := stickers.ValidateSemanticID(strings.TrimSpace(form.SemanticID))
		for _, issue := range invalid.Issues {
			if idErr != nil && issue == idErr.Error() {
				issue = semanticIDIssue
			}
			data.Errors = append(data.Errors, sentence(issue))
		}
		s.stickerRefused(w, r, set, "invalid", http.StatusUnprocessableEntity, data)
	case errors.Is(err, stickers.ErrBusy):
		data := stickerEditView(target, pos, form, version)
		data.Notice = "The sticker was not saved: another sticker catalog operation is running. Try again in a moment."
		s.stickerRefused(w, r, set, "busy", http.StatusConflict, data)
	case errors.Is(err, stickers.ErrConflict), errors.Is(err, stickers.ErrStickerUnavailable):
		outcome := "conflict"
		current, ok := s.resolveSticker(w, r)
		if !ok {
			return
		}
		data := stickerEditView(current, pos, stickerFormOf(current.entry), current.entry.Version())
		data.Notice = "This sticker was changed after you opened it, so your edits were not saved. The form now shows the saved values; make your changes again."
		if errors.Is(err, stickers.ErrStickerUnavailable) {
			outcome = "unavailable"
			data.Notice = "Your edits were not saved: this sticker is no longer in Telegram."
		}
		s.stickerRefused(w, r, set, outcome, http.StatusConflict, data)
	case errors.Is(err, stickers.ErrUnknownSet), errors.Is(err, stickers.ErrUnknownSticker):
		s.stickerNotFound(w, r)
	default:
		s.logger.Error("web sticker edit", "set", set, "outcome", "failed", "error", err)
		s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. The bot's log has the details.")
	}
}

func (s *Server) stickerRefused(w http.ResponseWriter, r *http.Request, set, outcome string, status int, data stickerEditData) {
	s.logger.Info("web sticker edit", "set", set, "outcome", outcome)
	s.pageStatus(w, r, status, "sticker_edit", data)
}

const semanticIDIssue = "the semantic ID needs 3 to 48 characters: lowercase letters, digits and underscores, starting with a letter"

// sentence words a validation issue for the page.
func sentence(text string) string {
	if text == "" {
		return text
	}
	runes := []rune(text)
	runes[0] = unicode.ToUpper(runes[0])

	return string(runes) + "."
}
