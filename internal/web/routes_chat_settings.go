package web

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// chatSettingsPage is the data of chat_settings.html: the shared settings
// form in chat scope.
type chatSettingsPage struct {
	Name        string
	ChatHref    string
	PromptsHref string
	Form        settingsPageData
}

// chatReviewPage is the data of chat_review.html.
type chatReviewPage struct {
	Name     string
	ChatHref string
	Review   reviewPageData
}

// chatFieldValues is the state of every chat field: the effective value, and
// the override the page is rendered from (Before.Set is "the chat has its
// own"). Inherited is what the field shows when it has none.
func chatFieldValues(view adminconfig.EffectiveChatConfig) map[string]fieldView {
	values := make(map[string]fieldView, len(view.Fields))

	for _, f := range view.Fields {
		before := adminconfig.StoredValue{}
		if f.Overridden {
			before = adminconfig.StoredValue{Set: true, Value: f.Effective}
		}

		values[f.Spec.Name] = fieldView{
			Spec:       f.Spec,
			Value:      f.Effective,
			Display:    adminconfig.DisplayValue(f.Spec, f.Effective),
			Before:     before,
			Overridden: f.Overridden,
			Inherited:  adminconfig.DisplayValue(f.Spec, f.GlobalValue),
		}
	}

	return values
}

// chatForm loads the chat's settings and lays the form out from them.
func (s *Server) chatForm(r *http.Request, chatID int64) (chatInfo, adminconfig.EffectiveChatConfig, []sectionView, error) {
	ctx := r.Context()

	info, err := s.lookupChat(ctx, chatID)
	if err != nil {
		return chatInfo{}, adminconfig.EffectiveChatConfig{}, nil, err
	}

	global, err := s.deps.Admin.Store().GetGlobalSettings(ctx)
	if err != nil {
		return chatInfo{}, adminconfig.EffectiveChatConfig{}, nil, fmt.Errorf("load global settings: %w", err)
	}

	view, err := s.deps.Admin.EffectiveChatConfig(ctx, chatID)
	if err != nil {
		return chatInfo{}, adminconfig.EffectiveChatConfig{}, nil, fmt.Errorf("load chat settings: %w", err)
	}

	return info, view, buildSections(false, chatFieldValues(view), global, s.deps.Deployment), nil
}

func settingsBase(chatID int64) string { return chatHref(chatID, "/settings") }

func (s *Server) handleChatSettings(w http.ResponseWriter, r *http.Request, chatID int64) {
	info, _, sections, err := s.chatForm(r, chatID)
	if err != nil {
		s.chatFailed(w, r, "settings", err)

		return
	}

	s.renderChatSettings(w, r, info, sections)
}

func (s *Server) renderChatSettings(w http.ResponseWriter, r *http.Request, info chatInfo, sections []sectionView) {
	s.attachModelChoices(r.Context(), sections)
	s.page(w, r, "chat_settings", chatSettingsPage{
		Name:        info.Name,
		ChatHref:    chatHref(info.ID, ""),
		PromptsHref: chatHref(info.ID, "/prompts"),
		Form: settingsPageData{
			CSRF:       csrfToken(r),
			Intro:      "Each setting is inherited from the global value or overridden for this chat. Tick \"Use the global value\" (or empty a text) to remove an override. Changes are collected here and applied together after a review.",
			Sections:   sections,
			ReviewURL:  settingsBase(info.ID) + "/review",
			ErrorCount: errorCount(sections),
		},
	})
}

func (s *Server) chatFormMalformed(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusBadRequest, "Form out of date", "The form does not match this page. Reload the settings and try again.")
}

// handleChatEdit returns from the review to the form, with the changes in it.
func (s *Server) handleChatEdit(w http.ResponseWriter, r *http.Request, chatID int64) {
	info, _, sections, err := s.chatForm(r, chatID)
	if err != nil {
		s.chatFailed(w, r, "settings", err)

		return
	}

	overlaySubmitted(r, sections)
	s.renderChatSettings(w, r, info, sections)
}

func (s *Server) handleChatReview(w http.ResponseWriter, r *http.Request, chatID int64) {
	info, _, sections, err := s.chatForm(r, chatID)
	if err != nil {
		s.chatFailed(w, r, "settings", err)

		return
	}

	changes, err := parseChanges(r, sections, false)
	if err != nil {
		s.chatFormMalformed(w, r)

		return
	}

	if len(changes) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing changed: there is nothing to review."})
		http.Redirect(w, r, settingsBase(chatID), http.StatusSeeOther)

		return
	}

	failures := validateChanges(sections, changes)
	maps.Copy(failures, s.missingProfileFailures(r.Context(), changes))

	if len(failures) > 0 {
		overlaySubmitted(r, sections)
		markErrors(sections, failures)
		s.renderChatSettings(w, r, info, sections)

		return
	}

	s.renderChatReview(w, r, http.StatusOK, info, sections, changes, nil)
}

