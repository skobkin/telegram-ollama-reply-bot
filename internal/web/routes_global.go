package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// modelListTimeout bounds the backends' answers for the model suggestions of
// one page: a slow backend costs the page that long at most, never more.
const modelListTimeout = 5 * time.Second

// settingsPageData is what the settings form template renders. The chat
// settings page fills the same struct with its own URLs.
type settingsPageData struct {
	CSRF string
	// Intro is a sentence under the heading.
	Intro    string
	Sections []sectionView
	// ReviewURL receives the form.
	ReviewURL string
	// ErrorCount is the number of fields with a validation error.
	ErrorCount int
}

// reviewItem is one change on the review page, with the hidden fields that
// carry it to the save.
type reviewItem struct {
	Name, Label, Anchor string
	Old, New            string
	// Cleared marks a change that unsets the value (global) or returns to the
	// global value (chat).
	Cleared bool
	// Stale marks a field someone else changed after the form was rendered:
	// Old is its value now.
	Stale bool
	// Value, Clear, Before and Orig are posted back by the save.
	Value  string
	Clear  bool
	Before adminconfig.StoredValue
	Orig   string
}

// reviewPageData is what the review template renders.
type reviewPageData struct {
	CSRF  string
	Items []reviewItem
	// Notes are confirmations that carry over from the Telegram menu.
	Notes []string
	// SaveURL saves the changes, EditURL returns to the form with them.
	SaveURL, EditURL string
	// CancelURL is where "discard" leads.
	CancelURL string
	// StaleCount is the number of items marked Stale.
	StaleCount int
}

func (s *Server) registerGlobalRoutes() {
	s.handle("GET /global/settings", s.handleGlobalSettings)
	s.handle("POST /global/settings/review", s.handleGlobalReview)
	s.handle("POST /global/settings/edit", s.handleGlobalEdit)
	s.handle("POST /global/settings/save", s.handleGlobalSave)
}

// globalForm loads the global settings and lays the form out from them.
func (s *Server) globalForm(ctx context.Context) (adminconfig.GlobalSettings, []sectionView, error) {
	settings, err := s.deps.Admin.Store().GetGlobalSettings(ctx)
	if err != nil {
		return adminconfig.GlobalSettings{}, nil, fmt.Errorf("load global settings: %w", err)
	}

	return settings, buildSections(true, globalFieldValues(settings), settings, s.deps.Deployment), nil
}

func (s *Server) settingsFailed(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("web settings failed", "path", r.URL.Path, "error", err)
	s.errorPage(w, r, http.StatusInternalServerError, "Settings unavailable", "The settings could not be read or saved. Try again, and check the logs if it persists.")
}

func (s *Server) handleGlobalSettings(w http.ResponseWriter, r *http.Request) {
	_, sections, err := s.globalForm(r.Context())
	if err != nil {
		s.settingsFailed(w, r, err)

		return
	}

	s.renderGlobalSettings(w, r, sections)
}

func (s *Server) renderGlobalSettings(w http.ResponseWriter, r *http.Request, sections []sectionView) {
	s.attachModelChoices(r.Context(), sections)
	s.page(w, r, "settings", settingsPageData{
		CSRF:       csrfToken(r),
		Intro:      "Changes are collected here and applied together after a review.",
		Sections:   sections,
		ReviewURL:  "/global/settings/review",
		ErrorCount: errorCount(sections),
	})
}

func errorCount(sections []sectionView) int {
	count := 0

	for _, f := range fieldsOf(sections) {
		if f.Error != "" {
			count++
		}
	}

	return count
}

// handleGlobalEdit returns from the review to the form, with the changes in
// it.
func (s *Server) handleGlobalEdit(w http.ResponseWriter, r *http.Request) {
	_, sections, err := s.globalForm(r.Context())
	if err != nil {
		s.settingsFailed(w, r, err)

		return
	}

	overlaySubmitted(r, sections)
	s.renderGlobalSettings(w, r, sections)
}

