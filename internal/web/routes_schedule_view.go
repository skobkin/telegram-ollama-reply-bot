package web

import (
	"net/url"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/reminders"
)

// Kind filter values of the list.
const (
	kindAll      = "all"
	kindReminder = "reminder"
	kindTask     = "task"
)

// scheduleMaxIDLen bounds the length of an ID the pages look up. Real IDs are
// "rem_" and 16 hex digits.
const scheduleMaxIDLen = 64

// validScheduleID reports whether id has the shape of a scheduled item's ID,
// so a request with anything else is a 404 before the store is asked.
func validScheduleID(id string) bool {
	rest, ok := strings.CutPrefix(id, "rem_")
	if !ok || rest == "" || len(id) > scheduleMaxIDLen {
		return false
	}

	for _, r := range rest {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}

	return true
}

// scheduleFilter is the state of the list: its filters and page. The detail
// and confirmation pages carry it as the back parameter, so an action returns
// to the list the admin came from.
type scheduleFilter struct {
	chatID int64
	status string
	kind   string
	page   int
}

// scheduleFilterFrom reads a filter from query values. groups, when not nil,
// are the group chats the chat filter may name; without it any group chat ID
// (negative) is accepted, which is all a back link can check.
func scheduleFilterFrom(v url.Values, groups map[int64]bool) scheduleFilter {
	filter := scheduleFilter{status: statusAll, kind: kindAll, page: 1}

	switch v.Get("status") {
	case statusActive:
		filter.status = statusActive
	case statusPaused:
		filter.status = statusPaused
	case statusFailed:
		filter.status = statusFailed
	}

	switch v.Get("kind") {
	case kindReminder:
		filter.kind = kindReminder
	case kindTask:
		filter.kind = kindTask
	}

	if id, err := strconv.ParseInt(v.Get("chat"), 10, 64); err == nil {
		if (groups == nil && !isPrivateChat(id) && id != 0) || (groups != nil && groups[id]) {
			filter.chatID = id
		}
	}

	if n := atoiOr(v.Get("page"), 1); n > 1 {
		filter.page = n
	}

	return filter
}

// values is the filter as query values, leaving out what is at its default.
func (f scheduleFilter) values(page int) url.Values {
	v := url.Values{}

	if f.chatID != 0 {
		v.Set("chat", strconv.FormatInt(f.chatID, 10))
	}

	if f.status != statusAll {
		v.Set("status", f.status)
	}

	if f.kind != kindAll {
		v.Set("kind", f.kind)
	}

	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}

	return v
}

// filtered reports whether any filter is set.
func (f scheduleFilter) filtered() bool {
	return f.chatID != 0 || f.status != statusAll || f.kind != kindAll
}

// listHref is the list at the given page of this filter.
func (f scheduleFilter) listHref(page int) string {
	if enc := f.values(page).Encode(); enc != "" {
		return "/schedule?" + enc
	}

	return "/schedule"
}

// back is the filter and page encoded for the back parameter; empty at the
// defaults.
func (f scheduleFilter) back() string { return f.values(f.page).Encode() }

// backFilter reads the back parameter into a filter. Only the list's own
// parameters survive and each is validated again, so the value can only ever
// lead to a list URL of this server.
func backFilter(raw string) scheduleFilter {
	v, err := url.ParseQuery(raw)
	if err != nil {
		return scheduleFilterFrom(url.Values{}, nil)
	}

	return scheduleFilterFrom(v, nil)
}

// withBack appends the back parameter to a path.
func withBack(path string, f scheduleFilter) string {
	if enc := f.back(); enc != "" {
		return path + "?back=" + url.QueryEscape(enc)
	}

	return path
}

// countersText is the per-item counters in one line, without the zero ones; a
// dash when nothing was handled yet.
func countersText(c reminders.Counters) string {
	var parts []string

	for _, p := range []struct {
		n     int
		label string
	}{
		{c.Delivered, "delivered"}, {c.Silent, "silent"}, {c.Failed, "failed"},
		{c.SkippedAccess, "skipped (access)"}, {c.SkippedDisabled, "skipped (disabled)"},
	} {
		if p.n > 0 {
			parts = append(parts, strconv.Itoa(p.n)+" "+p.label)
		}
	}

	if len(parts) == 0 {
		return "—"
	}

	return strings.Join(parts, ", ")
}

// outcomeLabel names an outcome for the pages.
func outcomeLabel(o reminders.Outcome) string {
	switch o {
	case reminders.OutcomeDelivered:
		return "Delivered"
	case reminders.OutcomeSilent:
		return "Silent"
	case reminders.OutcomeFailed:
		return "Failed"
	case reminders.OutcomeSkippedAccess:
		return "Skipped (access)"
	case reminders.OutcomeSkippedDisabled:
		return "Skipped (disabled)"
	default:
		return string(o)
	}
}

// lastOutcomeText is the latest outcome with its time (UTC), a dash when none
// was recorded.
func lastOutcomeText(item reminders.Reminder) string {
	if item.LastOutcome == "" {
		return "—"
	}

	text := outcomeLabel(item.LastOutcome)
	if !item.LastOutcomeAt.IsZero() {
		text += ", " + item.LastOutcomeAt.UTC().Format(scheduleTimeFmt) + " UTC"
	}

	return text
}

// isTask reports whether the item is a scheduled task.
func isTask(item reminders.Reminder) bool { return item.Kind.OrDefault() == reminders.KindTask }

// kindLabel is the kind as the pages say it.
func kindLabel(item reminders.Reminder) string {
	if isTask(item) {
		return "Task"
	}

	return "Reminder"
}

// itemTitle is the one-line text of an item for the list and the confirmation
// pages: the title of a task, the text of a reminder.
func itemTitle(item reminders.Reminder) string {
	if isTask(item) {
		if item.Title != "" {
			return oneLine(item.Title)
		}
	}

	return oneLine(item.Text)
}