func (s *Server) handleChatSave(w http.ResponseWriter, r *http.Request, chatID int64) {
	info, _, sections, err := s.chatForm(r, chatID)
	if err != nil {
		s.chatFailed(w, r, "settings", err)

		return
	}

	changes, err := parseChanges(r, sections, false)
	if err != nil {
		s.chatFormMalformed(w, r)

		return
	}

	if len(changes) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing changed: nothing was saved."})
		http.Redirect(w, r, settingsBase(chatID), http.StatusSeeOther)

		return
	}

	if failures := validateChanges(sections, changes); len(failures) > 0 {
		overlaySubmitted(r, sections)
		markErrors(sections, failures)
		s.renderChatSettings(w, r, info, sections)

		return
	}

	err = s.deps.Admin.ApplyChatChanges(r.Context(), chatID, changes, adminID(r))

	var stale *adminconfig.StaleFieldsError

	var invalid adminconfig.FieldErrors

	switch {
	case err == nil:
		s.logger.Info("web chat settings saved", "chat_id", chatID, "fields", changedNames(changes))
		s.flash(r, Flash{Kind: "ok", Text: savedText(len(changes))})
		http.Redirect(w, r, settingsBase(chatID), http.StatusSeeOther)
	case errors.As(err, &stale):
		s.logger.Info("web chat settings save refused: changed meanwhile", "chat_id", chatID, "fields", stale.Fields)
		s.renderChatStaleReview(w, r, info, sections, changes, stale.Fields)
	case errors.As(err, &invalid):
		overlaySubmitted(r, sections)
		markErrors(sections, fieldErrorTexts(invalid))
		s.renderChatSettings(w, r, info, sections)
	default:
		s.chatFailed(w, r, "settings", err)
	}
}

// renderChatStaleReview shows the review again after a save found overrides
// changed meanwhile: those carry their current state as the baseline, so
// saving again replaces it knowingly. A change that has become a no-op drops
// out.
func (s *Server) renderChatStaleReview(w http.ResponseWriter, r *http.Request, info chatInfo, sections []sectionView, changes []adminconfig.SettingChange, staleFields []string) {
	_, current, _, err := s.chatForm(r, info.ID)
	if err != nil {
		s.chatFailed(w, r, "settings", err)

		return
	}

	now := chatFieldValues(current)
	kept := make([]adminconfig.SettingChange, 0, len(changes))

	for _, change := range changes {
		if slices.Contains(staleFields, change.Field) {
			change.Before = now[change.Field].Before
			if !chatChangeAlters(sections, change) {
				continue
			}
		}

		kept = append(kept, change)
	}

	if len(kept) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Someone else already set those values: nothing is left to save."})
		http.Redirect(w, r, settingsBase(info.ID), http.StatusSeeOther)

		return
	}

	s.renderChatReview(w, r, http.StatusConflict, info, sections, kept, staleFields)
}

// chatChangeAlters reports whether applying the change to its baseline would
// alter the chat's stored state: clearing needs an override to remove, and
// setting a value needs either no override yet (an override equal to the
// global value is still an override) or a different one.
func chatChangeAlters(sections []sectionView, change adminconfig.SettingChange) bool {
	if change.Clear {
		return change.Before.Set
	}

	if !change.Before.Set {
		return true
	}

	for _, f := range fieldsOf(sections) {
		if f.Spec.Name == change.Field {
			return canonical(f.Spec, change.Value) != change.Before.Value
		}
	}

	return true
}

func (s *Server) renderChatReview(w http.ResponseWriter, r *http.Request, status int, info chatInfo, sections []sectionView, changes []adminconfig.SettingChange, staleFields []string) {
	items := reviewItems(r, sections, changes, staleFields)

	stale := 0

	for _, it := range items {
		if it.Stale {
			stale++
		}
	}

	s.pageStatus(w, r, status, "chat_review", chatReviewPage{
		Name:     info.Name,
		ChatHref: chatHref(info.ID, ""),
		Review: reviewPageData{
			CSRF:       csrfToken(r),
			Items:      items,
			SaveURL:    settingsBase(info.ID) + "/save",
			EditURL:    settingsBase(info.ID) + "/edit",
			CancelURL:  settingsBase(info.ID),
			StaleCount: stale,
		},
	})
}