func (s *Server) handleGlobalReview(w http.ResponseWriter, r *http.Request) {
	settings, sections, err := s.globalForm(r.Context())
	if err != nil {
		s.settingsFailed(w, r, err)

		return
	}

	changes, err := parseChanges(r, sections, true)
	if err != nil {
		s.errorPage(w, r, http.StatusBadRequest, "Form out of date", "The form does not match this page. Reload the settings and try again.")

		return
	}

	if len(changes) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing changed: there is nothing to review."})
		http.Redirect(w, r, "/global/settings", http.StatusSeeOther)

		return
	}

	failures := validateChanges(sections, changes)
	maps.Copy(failures, s.missingProfileFailures(r.Context(), changes))

	if len(failures) > 0 {
		overlaySubmitted(r, sections)
		markErrors(sections, failures)
		s.renderGlobalSettings(w, r, sections)

		return
	}

	s.renderReview(w, r, http.StatusOK, settings, sections, changes, nil)
}

// markErrors attaches validation messages to the fields.
func markErrors(sections []sectionView, failures map[string]string) {
	for _, f := range fieldsOf(sections) {
		f.Error = failures[f.Spec.Name]
	}
}

func (s *Server) handleGlobalSave(w http.ResponseWriter, r *http.Request) {
	_, sections, err := s.globalForm(r.Context())
	if err != nil {
		s.settingsFailed(w, r, err)

		return
	}

	changes, err := parseChanges(r, sections, true)
	if err != nil {
		s.errorPage(w, r, http.StatusBadRequest, "Form out of date", "The form does not match this page. Reload the settings and try again.")

		return
	}

	if len(changes) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing changed: nothing was saved."})
		http.Redirect(w, r, "/global/settings", http.StatusSeeOther)

		return
	}

	if failures := validateChanges(sections, changes); len(failures) > 0 {
		overlaySubmitted(r, sections)
		markErrors(sections, failures)
		s.renderGlobalSettings(w, r, sections)

		return
	}

	err = s.deps.Admin.ApplyGlobalChanges(r.Context(), changes, adminID(r))

	var stale *adminconfig.StaleFieldsError

	var invalid adminconfig.FieldErrors

	switch {
	case err == nil:
		s.logger.Info("web global settings saved", "fields", changedNames(changes))
		s.flash(r, Flash{Kind: "ok", Text: savedText(len(changes))})
		http.Redirect(w, r, "/global/settings", http.StatusSeeOther)
	case errors.As(err, &stale):
		s.logger.Info("web global settings save refused: changed meanwhile", "fields", stale.Fields)
		s.renderStaleReview(w, r, sections, changes, stale.Fields)
	case errors.As(err, &invalid):
		overlaySubmitted(r, sections)
		markErrors(sections, fieldErrorTexts(invalid))
		s.renderGlobalSettings(w, r, sections)
	default:
		s.settingsFailed(w, r, err)
	}
}

func savedText(n int) string {
	if n == 1 {
		return "Saved 1 setting."
	}

	return fmt.Sprintf("Saved %d settings.", n)
}

func changedNames(changes []adminconfig.SettingChange) []string {
	names := make([]string, len(changes))
	for i, c := range changes {
		names[i] = c.Field
	}

	return names
}

func fieldErrorTexts(errs adminconfig.FieldErrors) map[string]string {
	texts := make(map[string]string, len(errs))
	for field, err := range errs {
		texts[field] = strings.TrimPrefix(err.Error(), "field "+field+": ")
	}

	return texts
}

