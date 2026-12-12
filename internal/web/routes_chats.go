package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// chatsPerPage is the page size of the chat list.
const chatsPerPage = 25

// resetKind names the two chat resets, as in the Telegram menu: the settings
// overrides alone (prompts stay), or everything.
const (
	resetSettings = "settings"
	resetAll      = "all"
)

func (s *Server) registerChatRoutes() {
	s.handle("GET /chats", s.handleChatList)
	s.handle("GET /chats/overrides", s.handleOverrides)
	s.handle("GET /chats/{id}", s.forChat(s.handleChatHub))
	s.handle("GET /chats/{id}/settings", s.forChat(s.handleChatSettings))
	s.handle("POST /chats/{id}/settings/review", s.forChat(s.handleChatReview))
	s.handle("POST /chats/{id}/settings/edit", s.forChat(s.handleChatEdit))
	s.handle("POST /chats/{id}/settings/save", s.forChat(s.handleChatSave))
	s.handle("GET /chats/{id}/reset/{kind}", s.forChat(s.handleResetConfirm))
	s.handle("POST /chats/{id}/reset/{kind}", s.forChat(s.handleReset))
}

// chatHandler serves one chat; the chat id is already parsed.
type chatHandler func(w http.ResponseWriter, r *http.Request, chatID int64)

// forChat reads the chat from the URL with the rule the prompts pages use
// (the canonical text of a non-zero int64) and answers 404 for anything else.
// A chat the bot has not seen is fine: it shows as its id.
func (s *Server) forChat(h chatHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sc, ok := chatPromptScope(r)
		if !ok {
			s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such chat.")

			return
		}

		h(w, r, sc.chatID)
	}
}

// chatFailed logs an internal failure of a chat page and shows the error page.
func (s *Server) chatFailed(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.logger.Error("web chat action failed", "action", action, "path", r.URL.Path, "error", err)
	s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. The bot's log has the details.")
}

// chatInfo is what the pages show to name a chat: the catalog's title,
// display name or username (the same the Telegram menu shows), never message
// content or participants.
type chatInfo struct {
	ID    int64
	Name  string
	Type  string
	Known bool
}

// chatName is the catalog name of a chat: title, else display name, else
// @username, else its id.
func chatName(id int64, title, displayName, username string) string {
	switch {
	case title != "":
		return title
	case displayName != "":
		return displayName
	case username != "":
		return "@" + username
	default:
		return strconv.FormatInt(id, 10)
	}
}

func chatEntryName(entry adminconfig.ChatCatalogEntry) string {
	return chatName(entry.ChatID, entry.Title, entry.DisplayName, entry.Username)
}

// lookupChat names a chat from the catalog; one the bot has not seen is
// "chat <id>".
func (s *Server) lookupChat(ctx context.Context, id int64) (chatInfo, error) {
	chats, err := s.deps.Admin.ChatList(ctx)
	if err != nil {
		return chatInfo{}, fmt.Errorf("list chats: %w", err)
	}

	for _, chat := range chats {
		if chat.ChatID == id {
			return chatInfo{ID: id, Name: chatEntryName(chat), Type: chat.ChatType, Known: true}, nil
		}
	}

	return chatInfo{ID: id, Name: fmt.Sprintf("chat %d", id)}, nil
}

// accessLabel is the access state of a chat, worded as in the Telegram menu.
func accessLabel(policy adminconfig.AccessPolicy, allowlisted bool) string {
	switch {
	case policy == adminconfig.AccessPolicyAllowlist && allowlisted:
		return "allowlisted"
	case policy == adminconfig.AccessPolicyAllowlist:
		return "blocked (allowlist policy)"
	case allowlisted:
		return "allowlisted (policy already allows all)"
	default:
		return "allowed via allow_all (not allowlisted)"
	}
}

func chatHref(id int64, rest string) string { return fmt.Sprintf("/chats/%d%s", id, rest) }

// chatRow is one line of the chat list.
type chatRow struct {
	Href, Name, Type, Access string
	ID                       int64
	Allowlisted              bool
}

