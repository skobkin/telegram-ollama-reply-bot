package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/reminders"
)

// schedulePerPage is the page size of the schedule list.
const schedulePerPage = 25

// scheduleTextRunes bounds the text shown in the list.
const scheduleTextRunes = 60

// The actions on a scheduled item, as they appear in the URL.
const (
	actionRemove = "remove"
	actionPause  = "pause"
	actionResume = "resume"
)

// Status filter values of the list.
const (
	statusAll    = "all"
	statusActive = "active"
	statusPaused = "paused"
)

const (
	privateChatLabel = "Private chat"
	unknownUser      = "Unknown user"
	scheduleTimeFmt  = "2006-01-02 15:04"
)

func (s *Server) registerScheduleRoutes() {
	if s.deps.Schedule == nil {
		return
	}

	s.handle("GET /schedule", s.handleScheduleList)
	s.handle("GET /schedule/{id}", s.handleScheduleItem)
	s.handle("GET /schedule/{id}/{action}", s.handleScheduleConfirm)
	s.handle("POST /schedule/{id}/{action}", s.handleScheduleAct)
}

func scheduleHref(id, rest string) string { return "/schedule/" + url.PathEscape(id) + rest }

// scheduleFailed logs an internal failure of a schedule page and shows the
// error page.
func (s *Server) scheduleFailed(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.logger.Error("web schedule action failed", "action", action, "path", r.URL.Path, "error", err)
	s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. The bot's log has the details.")
}

// scheduleNotFound is the 404 for an unknown or removed item. It never echoes
// the ID it was asked for.
func (s *Server) scheduleNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Page not found", "There is no such scheduled item.")
}

// scheduleNames names chats and people from the chat catalog, as the Chats
// pages do. A person is the catalog entry of their private chat; the pages
// never print a user ID or the ID of a private chat.
type scheduleNames struct {
	chats map[int64]adminconfig.ChatCatalogEntry
}

func (s *Server) scheduleNames(ctx context.Context) (scheduleNames, error) {
	entries, err := s.deps.Admin.ChatList(ctx)
	if err != nil {
		return scheduleNames{}, err
	}

	names := scheduleNames{chats: make(map[int64]adminconfig.ChatCatalogEntry, len(entries))}
	for _, entry := range entries {
		names.chats[entry.ChatID] = entry
	}

	return names, nil
}

// isPrivateChat reports whether the ID is a private chat's (positive).
func isPrivateChat(chatID int64) bool { return chatID > 0 }

// chat is the display name of a chat and, for a group, the link to its page.
// A private chat is not named in the list (name false) and never linked.
func (n scheduleNames) chat(chatID int64) (name, href string) {
	if isPrivateChat(chatID) {
		return privateChatLabel, ""
	}

	if entry, ok := n.chats[chatID]; ok {
		return chatEntryName(entry), chatHref(chatID, "")
	}

	return "chat " + strconv.FormatInt(chatID, 10), chatHref(chatID, "")
}

// privateName is the catalog name of a private chat for the detail page, which
// an admin opens deliberately. Without a catalog entry it stays generic.
func (n scheduleNames) privateName(chatID int64) string {
	entry, ok := n.chats[chatID]
	if !ok {
		return privateChatLabel
	}

	switch {
	case entry.DisplayName != "":
		return privateChatLabel + " with " + entry.DisplayName
	case entry.Username != "":
		return privateChatLabel + " with @" + entry.Username
	default:
		return privateChatLabel
	}
}

// user names the creator by the catalog entry of their private chat, never by
// the ID.
func (n scheduleNames) user(userID int64) string {
	entry, ok := n.chats[userID]
	if !ok || userID <= 0 {
		return unknownUser
	}

	switch {
	case entry.DisplayName != "":
		return entry.DisplayName
	case entry.Username != "":
		return "@" + entry.Username
	case entry.Title != "":
		return entry.Title
	default:
		return unknownUser
	}
}

// scheduleStatus is the label and pill class of an item's state.
func scheduleStatus(state reminders.State) (label, class string) {
	switch state {
	case reminders.StateActive:
		return "Active", "pill--ok"
	case reminders.StatePaused:
		return "Paused", "pill--warn"
	default:
		return "Removed", "pill--off"
	}
}

// dueText is a due time in UTC and, when the schedule has its own time zone,
// in that zone too.
func dueText(due time.Time, timezone string) string {
	if due.IsZero() {
		return "—"
	}

	text := due.UTC().Format(scheduleTimeFmt) + " UTC"

	if timezone != "" && timezone != "UTC" {
		if loc, err := time.LoadLocation(timezone); err == nil {
			text += " (" + due.In(loc).Format(scheduleTimeFmt) + " " + timezone + ")"
		}
	}

	return text
}