// renderStaleReview is global-scope only: it ignores Before.Set and reads the
// current values with GlobalFieldValue. The chat settings page needs its own
// version (current chat overrides, Set included).
//
// It shows the review again after a save found fields changed
// meanwhile: those carry their current value as the baseline, so saving again
// replaces it knowingly. A change that has become a no-op drops out.
func (s *Server) renderStaleReview(w http.ResponseWriter, r *http.Request, sections []sectionView, changes []adminconfig.SettingChange, staleFields []string) {
	current, _, err := s.globalForm(r.Context())
	if err != nil {
		s.settingsFailed(w, r, err)

		return
	}

	kept := make([]adminconfig.SettingChange, 0, len(changes))

	for _, change := range changes {
		if slices.Contains(staleFields, change.Field) {
			change.Before = adminconfig.StoredValue{Set: true, Value: adminconfig.GlobalFieldValue(current, change.Field)}
			if !changeAlters(sections, change) {
				continue
			}
		}

		kept = append(kept, change)
	}

	if len(kept) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Someone else already set those values: nothing is left to save."})
		http.Redirect(w, r, "/global/settings", http.StatusSeeOther)

		return
	}

	s.renderReview(w, r, http.StatusConflict, current, sections, kept, staleFields)
}

// changeAlters reports whether applying the change to its baseline would
// alter the stored value. Global scope only (it ignores Before.Set); a chat
// version must also consider whether an override exists.
func changeAlters(sections []sectionView, change adminconfig.SettingChange) bool {
	if change.Clear {
		return change.Before.Value != ""
	}

	for _, f := range fieldsOf(sections) {
		if f.Spec.Name == change.Field {
			return canonical(f.Spec, change.Value) != change.Before.Value
		}
	}

	return true
}

func (s *Server) renderReview(w http.ResponseWriter, r *http.Request, status int, settings adminconfig.GlobalSettings, sections []sectionView, changes []adminconfig.SettingChange, staleFields []string) {
	items := reviewItems(r, sections, changes, staleFields)

	stale := 0

	for _, it := range items {
		if it.Stale {
			stale++
		}
	}

	s.pageStatus(w, r, status, "review", reviewPageData{
		CSRF:       csrfToken(r),
		Items:      items,
		Notes:      s.reviewNotes(r.Context(), changes, settings),
		SaveURL:    "/global/settings/save",
		EditURL:    "/global/settings/edit",
		CancelURL:  "/global/settings",
		StaleCount: stale,
	})
}

// reviewItems describes the changes old to new, in form order.
func reviewItems(r *http.Request, sections []sectionView, changes []adminconfig.SettingChange, staleFields []string) []reviewItem {
	byName := map[string]*fieldView{}
	for _, f := range fieldsOf(sections) {
		byName[f.Spec.Name] = f
	}

	items := make([]reviewItem, 0, len(changes))

	for _, change := range changes {
		f, ok := byName[change.Field]
		if !ok {
			continue
		}

		item := reviewItem{
			Name: change.Field, Label: f.Spec.Label, Anchor: f.Anchor(),
			Value: change.Value, Clear: change.Clear, Before: change.Before,
			Orig:    lastValue(r.PostForm[origPrefix+change.Field]),
			Stale:   slices.Contains(staleFields, change.Field),
			Cleared: change.Clear,
		}

		if change.Clear {
			// A clear carries no value of its own, but "Edit again" must show
			// the control as the admin left it: the inherit choice of a
			// tri-state, the value next to a ticked clear. Without it the
			// control would come back empty and the change would vanish.
			if input, posted := postedInput(r.PostForm, f); posted {
				item.Value = input
			}
		}

		item.Old = oldDisplay(*f, change.Before)
		item.New = newDisplay(*f, change)
		items = append(items, item)
	}

	return items
}

func oldDisplay(f fieldView, before adminconfig.StoredValue) string {
	if !f.Global && !before.Set {
		return "inherited (" + f.Inherited + ")"
	}

	return adminconfig.DisplayValue(f.Spec, before.Value)
}

func newDisplay(f fieldView, change adminconfig.SettingChange) string {
	switch {
	case change.Clear && f.Global:
		return adminconfig.DisplayValue(f.Spec, "")
	case change.Clear:
		return "global value (" + f.Inherited + ")"
	default:
		return adminconfig.DisplayValue(f.Spec, canonical(f.Spec, change.Value))
	}
}

