package adminui

import (
	"context"
	"errors"
	"strconv"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// maxPickerProfiles bounds the custom profiles one picker lists: Telegram caps
// a keyboard's size, and the editor already carries the built-in options. The
// rest are assigned in the web admin; the editor says how many.
const maxPickerProfiles = 24

// ProfileChoice is one custom profile button of the profile picker. Index is
// the position in the picker's snapshot (ScreenState.Profiles): the callback
// carries the index, never the profile ID, and the press re-resolves it
// (#163, D19).
type ProfileChoice struct {
	Index int
	ID    adminconfig.InteractionProfile
	Name  string
}

// lookupProfile resolves a built-in or custom profile through the catalog.
func (c *Controller) lookupProfile(id adminconfig.InteractionProfile) (interactivity.Profile, bool) {
	if c.opts.Profiles == nil {
		return interactivity.ProfileByID(id)
	}

	return c.opts.Profiles.Lookup(id)
}

// profileEnablesParticipation reports whether making the profile the global
// default switches proactive participation on for the chats inheriting it
// (the scope confirmation's trigger). The built-in non-interactive profile and
// a custom one with both actions off do not; an unknown ID is left to the
// service to refuse.
func (c *Controller) profileEnablesParticipation(id adminconfig.InteractionProfile) bool {
	if profile, found := c.lookupProfile(id); found {
		return profile.Enabled
	}

	return id != adminconfig.ProfileNonInteractive
}

// allCustomProfileIDs lists the catalog's custom profiles by name.
func (c *Controller) allCustomProfileIDs() []adminconfig.InteractionProfile {
	if c.opts.Profiles == nil {
		return nil
	}

	var ids []adminconfig.InteractionProfile
	for _, profile := range c.opts.Profiles.List() {
		if adminconfig.IsCustomProfileID(profile.ID) {
			ids = append(ids, profile.ID)
		}
	}

	return ids
}

// customProfileIDs is the picker snapshot taken when the editor opens or
// refreshes: the catalog's custom profiles by name, up to maxPickerProfiles.
func (c *Controller) customProfileIDs() []adminconfig.InteractionProfile {
	ids := c.allCustomProfileIDs()
	if len(ids) > maxPickerProfiles {
		ids = ids[:maxPickerProfiles]
	}

	return ids
}

// refreshProfilePicker re-snapshots the picker of the field editor on screen.
func (c *Controller) refreshProfilePicker(s *Session) {
	if s.Screen.Kind == ScreenFieldEditor && adminconfig.IsProfileField(s.Screen.Field) {
		s.Screen.Profiles = c.customProfileIDs()
	}
}

// profileChoices resolves the snapshot into buttons. A profile deleted since
// the snapshot has no button; the remaining ones keep their snapshot indexes.
func (c *Controller) profileChoices(state ScreenState) (choices []ProfileChoice, omitted int) {
	if !adminconfig.IsProfileField(state.Field) {
		return nil, 0
	}

	for index, id := range state.Profiles {
		if profile, found := c.lookupProfile(id); found {
			choices = append(choices, ProfileChoice{Index: index, ID: id, Name: profile.DisplayName})
		}
	}

	return choices, max(0, len(c.allCustomProfileIDs())-len(state.Profiles))
}

// profileButtons renders the custom profile choices below the built-in
// options of a profile editor.
func (b screenBuilder) profileButtons(code string, choices []ProfileChoice, chosen func(string) bool) []ButtonRow {
	rows := make([]ButtonRow, 0, len(choices))
	for _, choice := range choices {
		label := boolMark(chosen(string(choice.ID))) + " " + truncateRunes(choice.Name, editorButtonRunes)
		rows = append(rows, ButtonRow{b.btn(label, VerbProfilePick, code, strconv.Itoa(choice.Index))})
	}

	return rows
}

// handleProfilePick assigns the custom profile at the pressed snapshot index.
// The index is re-resolved to an ID and checked against the current catalog:
// a profile deleted since the picker was drawn answers with a toast and a
// re-drawn picker instead of a write.
func (c *Controller) handleProfilePick(ctx context.Context, adminID int64, s *Session, action Action, fx *fx) error {
	if s.Screen.Kind != ScreenFieldEditor || len(action.Args) != 2 {
		return errInvalidArg
	}

	name, _, err := fieldFromArgs(s, action)
	if err != nil || name != s.Screen.Field || !adminconfig.IsProfileField(name) {
		return errInvalidArg
	}

	index, err := strconv.Atoi(action.Args[1])
	if err != nil || index < 0 || index >= len(s.Screen.Profiles) {
		return errInvalidArg
	}

	id := s.Screen.Profiles[index]
	if _, found := c.lookupProfile(id); !found {
		c.refreshProfilePicker(s)
		fx.answer = msgProfileGone
		s.MarkRerender()

		return nil
	}

	scope := scopeFromScreen(s)
	// The same scope confirmation as for any interactive profile.
	if scope == 0 && c.profileEnablesParticipation(id) {
		return c.beginGlobalProfileConfirmation(ctx, s, id)
	}

	if scope == 0 {
		err = c.service.SetGlobalSetting(ctx, name, string(id), adminID)
	} else {
		err = c.service.SetChatSetting(ctx, scope, name, string(id), adminID)
	}
	if errors.Is(err, adminconfig.ErrProfileNotFound) {
		// Deleted between the catalog check and the write: the same stale
		// path as a catalog miss.
		c.refreshProfilePicker(s)
		fx.answer = msgProfileGone
		s.MarkRerender()

		return nil
	}
	if err != nil {
		return err
	}

	c.refreshProfilePicker(s)
	s.setNotice(NoticeSuccess, "Saved.")
	s.MarkRerender()

	return nil
}