// topicText is "topic <n>" for an item of a forum topic, empty otherwise.
func topicText(topicID int) string {
	if topicID == 0 {
		return ""
	}

	return "topic " + strconv.Itoa(topicID)
}

// oneLine collapses whitespace so that a long, multi-line text fits a cell.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// scheduleRow is one line of the schedule list.
type scheduleRow struct {
	ChatName, ChatHref string
	Topic              string
	Kind               string
	Config             string
	Due                string
	Status             string
	StatusClass        string
	// Text is empty for a private chat's item.
	Text string
	Href string
}

// scheduleOption is one entry of a filter select.
type scheduleOption struct {
	Value, Label string
	Selected     bool
}

// scheduleListData is the data of schedule.html.
type scheduleListData struct {
	Rows     []scheduleRow
	Chats    []scheduleOption
	Statuses []scheduleOption
	// Total is the number of items matching the filters, Overall the number
	// of live items in all chats.
	Total, Overall int
	Page, Pages    int
	Filtered       bool
	PrevHref       string
	NextHref       string
}

// scheduleFilters reads the list's filters. The chat filter offers group
// chats only, so a value that is not one of them is ignored.
func scheduleFilters(r *http.Request, groups map[int64]bool) (chatID int64, status string) {
	status = statusAll
	if v := r.URL.Query().Get("status"); v == statusActive || v == statusPaused {
		status = v
	}

	if id, err := strconv.ParseInt(r.URL.Query().Get("chat"), 10, 64); err == nil && groups[id] {
		chatID = id
	}

	return chatID, status
}

func (s *Server) handleScheduleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	items, err := s.deps.Schedule.ListAll(ctx, reminders.ListFilter{})
	if err != nil {
		s.scheduleFailed(w, r, "list", err)

		return
	}

	names, err := s.scheduleNames(ctx)
	if err != nil {
		s.scheduleFailed(w, r, "list", err)

		return
	}

	groups := map[int64]bool{}
	for _, item := range items {
		if !isPrivateChat(item.Scope.ChatID) {
			groups[item.Scope.ChatID] = true
		}
	}

	chatID, status := scheduleFilters(r, groups)

	data := scheduleListData{Overall: len(items), Filtered: chatID != 0 || status != statusAll}

	data.Chats = append(data.Chats, scheduleOption{Value: "", Label: "All chats", Selected: chatID == 0})

	groupOptions := make([]scheduleOption, 0, len(groups))
	for id := range groups {
		name, _ := names.chat(id)
		groupOptions = append(groupOptions, scheduleOption{Value: strconv.FormatInt(id, 10), Label: name, Selected: id == chatID})
	}

	slices.SortFunc(groupOptions, func(a, b scheduleOption) int {
		if c := strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); c != 0 {
			return c
		}

		return strings.Compare(a.Value, b.Value)
	})

	data.Chats = append(data.Chats, groupOptions...)

	for _, st := range []struct{ value, label string }{{statusAll, "All"}, {statusActive, "Active"}, {statusPaused, "Paused"}} {
		data.Statuses = append(data.Statuses, scheduleOption{Value: st.value, Label: st.label, Selected: st.value == status})
	}

	matching := make([]reminders.Reminder, 0, len(items))

	for _, item := range items {
		if chatID != 0 && item.Scope.ChatID != chatID {
			continue
		}

		if status != statusAll && string(item.State) != status {
			continue
		}

		matching = append(matching, item)
	}

	data.Total = len(matching)
	data.Pages = max(1, (len(matching)+schedulePerPage-1)/schedulePerPage)
	data.Page = min(max(1, atoiOr(r.URL.Query().Get("page"), 1)), data.Pages)

	start := (data.Page - 1) * schedulePerPage
	end := min(start+schedulePerPage, len(matching))

	for _, item := range matching[start:end] {
		data.Rows = append(data.Rows, scheduleListRow(item, names))
	}

	link := func(n int) string {
		v := url.Values{"page": {strconv.Itoa(n)}}
		if chatID != 0 {
			v.Set("chat", strconv.FormatInt(chatID, 10))
		}

		if status != statusAll {
			v.Set("status", status)
		}

		return "/schedule?" + v.Encode()
	}

	if data.Page > 1 {
		data.PrevHref = link(data.Page - 1)
	}

	if data.Page < data.Pages {
		data.NextHref = link(data.Page + 1)
	}

	s.page(w, r, "schedule", data)
}

func atoiOr(raw string, fallback int) int {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}

	return n
}