// reviewNotes carries the Telegram menu's confirmations over: an interactive
// profile as the global default reaches every chat that inherits it.
func (s *Server) reviewNotes(ctx context.Context, changes []adminconfig.SettingChange, _ adminconfig.GlobalSettings) []string {
	var notes []string

	for _, change := range changes {
		if change.Field != "default_interaction_profile" || change.Clear {
			continue
		}

		profile := adminconfig.InteractionProfile(change.Value)
		if profile == adminconfig.ProfileNonInteractive || s.isInertCustomProfile(ctx, profile) {
			continue
		}

		count, err := s.deps.Admin.CountChatsInheritingProfile(ctx)
		if err != nil {
			s.logger.Warn("web could not count chats inheriting the profile", "error", err)
			notes = append(notes, fmt.Sprintf("%s becomes the global default interaction profile: chats without their own profile will participate proactively in ordinary conversations.", adminconfig.InteractionProfileLabel(profile)))

			continue
		}

		notes = append(notes, fmt.Sprintf(
			"%s becomes the global default interaction profile. %d chat(s) currently inherit the global profile and will participate proactively in ordinary conversations. Chats with their own profile override are unaffected.",
			adminconfig.InteractionProfileLabel(profile), count))
	}

	return notes
}

// missingProfileFailures refuses, per field, a custom interaction profile that
// no longer exists, so the review never describes a change the save would
// refuse. A profile that cannot be read is left to the save, which checks it
// again under the write lock.
func (s *Server) missingProfileFailures(ctx context.Context, changes []adminconfig.SettingChange) map[string]string {
	failures := map[string]string{}

	for _, change := range changes {
		profile := adminconfig.InteractionProfile(change.Value)
		if change.Clear || !adminconfig.IsProfileField(change.Field) || !adminconfig.IsCustomProfileID(profile) {
			continue
		}

		_, found, err := s.deps.Admin.GetProfile(ctx, profile)
		if err != nil {
			s.logger.Warn("web could not read the custom profile for the review", "error", err)

			continue
		}

		if !found {
			failures[change.Field] = "This profile no longer exists."
		}
	}

	return failures
}

// isInertCustomProfile reports whether the profile is a custom one with both
// actions off: like the built-in non-interactive profile it never takes part
// in a conversation, so choosing it needs no warning. A profile that cannot be
// read counts as active, so the warning is not lost.
func (s *Server) isInertCustomProfile(ctx context.Context, profile adminconfig.InteractionProfile) bool {
	if !adminconfig.IsCustomProfileID(profile) {
		return false
	}

	custom, found, err := s.deps.Admin.GetProfile(ctx, profile)
	if err != nil {
		s.logger.Warn("web could not read the custom profile for the review note", "error", err)

		return false
	}

	return found && !custom.AllowReact && !custom.AllowReply
}

// attachModelChoices turns the model fields into pickers over the models the
// backends list. A backend that fails (or no lister at all) costs the field
// its picker only: it stays a text input that says the list is unavailable.
func (s *Server) attachModelChoices(ctx context.Context, sections []sectionView) {
	if s.deps.Models == nil {
		return
	}

	var targets []*fieldView

	for _, f := range fieldsOf(sections) {
		if isModelField(f.Spec) {
			targets = append(targets, f)
		}
	}

	if len(targets) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, modelListTimeout)
	defer cancel()

	var wg sync.WaitGroup

	for _, f := range targets {
		wg.Add(1)

		go func() {
			defer wg.Done()

			models, err := s.deps.Models.ListModels(ctx, f.Spec.Name)
			if err != nil {
				s.logger.Debug("web model list unavailable", "field", f.Spec.Name, "error", err)

				return
			}

			f.Picker, f.Models = true, models
		}()
	}

	wg.Wait()
}
