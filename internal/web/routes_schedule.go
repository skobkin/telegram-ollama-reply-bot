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
	actionRun    = "run"
)

// Status filter values of the list.
const (
	statusAll    = "all"
	statusActive = "active"
	statusPaused = "paused"
	statusFailed = "failed"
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

// scheduleStatus is the label and pill class of an item's state. A task the
// scheduler paused after repeated failures reads differently from one an admin
// paused.
func scheduleStatus(item reminders.Reminder) (label, class string) {
	switch item.State {
	case reminders.StateActive:
		return "Active", "pill--ok"
	case reminders.StatePaused:
		if item.PausedByFailures {
			return "Paused after failures", "pill--warn"
		}

		return "Paused", "pill--warn"
	case reminders.StateFailed:
		return "Failed", "pill--error"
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
	// Counters and LastOutcome summarise what became of the item's occurrences.
	Counters    string
	LastOutcome string
	// Text is the text of a reminder or the title of a task; empty for a
	// private chat's item.
	Text string
	Href string
	// DetailLabel is the accessible name of the Details link: the link texts
	// of all rows are the same, and the private chats' row headers too.
	DetailLabel string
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
	Kinds    []scheduleOption
	Statuses []scheduleOption
	// Total is the number of items matching the filters.
	Total, Page, Pages int
	Filtered           bool
	PrevHref           string
	NextHref           string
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

	// The chat filter offers group chats only, so a value that is not one of
	// them is ignored.
	filter := scheduleFilterFrom(r.URL.Query(), groups)
	chatID, status := filter.chatID, filter.status

	data := scheduleListData{Filtered: filter.filtered()}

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

	for _, st := range []struct{ value, label string }{{statusAll, "All"}, {statusActive, "Active"}, {statusPaused, "Paused"}, {statusFailed, "Failed"}} {
		data.Statuses = append(data.Statuses, scheduleOption{Value: st.value, Label: st.label, Selected: st.value == status})
	}

	for _, k := range []struct{ value, label string }{{kindAll, "All kinds"}, {kindReminder, "Reminders"}, {kindTask, "Tasks"}} {
		data.Kinds = append(data.Kinds, scheduleOption{Value: k.value, Label: k.label, Selected: k.value == filter.kind})
	}

	matching := make([]reminders.Reminder, 0, len(items))

	for _, item := range items {
		if chatID != 0 && item.Scope.ChatID != chatID {
			continue
		}

		if status != statusAll && string(item.State) != status {
			continue
		}

		if filter.kind != kindAll && string(item.Kind.OrDefault()) != filter.kind {
			continue
		}

		matching = append(matching, item)
	}

	data.Total = len(matching)
	data.Pages = max(1, (len(matching)+schedulePerPage-1)/schedulePerPage)
	data.Page = min(filter.page, data.Pages)
	filter.page = data.Page

	start := (data.Page - 1) * schedulePerPage
	end := min(start+schedulePerPage, len(matching))

	for _, item := range matching[start:end] {
		data.Rows = append(data.Rows, scheduleListRow(item, names, filter))
	}

	// The pager links name the page, also the first one, as they always did.
	link := func(n int) string {
		v := filter.values(n)
		v.Set("page", strconv.Itoa(n))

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
// neither the person nor the text or title: the detail page does, once an
// admin opens it deliberately. The Details link carries the list's filter, so
// the page and its actions lead back to it.
func scheduleListRow(item reminders.Reminder, names scheduleNames, filter scheduleFilter) scheduleRow {
	name, href := names.chat(item.Scope.ChatID)
	label, class := scheduleStatus(item)
	config, due := reminders.ScheduleConfig(item.Schedule), dueText(item.NextDueAt, item.Schedule.Timezone)

	row := scheduleRow{
		ChatName: name, ChatHref: href, Topic: topicText(item.Scope.TopicID), Kind: kindLabel(item),
		Config: config, Due: due, Status: label, StatusClass: class,
		Counters: countersText(item.Counters), LastOutcome: lastOutcomeText(item),
		Href:        withBack(scheduleHref(item.ID, ""), filter),
		DetailLabel: "Details of the " + strings.ToLower(kindLabel(item)) + " in " + name + ", " + config + ", next due " + due,
	}

	if !isPrivateChat(item.Scope.ChatID) {
		row.Text = truncateRunes(itemTitle(item), scheduleTextRunes)
	}

	return row
}

// scheduleItemData is the data of schedule_item.html.
type scheduleItemData struct {
	ChatName, ChatHref string
	Private            bool
	Topic              string
	Kind               string
	Task               bool
	Creator            string
	// Text is the text of a reminder; Title and Prompt are a task's. The
	// detail page shows them in full, private chats' too.
	Text, Title, Prompt string
	Config              string
	Timezone            string
	Due                 string
	LastDelivered       string
	LastRun             string
	LastOutcome         string
	Counters            string
	Failures            int
	Created, Updated    string
	Status              string
	StatusClass         string
	ListHref            string
	PauseHref           string
	ResumeHref          string
	RunHref             string
	RemoveHref          string
}

func (s *Server) handleScheduleItem(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if !validScheduleID(r.PathValue("id")) {
		s.scheduleNotFound(w, r)

		return
	}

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

	back := backFilter(r.URL.Query().Get("back"))
	label, class := scheduleStatus(item)
	data := scheduleItemData{
		ChatName: chatName, ChatHref: chatLink, Private: private, Topic: topicText(item.Scope.TopicID),
		Kind: kindLabel(item), Task: isTask(item), Creator: names.user(item.CreatorUserID),
		Config: reminders.ScheduleConfig(item.Schedule), Timezone: item.Schedule.Timezone,
		Due: dueText(item.NextDueAt, item.Schedule.Timezone), LastDelivered: "never", LastRun: "never",
		LastOutcome: lastOutcomeText(item), Counters: countersText(item.Counters), Failures: item.ConsecutiveFailures,
		Created: item.CreatedAt.UTC().Format(scheduleTimeFmt) + " UTC", Updated: item.UpdatedAt.UTC().Format(scheduleTimeFmt) + " UTC",
		Status: label, StatusClass: class, ListHref: back.listHref(back.page),
		RemoveHref: withBack(scheduleHref(item.ID, "/"+actionRemove), back),
	}

	if data.Task {
		data.Title, data.Prompt = item.Title, item.Prompt
		data.RunHref = withBack(scheduleHref(item.ID, "/"+actionRun), back)
	} else {
		data.Text = item.Text
	}

	if !item.LastDeliveredAt.IsZero() {
		data.LastDelivered = dueText(item.LastDeliveredAt, item.Schedule.Timezone)
	}

	if !item.LastRunAt.IsZero() {
		data.LastRun = dueText(item.LastRunAt, item.Schedule.Timezone)
	}

	// A task the scheduler paused after failures can be paused here too: the
	// pause becomes the admin's.
	if item.State == reminders.StateActive || (item.State == reminders.StatePaused && item.PausedByFailures) {
		data.PauseHref = withBack(scheduleHref(item.ID, "/"+actionPause), back)
	}

	if item.State == reminders.StatePaused {
		data.ResumeHref = withBack(scheduleHref(item.ID, "/"+actionResume), back)
	}

	s.page(w, r, "schedule_item", data)
}

func validScheduleAction(action string) bool {
	return action == actionRemove || action == actionPause || action == actionResume || action == actionRun
}

// noOpText says why an action changed nothing.
func noOpText(state reminders.State) string {
	switch state {
	case reminders.StatePaused:
		return "That item is already paused."
	case reminders.StateActive:
		return "That item is already active."
	case reminders.StateFailed:
		return "That task failed and is neither paused nor resumed: run it again or remove it."
	default:
		return "That item was already removed."
	}
}

// actionIsNoOp reports whether the action would change nothing for the item.
// Pausing a task the scheduler paused after failures is not one: the pause
// becomes the admin's.
func actionIsNoOp(action string, item reminders.Reminder) bool {
	switch action {
	case actionPause:
		takeover := item.State == reminders.StatePaused && item.PausedByFailures

		return item.State != reminders.StateActive && !takeover
	case actionResume:
		return item.State != reminders.StatePaused
	default:
		return !item.State.Live()
	}
}

// deliversAtOnce reports whether resuming the item delivers it immediately:
// an overdue one-shot (a recurring item skips to its next occurrence).
func deliversAtOnce(item reminders.Reminder, now time.Time) bool {
	return item.Schedule.Type == reminders.ScheduleTypeOneShot && !item.NextDueAt.After(now)
}

// scheduleBackTo redirects to the list the admin came from, with a flash.
func (s *Server) scheduleBackTo(w http.ResponseWriter, r *http.Request, back scheduleFilter, flash Flash) {
	s.flash(r, flash)
	// The target is "/schedule" and the list's own validated parameters.
	http.Redirect(w, r, back.listHref(back.page), http.StatusSeeOther) //nolint:gosec // G710: backFilter rebuilds the query from validated values only.
}

func (s *Server) handleScheduleConfirm(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if !validScheduleAction(action) || !validScheduleID(r.PathValue("id")) {
		s.scheduleNotFound(w, r)

		return
	}

	ctx := r.Context()
	back := backFilter(r.URL.Query().Get("back"))

	item, err := s.deps.Schedule.AdminGet(ctx, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, reminders.ErrReminderNotFound) {
			s.scheduleNotFound(w, r)

			return
		}

		s.scheduleFailed(w, r, action, err)

		return
	}

	if action == actionRun && !isTask(item) {
		s.scheduleBackTo(w, r, back, Flash{Kind: "warn", Text: "Only scheduled tasks can be run now."})

		return
	}

	// A one-shot task is stored as done while its run is in flight; removing it
	// still keeps a failed run from bringing it back.
	removable := action == actionRemove && s.deps.Schedule.OneShotInFlight(item.ID)

	if actionIsNoOp(action, item) && !removable {
		s.scheduleBackTo(w, r, back, Flash{Kind: "warn", Text: noOpText(item.State)})

		return
	}

	names, err := s.scheduleNames(ctx)
	if err != nil {
		s.scheduleFailed(w, r, action, err)

		return
	}

	data := s.scheduleConfirmation(action, item, names, back, removable)
	if !item.State.Live() {
		// The detail page of a done item is a 404.
		data.Cancel = back.listHref(back.page)
	}

	s.page(w, r, "confirm", data)
}

// scheduleConfirmation is the confirmation page of an action. Pausing is
// worded as an admin control over delivery: it does not stop the creator from
// removing or re-creating the item through the bot. running is set for the
// removal of a one-shot task whose run is in flight: it has no next due time,
// and that run still delivers.
func (s *Server) scheduleConfirmation(action string, item reminders.Reminder, names scheduleNames, back scheduleFilter, running bool) confirmData {
	chat, _ := names.chat(item.Scope.ChatID)
	what := kindLabel(item) + " in " + chat
	if topic := topicText(item.Scope.TopicID); topic != "" {
		what += " (" + topic + ")"
	}

	if config := reminders.ScheduleConfig(item.Schedule); config != "" {
		what += ", " + config
	}

	if !running {
		what += ", next due " + dueText(item.NextDueAt, item.Schedule.Timezone)
	}

	if !isPrivateChat(item.Scope.ChatID) {
		what += ": " + truncateRunes(itemTitle(item), scheduleTextRunes)
	}

	data := confirmData{
		Lines:  []string{what + "."},
		Action: scheduleHref(item.ID, "/"+action),
		Cancel: withBack(scheduleHref(item.ID, ""), back),
	}

	if enc := back.back(); enc != "" {
		data.Fields = append(data.Fields, confirmField{Name: "back", Value: enc})
	}

	switch action {
	case actionRemove:
		data.Heading = "Remove this scheduled item?"
		data.Button = "Remove"
		data.Danger = true
		switch {
		case running:
			data.Lines = append(data.Lines,
				"The task is running now, and this run finishes. Removing it stops the task from being reopened if the run fails.",
				"This cannot be undone.")
		case isTask(item):
			data.Lines = append(data.Lines, "It will never be delivered again. This cannot be undone.",
				"A run that is under way when it is removed finishes.")
		default:
			data.Lines = append(data.Lines, "It will never be delivered again. This cannot be undone.")
		}
	case actionPause:
		data.Heading = "Pause this scheduled item?"
		data.Button = "Pause"
		data.Lines = append(data.Lines,
			"Delivery stops and the due time is kept until the item is resumed here.",
			"Pausing is an admin control over delivery only: the item's creator can still remove or change it, or create a new one, through the bot.")

		if item.State == reminders.StatePaused {
			data.Lines = append(data.Lines, "The scheduler paused this task after repeated failures. Pausing it here makes the pause yours: a later successful run will not resume it.")
		}
	case actionRun:
		data.Heading = "Run this task now?"
		data.Button = "Run now"
		data.Lines = append(data.Lines, runNowLines(item)...)
	default:
		data.Heading = "Resume this scheduled item?"
		data.Button = "Resume"
		data.Lines = append(data.Lines, s.resumeLines(item)...)
	}

	return data
}

// resumeLines say what resuming the item does.
func (s *Server) resumeLines(item reminders.Reminder) []string {
	noun, verb, atOnce := "reminder", "delivered", "delivered to the chat at once"
	if isTask(item) {
		noun, verb, atOnce = "task", "run", "run at once"
	}

	switch {
	case deliversAtOnce(item, s.now()):
		return []string{"This one-time " + noun + " is overdue: it will be " + atOnce + "."}
	case item.Schedule.Type == reminders.ScheduleTypeOneShot:
		return []string{"It will be " + verb + " at its due time."}
	default:
		return []string{"It continues with its next occurrence from now. Occurrences missed while it was paused are skipped, not " + verb + "."}
	}
}

// runNowLines say what a manual run does and what follows from it.
func runNowLines(item reminders.Reminder) []string {
	lines := []string{
		"The task runs once now, outside its schedule: its due time stays as it is. The bot posts the result to the chat and topic of the task, as for any run.",
		"If the run fails, the chat gets a failure notice with a Retry button. This page does not show the result.",
	}

	switch {
	case item.State == reminders.StateFailed:
		lines = append(lines, "A successful run completes this failed one-time task.")
	case item.State == reminders.StatePaused && item.PausedByFailures:
		lines = append(lines, "The scheduler paused this task after repeated failures: a successful run resumes it.")
	case item.State == reminders.StatePaused:
		lines = append(lines, "The task stays paused.")
	default:
	}

	return lines
}

func (s *Server) handleScheduleAct(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	id := r.PathValue("id")

	if !validScheduleAction(action) || !validScheduleID(id) {
		s.scheduleNotFound(w, r)

		return
	}

	back := backFilter(r.PostFormValue("back"))

	// Only the confirmation page posts the confirmation: anything else is
	// sent there and changes nothing.
	if r.PostFormValue("confirm") != "1" {
		http.Redirect(w, r, withBack(scheduleHref(id, "/"+action), back), http.StatusSeeOther)

		return
	}

	if action == actionRun {
		s.handleScheduleRun(w, r, id, back)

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
		s.scheduleBackTo(w, r, back, Flash{Kind: "error", Text: "The item is being delivered right now. Nothing was changed; try again in a moment."})

		return
	case err != nil:
		s.scheduleFailed(w, r, action, err)

		return
	}

	if !result.Changed {
		s.scheduleBackTo(w, r, back, Flash{Kind: "warn", Text: noOpText(result.Reminder.State)})

		return
	}

	s.logger.Info("web schedule action", "action", action, "reminder_id", id)
	s.scheduleBackTo(w, r, back, Flash{Kind: "ok", Text: scheduleDoneText(action, result)})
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
