package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// profilesPath is the profile list; each profile lives under it by its ID.
const profilesPath = "/global/profiles"

func profileHref(id adminconfig.InteractionProfile, rest string) string {
	return profilesPath + "/" + url.PathEscape(string(id)) + rest
}

func (s *Server) registerProfileRoutes() {
	s.handle("GET "+profilesPath, s.profileList)
	s.handle("POST "+profilesPath, s.profileCopy)
	s.handle("GET "+profilesPath+"/{id}", s.profileEdit)
	s.handle("POST "+profilesPath+"/{id}", s.profileSave)
	s.handle("GET "+profilesPath+"/{id}/delete", s.profileDeleteConfirm)
	s.handle("POST "+profilesPath+"/{id}/delete", s.profileDelete)
}

// profilesOff reports (and answers) that the profile pages are not available:
// no catalog is wired.
func (s *Server) profilesOff(w http.ResponseWriter, r *http.Request) bool {
	if s.deps.Profiles != nil {
		return false
	}

	s.profileNotFound(w, r)

	return true
}

func (s *Server) profileNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such profile.")
}

// profileFailed logs an internal failure of a profile page and shows the error
// page. The log carries the profile's ID, never its content.
func (s *Server) profileFailed(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.logger.Error("web profile action failed", "action", action, "path", r.URL.Path, "error", err)
	s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. The bot's log has the details.")
}

// builtinRefused answers a write aimed at a built-in profile.
func (s *Server) builtinRefused(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "GET, HEAD")
	s.errorPage(w, r, http.StatusMethodNotAllowed, "Built-in profile", "Built-in profiles cannot be changed or deleted. Copy one to make a profile of your own.")
}

// profileTarget is the profile a request addresses: a built-in one or a
// stored custom one.
type profileTarget struct {
	id      adminconfig.InteractionProfile
	builtin interactivity.Profile
	custom  adminconfig.CustomProfile
	isBuilt bool
}

func (t profileTarget) name() string {
	if t.isBuilt {
		return t.builtin.DisplayName
	}

	return t.custom.Name
}

// resolveProfile finds the profile named in the URL. A built-in one is
// returned as such; for a write (write true) it is refused with 405 instead.
// ok is false once the response has been written.
func (s *Server) resolveProfile(w http.ResponseWriter, r *http.Request, write bool) (profileTarget, bool) {
	id := adminconfig.InteractionProfile(r.PathValue("id"))
	target := profileTarget{id: id}

	switch {
	case adminconfig.IsValidInteractionProfile(id):
		if write {
			s.builtinRefused(w, r)

			return target, false
		}

		profile, found := s.deps.Profiles.Lookup(id)
		if !found {
			s.profileNotFound(w, r)

			return target, false
		}

		target.builtin, target.isBuilt = profile, true

		return target, true
	case adminconfig.IsCustomProfileID(id):
		profile, found, err := s.deps.Admin.GetProfile(r.Context(), id)
		if err != nil {
			s.profileFailed(w, r, "read", err)

			return target, false
		}

		if !found {
			s.profileNotFound(w, r)

			return target, false
		}

		target.custom = profile

		return target, true
	default:
		s.profileNotFound(w, r)

		return target, false
	}
}

// profileUsageText says where a profile is used, by count: no chat is named.
func profileUsageText(usage adminconfig.ProfileUsage) string {
	var text string

	if usage.Global {
		text = "Global default"
	}

	if n := len(usage.ChatIDs); n > 0 {
		if text != "" {
			text += ", "
		}

		text += strconv.Itoa(n) + " chat"
		if n != 1 {
			text += "s"
		}
	}

	if text == "" {
		return "Not used"
	}

	return text
}

// profileRow is a profile of the list.
type profileRow struct {
	ID         string
	Name       string
	Custom     bool
	React      bool
	Reply      bool
	Thresholds string
	Used       string
	Href       string
}

// profileListData is the data of profiles.html.
type profileListData struct {
	Rows []profileRow
	// Error, CopyFrom and CopyName come back after a refused copy.
	Error    string
	CopyFrom string
	CopyName string
}

func thresholdText(on bool, v float64) string {
	if !on {
		return "off"
	}

	return formatCoefficient(v)
}