// chatListData is the data of chats.html.
type chatListData struct {
	Query, Type string
	Policy      string
	Rows        []chatRow
	Total       int
	Page, Pages int
	// Filtered marks a list narrowed by a search or a type.
	Filtered           bool
	PrevHref, NextHref string
}

func (s *Server) handleChatList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	filter, typeParam := adminconfig.ChatFilterAll, "all"

	switch adminconfig.ChatFilter(r.URL.Query().Get("type")) {
	case adminconfig.ChatFilterGroups:
		filter, typeParam = adminconfig.ChatFilterGroups, "groups"
	case adminconfig.ChatFilterPrivate:
		filter, typeParam = adminconfig.ChatFilterPrivate, "private"
	default:
	}

	pageNo, _ := strconv.Atoi(r.URL.Query().Get("page"))

	page, err := s.deps.Admin.QueryChats(ctx, adminconfig.ChatQuery{Filter: filter, Search: q, Page: pageNo, PerPage: chatsPerPage})
	if err != nil {
		s.chatFailed(w, r, "list", err)

		return
	}

	policy, err := s.deps.Admin.AccessPolicy(ctx)
	if err != nil {
		s.chatFailed(w, r, "list", err)

		return
	}

	listed, err := s.allowlistedSet(ctx)
	if err != nil {
		s.chatFailed(w, r, "list", err)

		return
	}

	data := chatListData{
		Query: q, Type: typeParam, Policy: string(policy), Total: page.Total, Page: page.Page, Pages: page.Pages,
		Filtered: q != "" || filter != adminconfig.ChatFilterAll,
	}

	for _, entry := range page.Entries {
		data.Rows = append(data.Rows, chatRow{
			ID: entry.ChatID, Href: chatHref(entry.ChatID, ""), Name: chatEntryName(entry), Type: entry.ChatType,
			Allowlisted: listed[entry.ChatID], Access: accessLabel(policy, listed[entry.ChatID]),
		})
	}

	link := func(n int) string {
		v := url.Values{"page": {strconv.Itoa(n)}}
		if q != "" {
			v.Set("q", q)
		}

		if typeParam != "all" {
			v.Set("type", typeParam)
		}

		return "/chats?" + v.Encode()
	}

	if page.Page > 1 {
		data.PrevHref = link(page.Page - 1)
	}

	if page.Page < page.Pages {
		data.NextHref = link(page.Page + 1)
	}

	s.page(w, r, "chats", data)
}

// allowlistedSet is the ids on the allowlist.
func (s *Server) allowlistedSet(ctx context.Context) (map[int64]bool, error) {
	entries, err := s.deps.Admin.Allowlist(ctx)
	if err != nil {
		return nil, fmt.Errorf("read allowlist: %w", err)
	}

	set := make(map[int64]bool, len(entries))
	for _, entry := range entries {
		set[entry.ChatID] = true
	}

	return set, nil
}

// chatOverrides lists what a chat has of its own: setting labels (those
// hidden in this deployment marked inactive; the decision instructions count
// as a prompt) and prompt labels.
func (s *Server) chatOverrides(ctx context.Context, chatID int64) (view adminconfig.EffectiveChatConfig, settings, prompts []string, err error) {
	global, err := s.deps.Admin.Store().GetGlobalSettings(ctx)
	if err != nil {
		return view, nil, nil, fmt.Errorf("load global settings: %w", err)
	}

	view, err = s.deps.Admin.EffectiveChatConfig(ctx, chatID)
	if err != nil {
		return view, nil, nil, fmt.Errorf("load chat settings: %w", err)
	}

	overview, err := s.deps.Admin.PromptOverview(ctx, chatID)
	if err != nil {
		return view, nil, nil, fmt.Errorf("load prompts: %w", err)
	}

	for _, status := range overview {
		if status.HasChatStored {
			prompts = append(prompts, adminconfig.PromptFeatureLabel(status.Feature))
		}
	}

	for _, f := range view.Fields {
		switch {
		case !f.Overridden:
		case f.Spec.Name == string(instructionsFeature):
			prompts = append(prompts, adminconfig.PromptFeatureLabel(instructionsFeature))
		case s.deps.Deployment.FieldHidden(f.Spec.Name, false, global):
			settings = append(settings, f.Spec.Label+" (inactive)")
		default:
			settings = append(settings, f.Spec.Label)
		}
	}

	return view, settings, prompts, nil
}