// scheduleListRow is the list line of an item. A private chat's item shows
// neither the person nor the text: the detail page does, once an admin opens
// it deliberately.
func scheduleListRow(item reminders.Reminder, names scheduleNames) scheduleRow {
	name, href := names.chat(item.Scope.ChatID)
	label, class := scheduleStatus(item.State)

	row := scheduleRow{
		ChatName: name, ChatHref: href, Topic: topicText(item.Scope.TopicID), Kind: "Reminder",
		Config: reminders.ScheduleConfig(item.Schedule), Due: dueText(item.NextDueAt, item.Schedule.Timezone),
		Status: label, StatusClass: class, Href: scheduleHref(item.ID, ""),
	}

	if !isPrivateChat(item.Scope.ChatID) {
		row.Text = truncateRunes(oneLine(item.Text), scheduleTextRunes)
	}

	return row
}

// scheduleItemData is the data of schedule_item.html.
type scheduleItemData struct {
	ChatName, ChatHref string
	Private            bool
	Topic              string
	Kind               string
	Creator            string
	Text               string
	Config             string
	Timezone           string
	Due                string
	LastDelivered      string
	Created, Updated   string
	Status             string
	StatusClass        string
	PauseHref          string
	ResumeHref         string
	RemoveHref         string
}

func (s *Server) handleScheduleItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	item, err := s.deps.Schedule.AdminGet(ctx, r.PathValue("id"))
	if errors.Is(err, reminders.ErrReminderNotFound) || (err == nil && !item.State.Live()) {
		s.scheduleNotFound(w, r)

		return
	}

	if err != nil {
		s.scheduleFailed(w, r, "item", err)

		return
	}

	names, err := s.scheduleNames(ctx)
	if err != nil {
		s.scheduleFailed(w, r, "item", err)

		return
	}

	chatName, chatLink := names.chat(item.Scope.ChatID)
	private := isPrivateChat(item.Scope.ChatID)

	if private {
		chatName = names.privateName(item.Scope.ChatID)
	}

	label, class := scheduleStatus(item.State)
	data := scheduleItemData{
		ChatName: chatName, ChatHref: chatLink, Private: private, Topic: topicText(item.Scope.TopicID),
		Kind: "Reminder", Creator: names.user(item.CreatorUserID), Text: item.Text,
		Config: reminders.ScheduleConfig(item.Schedule), Timezone: item.Schedule.Timezone,
		Due: dueText(item.NextDueAt, item.Schedule.Timezone), LastDelivered: "never",
		Created: item.CreatedAt.UTC().Format(scheduleTimeFmt) + " UTC", Updated: item.UpdatedAt.UTC().Format(scheduleTimeFmt) + " UTC",
		Status: label, StatusClass: class, RemoveHref: scheduleHref(item.ID, "/"+actionRemove),
	}

	if !item.LastDeliveredAt.IsZero() {
		data.LastDelivered = dueText(item.LastDeliveredAt, item.Schedule.Timezone)
	}

	switch item.State {
	case reminders.StateActive:
		data.PauseHref = scheduleHref(item.ID, "/"+actionPause)
	case reminders.StatePaused:
		data.ResumeHref = scheduleHref(item.ID, "/"+actionResume)
	default:
	}

	s.page(w, r, "schedule_item", data)
}

func validScheduleAction(action string) bool {
	return action == actionRemove || action == actionPause || action == actionResume
}

// noOpText says why an action changed nothing.
func noOpText(state reminders.State) string {
	switch state {
	case reminders.StatePaused:
		return "That item is already paused."
	case reminders.StateActive:
		return "That item is already active."
	default:
		return "That item was already removed."
	}
}

// actionIsNoOp reports whether the action would change nothing for an item in
// state.
func actionIsNoOp(action string, state reminders.State) bool {
	switch action {
	case actionPause:
		return state != reminders.StateActive
	case actionResume:
		return state != reminders.StatePaused
	default:
		return !state.Live()
	}
}

// deliversAtOnce reports whether resuming the item delivers it immediately:
// an overdue one-shot (a recurring item skips to its next occurrence).
func deliversAtOnce(item reminders.Reminder, now time.Time) bool {
	return item.Schedule.Type == reminders.ScheduleTypeOneShot && !item.NextDueAt.After(now)
}