// profileRows lists the built-in profiles, then the stored custom ones by name.
func (s *Server) profileRows(ctx context.Context) ([]profileRow, error) {
	var rows []profileRow

	add := func(id adminconfig.InteractionProfile, name string, custom, react, reply bool, reactThr, replyThr float64) error {
		usage, err := s.deps.Admin.ProfileUsage(ctx, id)
		if err != nil {
			return err
		}

		rows = append(rows, profileRow{
			ID: string(id), Name: name, Custom: custom, React: react, Reply: reply,
			Thresholds: thresholdText(react, reactThr) + " / " + thresholdText(reply, replyThr),
			Used:       profileUsageText(usage), Href: profileHref(id, ""),
		})

		return nil
	}

	for _, p := range s.deps.Profiles.List() {
		if adminconfig.IsCustomProfileID(p.ID) {
			continue
		}

		if err := add(p.ID, p.DisplayName, false, p.AllowReact, p.AllowReply, p.ReactionThreshold, p.ReplyThreshold); err != nil {
			return nil, err
		}
	}

	custom, err := s.deps.Admin.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}

	for _, p := range custom {
		if err := add(p.ID, p.Name, true, p.AllowReact, p.AllowReply, p.ReactionThreshold, p.ReplyThreshold); err != nil {
			return nil, err
		}
	}

	return rows, nil
}

func (s *Server) profileList(w http.ResponseWriter, r *http.Request) {
	if s.profilesOff(w, r) {
		return
	}

	s.renderProfileList(w, r, http.StatusOK, profileListData{})
}

func (s *Server) renderProfileList(w http.ResponseWriter, r *http.Request, status int, data profileListData) {
	rows, err := s.profileRows(r.Context())
	if err != nil {
		s.profileFailed(w, r, "list", err)

		return
	}

	data.Rows = rows
	s.pageStatus(w, r, status, "profiles", data)
}

// profileCopy creates a custom profile from the coefficients of another.
func (s *Server) profileCopy(w http.ResponseWriter, r *http.Request) {
	if s.profilesOff(w, r) {
		return
	}

	from := adminconfig.InteractionProfile(r.PostFormValue("copy_from"))
	name := r.PostFormValue("name")

	created, err := s.deps.Admin.CreateProfile(r.Context(), from, name, adminID(r))
	if err != nil {
		var problem string

		switch {
		case errors.Is(err, adminconfig.ErrProfileNameTaken):
			problem = "That name is already used by another profile."
		case errors.Is(err, adminconfig.ErrInvalidProfile):
			problem = profileProblem(err)
		case errors.Is(err, adminconfig.ErrProfileNotFound):
			problem = "The profile to copy no longer exists."
		default:
			s.profileFailed(w, r, "copy", err)

			return
		}

		s.renderProfileList(w, r, http.StatusUnprocessableEntity,
			profileListData{Error: problem, CopyFrom: string(from), CopyName: name})

		return
	}

	s.logger.Info("web profile created", "profile_id", string(created.ID), "copied_from", string(from))
	s.flash(r, Flash{Kind: "ok", Text: "Profile " + quotedName(created.Name) + " created. Adjust its settings below."})
	http.Redirect(w, r, profileHref(created.ID, ""), http.StatusSeeOther)
}

// profileEditData is the data of profile_edit.html.
type profileEditData struct {
	ID string
	// Title is the profile's saved name; Name is what the name field holds.
	Title    string
	Name     string
	Custom   bool
	Revision int64
	// Notice is a warning above the form, Errors the problems of a refused
	// save.
	Notice string
	Errors []string

	AllowReact bool
	AllowReply bool
	Fields     []profileFieldView
	// Contribution is the contribution weight the relevance weight implies.
	Contribution string
	Bands        bandsView
	Used         string
	// Action is where the form posts; DeleteHref the confirmation page.
	Action     string
	DeleteHref string
}

type profileFieldView struct {
	Key   string
	Label string
	Help  string
	Value string
}

// editView builds the editor page for the form, with the stored profile as
// fallback for numbers that do not parse.
func (s *Server) editView(ctx context.Context, target profileTarget, stored adminconfig.CustomProfile, form profileForm) (profileEditData, error) {
	data := profileEditData{
		ID: string(target.id), Title: stored.Name, Name: form.Name, Custom: !target.isBuilt, Revision: stored.Revision,
		AllowReact: form.AllowReact, AllowReply: form.AllowReply,
		Contribution: form.contribution(stored.ContributionWeight),
		Action:       profileHref(target.id, ""), DeleteHref: profileHref(target.id, "/delete"),
	}

	for _, c := range profileCoefficients {
		data.Fields = append(data.Fields, profileFieldView{Key: c.Key, Label: c.Label, Help: c.Help, Value: form.Values[c.Key]})
	}

	data.Bands = bandsOf(form.AllowReact, form.AllowReply,
		form.number(keyReactionThreshold, stored.ReactionThreshold), form.number(keyReplyThreshold, stored.ReplyThreshold),
		data.Custom)

	usage, err := s.deps.Admin.ProfileUsage(ctx, target.id)
	if err != nil {
		return profileEditData{}, err
	}

	data.Used = profileUsageText(usage)

	return data, nil
}