// chatHubData is the data of chat.html.
type chatHubData struct {
	chatInfo
	IDText                          string
	Access                          string
	Allowlisted                     bool
	Mode, Profile                   string
	ModeOverridden                  bool
	ProfileOverridden               bool
	MissingModel                    bool
	Warning                         string
	SettingOverrides                []string
	PromptOverrides                 []string
	SettingsHref, PromptsHref       string
	ResetSettingsHref, ResetAllHref string
	RemoveHref                      string
}

func (s *Server) handleChatHub(w http.ResponseWriter, r *http.Request, chatID int64) {
	ctx := r.Context()

	info, err := s.lookupChat(ctx, chatID)
	if err != nil {
		s.chatFailed(w, r, "hub", err)

		return
	}

	view, settings, prompts, err := s.chatOverrides(ctx, chatID)
	if err != nil {
		s.chatFailed(w, r, "hub", err)

		return
	}

	policy, err := s.deps.Admin.AccessPolicy(ctx)
	if err != nil {
		s.chatFailed(w, r, "hub", err)

		return
	}

	data := chatHubData{
		chatInfo: info, IDText: strconv.FormatInt(chatID, 10),
		Allowlisted: view.Allowlisted, Access: accessLabel(policy, view.Allowlisted),
		SettingOverrides: settings, PromptOverrides: prompts,
		SettingsHref: chatHref(chatID, "/settings"), PromptsHref: chatHref(chatID, "/prompts"),
		ResetSettingsHref: chatHref(chatID, "/reset/"+resetSettings), ResetAllHref: chatHref(chatID, "/reset/"+resetAll),
		RemoveHref: fmt.Sprintf("/access/remove/%d?return=chat", chatID),
	}

	var systemOne string

	for _, f := range view.Fields {
		switch f.Spec.Name {
		case "interactivity_mode":
			data.Mode, data.ModeOverridden = adminconfig.InteractivityModeLabel(adminconfig.InteractivityMode(f.Effective)), f.Overridden
		case "interaction_profile":
			profile := f.Effective
			if profile == "" {
				profile = string(adminconfig.ProfileNonInteractive)
			}

			data.Profile, data.ProfileOverridden = adminconfig.InteractionProfileLabel(adminconfig.InteractionProfile(profile)), f.Overridden
		case systemOneModelField:
			systemOne = f.Effective
		default:
		}
	}

	data.MissingModel = adminconfig.MissingDecisionModel(profileOf(view), systemOne)
	if data.MissingModel {
		data.Warning = adminconfig.WarningNoDecisionModel
	}

	s.page(w, r, "chat", data)
}

// systemOneModelField is the decision model setting.
const systemOneModelField = "systemone_model"

// profileOf is the chat's effective interaction profile, non-interactive when
// none is set.
func profileOf(view adminconfig.EffectiveChatConfig) string {
	for _, f := range view.Fields {
		if f.Spec.Name == "interaction_profile" && f.Effective != "" {
			return f.Effective
		}
	}

	return string(adminconfig.ProfileNonInteractive)
}

// confirmField is a hidden field of a confirmation form.
type confirmField struct{ Name, Value string }

// confirmData is the data of confirm.html, the one page behind every
// destructive step: a heading, what happens, and a form that posts the
// confirmation.
type confirmData struct {
	Heading string
	Lines   []string
	// Warning is a line shown as a warning.
	Warning string
	Action  string
	Fields  []confirmField
	Button  string
	Danger  bool
	Cancel  string
}

// resetLines describes a reset: what goes and what stays.
func resetLines(kind string, settings, prompts []string) (removed, kept []string) {
	if kind == resetAll {
		return append(append([]string(nil), settings...), prompts...), nil
	}

	return settings, prompts
}