func (s *Server) handleScheduleConfirm(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if !validScheduleAction(action) {
		s.scheduleNotFound(w, r)

		return
	}

	ctx := r.Context()

	item, err := s.deps.Schedule.AdminGet(ctx, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, reminders.ErrReminderNotFound) {
			s.scheduleNotFound(w, r)

			return
		}

		s.scheduleFailed(w, r, action, err)

		return
	}

	if actionIsNoOp(action, item.State) {
		s.flash(r, Flash{Kind: "warn", Text: noOpText(item.State)})
		http.Redirect(w, r, "/schedule", http.StatusSeeOther)

		return
	}

	names, err := s.scheduleNames(ctx)
	if err != nil {
		s.scheduleFailed(w, r, action, err)

		return
	}

	s.page(w, r, "confirm", s.scheduleConfirmation(action, item, names))
}

// scheduleConfirmation is the confirmation page of an action. Pausing is
// worded as an admin control over delivery: it does not stop the creator from
// removing or re-creating the item through the bot.
func (s *Server) scheduleConfirmation(action string, item reminders.Reminder, names scheduleNames) confirmData {
	chat, _ := names.chat(item.Scope.ChatID)
	what := "Reminder in " + chat
	if topic := topicText(item.Scope.TopicID); topic != "" {
		what += " (" + topic + ")"
	}

	if config := reminders.ScheduleConfig(item.Schedule); config != "" {
		what += ", " + config
	}

	what += ", next due " + dueText(item.NextDueAt, item.Schedule.Timezone)

	if !isPrivateChat(item.Scope.ChatID) {
		what += ": " + truncateRunes(oneLine(item.Text), scheduleTextRunes)
	}

	data := confirmData{
		Lines:  []string{what + "."},
		Action: scheduleHref(item.ID, "/"+action),
		Cancel: scheduleHref(item.ID, ""),
	}

	switch action {
	case actionRemove:
		data.Heading = "Remove this scheduled item?"
		data.Button = "Remove"
		data.Danger = true
		data.Lines = append(data.Lines, "It will never be delivered again. This cannot be undone.")
	case actionPause:
		data.Heading = "Pause this scheduled item?"
		data.Button = "Pause"
		data.Lines = append(data.Lines,
			"Delivery stops and the due time is kept until the item is resumed here.",
			"Pausing is an admin control over delivery only: the item's creator can still remove or change it, or create a new one, through the bot.")
	default:
		data.Heading = "Resume this scheduled item?"
		data.Button = "Resume"

		switch {
		case deliversAtOnce(item, s.now()):
			data.Lines = append(data.Lines, "This one-time reminder is overdue: it will be delivered to the chat at once.")
		case item.Schedule.Type == reminders.ScheduleTypeOneShot:
			data.Lines = append(data.Lines, "It will be delivered at its due time.")
		default:
			data.Lines = append(data.Lines, "It continues with its next occurrence from now. Occurrences missed while it was paused are skipped, not delivered.")
		}
	}

	return data
}

func (s *Server) handleScheduleAct(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if !validScheduleAction(action) {
		s.scheduleNotFound(w, r)

		return
	}

	id := r.PathValue("id")

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		http.Redirect(w, r, scheduleHref(id, "/"+action), http.StatusSeeOther)

		return
	}

	ctx := r.Context()
	admin := s.deps.Schedule

	var (
		result reminders.ActionResult
		err    error
	)

	switch action {
	case actionRemove:
		result, err = admin.AdminRemove(ctx, id, adminID(r))
	case actionPause:
		result, err = admin.Pause(ctx, id, adminID(r))
	default:
		result, err = admin.Resume(ctx, id, adminID(r), s.now())
	}

	switch {
	case errors.Is(err, reminders.ErrReminderNotFound):
		s.scheduleNotFound(w, r)

		return
	case errors.Is(err, reminders.ErrReminderBusy):
		s.flash(r, Flash{Kind: "error", Text: "The item is being delivered right now. Nothing was changed; try again in a moment."})
		http.Redirect(w, r, "/schedule", http.StatusSeeOther)

		return
	case err != nil:
		s.scheduleFailed(w, r, action, err)

		return
	}

	if !result.Changed {
		s.flash(r, Flash{Kind: "warn", Text: noOpText(result.Reminder.State)})
		http.Redirect(w, r, "/schedule", http.StatusSeeOther)

		return
	}

	s.logger.Info("web schedule action", "action", action, "reminder_id", id)
	s.flash(r, Flash{Kind: "ok", Text: scheduleDoneText(action, result)})
	http.Redirect(w, r, "/schedule", http.StatusSeeOther)
}

func scheduleDoneText(action string, result reminders.ActionResult) string {
	switch action {
	case actionRemove:
		return "Scheduled item removed."
	case actionPause:
		return "Scheduled item paused."
	default:
		if result.DeliversNow {
			return "Scheduled item resumed. It is overdue and will be delivered at once."
		}

		return "Scheduled item resumed."
	}
}