// builtinForm is the read-only form of a built-in profile.
func builtinForm(p interactivity.Profile) (adminconfig.CustomProfile, profileForm) {
	stored := adminconfig.CustomProfile{
		ID: p.ID, Name: p.DisplayName, AllowReact: p.AllowReact, AllowReply: p.AllowReply,
		ReactionThreshold: p.ReactionThreshold, ReplyThreshold: p.ReplyThreshold,
		RelevanceWeight: p.RelevanceWeight, ContributionWeight: p.ContributionWeight,
		IntrusionPenalty: p.IntrusionPenalty, ReactionSuitabilityMin: p.ReactionSuitabilityMin,
		ReplySuitabilityMin: p.ReplySuitabilityMin, MaxIntrusion: p.MaxIntrusion,
	}

	return stored, formOfProfile(stored)
}

func (s *Server) profileEdit(w http.ResponseWriter, r *http.Request) {
	if s.profilesOff(w, r) {
		return
	}

	target, ok := s.resolveProfile(w, r, false)
	if !ok {
		return
	}

	stored, form := target.custom, formOfProfile(target.custom)
	if target.isBuilt {
		stored, form = builtinForm(target.builtin)
	}

	data, err := s.editView(r.Context(), target, stored, form)
	if err != nil {
		s.profileFailed(w, r, "edit", err)

		return
	}

	s.page(w, r, "profile_edit", data)
}

// profileSave saves the editor form. A refused form (422) keeps what was
// typed; a profile that changed meanwhile (409) is shown as it is now.
func (s *Server) profileSave(w http.ResponseWriter, r *http.Request) {
	if s.profilesOff(w, r) {
		return
	}

	target, ok := s.resolveProfile(w, r, true)
	if !ok {
		return
	}

	stored := target.custom
	form := readProfileForm(r.PostFormValue)

	revision, revErr := strconv.ParseInt(r.PostFormValue("revision"), 10, 64)
	if revErr != nil {
		s.profileStale(w, r, target)

		return
	}

	// A form from an older copy is stale whatever else is wrong with it: the
	// administrator must see what changed before correcting numbers.
	if revision != stored.Revision {
		s.profileStale(w, r, target)

		return
	}

	candidate, problems := form.apply(stored)
	if len(problems) > 0 {
		s.profileRefused(w, r, target, form, revision, problems)

		return
	}

	updated, err := s.deps.Admin.UpdateProfile(r.Context(), candidate, revision, adminID(r))

	switch {
	case err == nil:
	case errors.Is(err, adminconfig.ErrProfileStale):
		s.profileStale(w, r, target)

		return
	case errors.Is(err, adminconfig.ErrProfileNotFound):
		s.profileNotFound(w, r)

		return
	case errors.Is(err, adminconfig.ErrProfileNameTaken):
		s.profileRefused(w, r, target, form, revision, []string{"That name is already used by another profile."})

		return
	case errors.Is(err, adminconfig.ErrInvalidProfile):
		s.profileRefused(w, r, target, form, revision, []string{profileProblem(err)})

		return
	default:
		s.profileFailed(w, r, "save", err)

		return
	}

	if updated.Revision == revision {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing changed."})
	} else {
		s.logger.Info("web profile saved", "profile_id", string(updated.ID))
		s.flash(r, Flash{Kind: "ok", Text: "Profile saved."})
	}

	http.Redirect(w, r, profileHref(updated.ID, ""), http.StatusSeeOther)
}

// profileRefused re-renders the editor with the submitted input and the
// reasons it was not saved (422).
func (s *Server) profileRefused(w http.ResponseWriter, r *http.Request, target profileTarget, form profileForm, postedRevision int64, problems []string) {
	stored, found, err := s.deps.Admin.GetProfile(r.Context(), target.id)
	if err != nil {
		s.profileFailed(w, r, "save", err)

		return
	}

	if !found {
		s.profileNotFound(w, r)

		return
	}

	data, err := s.editView(r.Context(), target, stored, form)
	if err != nil {
		s.profileFailed(w, r, "save", err)

		return
	}

	// The form keeps the revision it was opened from, never the stored one:
	// resubmitting it must still be checked against what it was based on.
	data.Revision = postedRevision
	data.Errors = problems
	s.pageStatus(w, r, http.StatusUnprocessableEntity, "profile_edit", data)
}