func (s *Server) handleResetConfirm(w http.ResponseWriter, r *http.Request, chatID int64) {
	kind := r.PathValue("kind")
	if kind != resetSettings && kind != resetAll {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such reset.")

		return
	}

	ctx := r.Context()

	info, err := s.lookupChat(ctx, chatID)
	if err != nil {
		s.chatFailed(w, r, "reset", err)

		return
	}

	_, settings, prompts, err := s.chatOverrides(ctx, chatID)
	if err != nil {
		s.chatFailed(w, r, "reset", err)

		return
	}

	removed, kept := resetLines(kind, settings, prompts)
	if len(removed) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing to reset."})
		http.Redirect(w, r, chatHref(chatID, ""), http.StatusSeeOther)

		return
	}

	question := "Reset the settings of " + info.Name + " (keep prompts)?"
	if kind == resetAll {
		question = "Reset ALL settings and prompts of " + info.Name + "?"
	}

	lines := []string{question, "Removed: " + strings.Join(removed, ", ") + "."}
	if len(kept) > 0 {
		lines = append(lines, "Kept: "+strings.Join(kept, ", ")+".")
	}

	lines = append(lines, "The chat will use the global values instead. Access is not changed.")

	s.page(w, r, "confirm", confirmData{
		Heading: "Confirm reset",
		Lines:   lines,
		Action:  chatHref(chatID, "/reset/"+kind),
		Button:  "Reset",
		Danger:  true,
		Cancel:  chatHref(chatID, ""),
	})
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request, chatID int64) {
	kind := r.PathValue("kind")
	if kind != resetSettings && kind != resetAll {
		s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such reset.")

		return
	}

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		http.Redirect(w, r, chatHref(chatID, "/reset/"+kind), http.StatusSeeOther)

		return
	}

	ctx := r.Context()
	admin := s.deps.Admin

	_, settings, prompts, err := s.chatOverrides(ctx, chatID)
	if err != nil {
		s.chatFailed(w, r, "reset", err)

		return
	}

	if removed, _ := resetLines(kind, settings, prompts); len(removed) == 0 {
		s.flash(r, Flash{Kind: "warn", Text: "Nothing to reset."})
		http.Redirect(w, r, chatHref(chatID, ""), http.StatusSeeOther)

		return
	}

	flash := Flash{Kind: "ok", Text: "Setting overrides cleared — using global values. Prompts kept."}

	if kind == resetSettings {
		err = admin.ClearChatSettingsKeepingInstructions(ctx, chatID, adminID(r))
	} else {
		flash, err = s.resetChatEverything(ctx, chatID, adminID(r))
	}

	if err != nil {
		s.chatFailed(w, r, "reset", err)

		return
	}

	s.logger.Info("web chat reset", "chat_id", chatID, "kind", kind)
	s.flash(r, flash)
	http.Redirect(w, r, chatHref(chatID, ""), http.StatusSeeOther)
}

// resetChatEverything removes the setting overrides and then every chat prompt
// template, as the Telegram menu does. The settings go first, in one store
// operation; a later failure is reported as partial, never as nothing done.
func (s *Server) resetChatEverything(ctx context.Context, chatID, actor int64) (Flash, error) {
	admin := s.deps.Admin

	// Read before writing: failing here leaves the chat untouched.
	overview, err := admin.PromptOverview(ctx, chatID)
	if err != nil {
		return Flash{}, fmt.Errorf("read prompts: %w", err)
	}

	if err := admin.ClearAllChatOverrides(ctx, chatID, actor); err != nil {
		return Flash{}, fmt.Errorf("clear overrides: %w", err)
	}

	for _, status := range overview {
		if !status.HasChatStored {
			continue
		}

		if err := admin.ResetChatPrompt(ctx, status.Feature, chatID, actor); err != nil {
			s.logger.Error("web chat reset left a prompt behind", "chat_id", chatID, "feature", string(status.Feature), "error", err)

			return Flash{Kind: "warn", Text: "Settings were reset, but not every prompt template could be removed. Check the chat's prompts."}, nil
		}
	}

	return Flash{Kind: "ok", Text: "Settings and prompts reset — using global values."}, nil
}