// profileStale shows the profile as it is now after a save made from an older
// copy (409): nothing was written.
func (s *Server) profileStale(w http.ResponseWriter, r *http.Request, target profileTarget) {
	current, found, err := s.deps.Admin.GetProfile(r.Context(), target.id)
	if err != nil {
		s.profileFailed(w, r, "save", err)

		return
	}

	if !found {
		s.profileNotFound(w, r)

		return
	}

	data, err := s.editView(r.Context(), target, current, formOfProfile(current))
	if err != nil {
		s.profileFailed(w, r, "save", err)

		return
	}

	data.Notice = "This profile was changed after you opened it, so your edits were not saved. The form now shows the saved values; make your changes again."
	s.pageStatus(w, r, http.StatusConflict, "profile_edit", data)
}

// profileInUseData is the data of profile_in_use.html.
type profileInUseData struct {
	Name       string
	EditHref   string
	Global     bool
	Chats      []profileUserChat
	SettingsAt string
}

type profileUserChat struct {
	Name string
	Href string
}

// profileInUse is the 409 page of a delete refused because settings use the
// profile. Chats are named from the catalog; a private chat is only "Private
// chat", never named, linked or numbered.
func (s *Server) profileInUse(w http.ResponseWriter, r *http.Request, target profileTarget, usage adminconfig.ProfileUsage) {
	names, err := s.scheduleNames(r.Context())
	if err != nil {
		s.profileFailed(w, r, "delete", err)

		return
	}

	data := profileInUseData{Name: target.name(), EditHref: profileHref(target.id, ""), Global: usage.Global, SettingsAt: "/global/settings"}

	for _, id := range usage.ChatIDs {
		name, href := names.chat(id)
		data.Chats = append(data.Chats, profileUserChat{Name: name, Href: href})
	}

	s.pageStatus(w, r, http.StatusConflict, "profile_in_use", data)
}

func (s *Server) profileDeleteConfirm(w http.ResponseWriter, r *http.Request) {
	if s.profilesOff(w, r) {
		return
	}

	target, ok := s.resolveProfile(w, r, false)
	if !ok {
		return
	}

	// There is no delete page for a built-in profile.
	if target.isBuilt {
		s.profileNotFound(w, r)

		return
	}

	usage, err := s.deps.Admin.ProfileUsage(r.Context(), target.id)
	if err != nil {
		s.profileFailed(w, r, "delete", err)

		return
	}

	if usage.Global || len(usage.ChatIDs) > 0 {
		s.profileInUse(w, r, target, usage)

		return
	}

	s.page(w, r, "confirm", confirmData{
		Heading: "Delete the profile " + quotedName(target.name()) + "?",
		Lines:   []string{"The profile is not used by the global default or by any chat. This cannot be undone."},
		Action:  profileHref(target.id, "/delete"),
		Button:  "Delete profile",
		Danger:  true,
		Cancel:  profileHref(target.id, ""),
	})
}

func (s *Server) profileDelete(w http.ResponseWriter, r *http.Request) {
	if s.profilesOff(w, r) {
		return
	}

	target, ok := s.resolveProfile(w, r, true)
	if !ok {
		return
	}

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		http.Redirect(w, r, profileHref(target.id, "/delete"), http.StatusSeeOther)

		return
	}

	err := s.deps.Admin.DeleteProfile(r.Context(), target.id, adminID(r))

	var referenced adminconfig.ErrProfileReferenced

	switch {
	case err == nil:
	case errors.As(err, &referenced):
		s.profileInUse(w, r, target, adminconfig.ProfileUsage(referenced))

		return
	case errors.Is(err, adminconfig.ErrProfileNotFound):
		s.profileNotFound(w, r)

		return
	default:
		s.profileFailed(w, r, "delete", err)

		return
	}

	s.logger.Info("web profile deleted", "profile_id", string(target.id))
	s.flash(r, Flash{Kind: "ok", Text: "Profile " + quotedName(target.name()) + " deleted."})
	http.Redirect(w, r, profilesPath, http.StatusSeeOther)
}
