package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/audit"
)

// auditPerPage is the page size of the audit log.
const auditPerPage = 50

const (
	auditTimeFmt = "2006-01-02 15:04:05"

	auditGlobalLabel    = "Global"
	auditNotSet         = "not set (inherited)"
	auditNoTemplate     = "not set"
	auditFormerLabel    = "Former administrator"
	auditGlobalChatForm = "global"
	auditProfileTarget  = "Interaction profile"
)

// AuditReader is what the audit log page needs from the audit service.
type AuditReader interface {
	List(ctx context.Context, filter audit.Filter) ([]audit.Event, error)
}

// auditActions lists the actions of the action filter, in groups, with the
// wording the page uses for them. An action not listed is shown by its code.
var auditActions = []struct {
	Group   string
	Actions []auditAction
}{
	{"Settings", []auditAction{
		{audit.ActionSettingSet, "Setting changed"},
		{audit.ActionSettingClear, "Setting cleared"},
	}},
	{"Chat overrides", []auditAction{
		{audit.ActionChatOverrideSet, "Chat override set"},
		{audit.ActionChatOverrideClear, "Chat override cleared"},
		{audit.ActionChatResetSettings, "Chat settings reset"},
		{audit.ActionChatResetAll, "Chat overrides reset (all)"},
	}},
	{"Prompts", []auditAction{
		{audit.ActionPromptSet, "Prompt changed"},
		{audit.ActionPromptReset, "Prompt reset"},
	}},
	{"Access", []auditAction{
		{audit.ActionAccessPolicy, "Access policy changed"},
		{audit.ActionAccessAllowlistAdd, "Chat added to the allowlist"},
		{audit.ActionAccessAllowlistDrop, "Chat removed from the allowlist"},
	}},
	{"Backup", []auditAction{
		{audit.ActionBackupImport, "Configuration imported"},
		{audit.ActionBackupExport, "Configuration exported"},
	}},
	{"Profiles", []auditAction{
		{audit.ActionProfileCreate, "Interaction profile created"},
		{audit.ActionProfileUpdate, "Interaction profile changed"},
		{audit.ActionProfileDelete, "Interaction profile deleted"},
	}},
	{"Stickers", []auditAction{
		{audit.ActionStickerImport, "Sticker template imported"},
		{audit.ActionStickerSetEnable, "Sticker set enabled"},
		{audit.ActionStickerSetDisable, "Sticker set disabled"},
		{audit.ActionStickerSetRemove, "Sticker set removed"},
		{audit.ActionStickerEntryUpdate, "Sticker edited"},
	}},
	{"Statistics", []auditAction{
		{audit.ActionStatsReset, "Statistics reset"},
	}},
	{"Schedule", []auditAction{
		{audit.ActionSchedulePause, "Scheduled item paused"},
		{audit.ActionScheduleResume, "Scheduled item resumed"},
		{audit.ActionScheduleRemove, "Scheduled item removed"},
		{audit.ActionScheduleRun, "Scheduled task run"},
	}},
}

type auditAction struct{ Code, Label string }

func auditActionLabel(code string) string {
	for _, group := range auditActions {
		for _, a := range group.Actions {
			if a.Code == code {
				return a.Label
			}
		}
	}

	return code
}

func (s *Server) registerAuditRoutes() {
	if s.deps.AuditLog == nil {
		return
	}

	s.handle("GET /audit", s.handleAudit)
}

// auditPeople names the administrators in the log. It never yields an ID: an
// administrator is the display name of their private chat in the chat
// catalog, else "Administrator #N" by their position in the configured
// administrator list, else "Former administrator" (U1, #117).
type auditPeople struct {
	chats  map[int64]adminconfig.ChatCatalogEntry
	admins []int64
}

func (p auditPeople) label(actorID int64) string {
	if name := p.catalogName(actorID); name != "" {
		return name
	}

	if i := slices.Index(p.admins, actorID); i >= 0 {
		return "Administrator #" + strconv.Itoa(i+1)
	}

	return auditFormerLabel
}

// catalogName is the name of a person's private chat in the catalog, "" when
// there is none.
func (p auditPeople) catalogName(userID int64) string {
	entry, ok := p.chats[userID]
	if !ok || userID <= 0 {
		return ""
	}

	switch {
	case entry.DisplayName != "":
		return entry.DisplayName
	case entry.Username != "":
		return "@" + entry.Username
	case entry.Title != "":
		return entry.Title
	default:
		return ""
	}
}

// auditSelection is the filter of one request, as it came in the query.
type auditSelection struct {
	// Admin is the ordinal (1-based) of a configured administrator, 0 for all.
	Admin int
	// Chat is "" for every chat, auditGlobalChatForm, or a group chat ID.
	Chat   string
	ChatID int64
	Action string
	Before int64
}

func (sel auditSelection) filtered() bool {
	return sel.Admin != 0 || sel.Chat != "" || sel.Action != ""
}

// values encodes the filters, and the cursor when it is set.
func (sel auditSelection) values() url.Values {
	v := url.Values{}
	if sel.Admin != 0 {
		v.Set("admin", strconv.Itoa(sel.Admin))
	}

	if sel.Chat != "" {
		v.Set("chat", sel.Chat)
	}

	if sel.Action != "" {
		v.Set("action", sel.Action)
	}

	if sel.Before > 0 {
		v.Set("before", strconv.FormatInt(sel.Before, 10))
	}

	return v
}

// auditSelectionOf reads the filters. A value that is malformed or not one of
// the page's own options (an unknown administrator, a private or unknown
// chat, an unlisted action, a bad cursor) is ignored, as an unset filter.
func auditSelectionOf(r *http.Request, adminCount int, groups map[int64]bool) auditSelection {
	q := r.URL.Query()

	var sel auditSelection

	if n, err := strconv.Atoi(q.Get("admin")); err == nil && n >= 1 && n <= adminCount {
		sel.Admin = n
	}

	if chat := q.Get("chat"); chat == auditGlobalChatForm {
		sel.Chat = chat
	} else if id, err := strconv.ParseInt(chat, 10, 64); err == nil && groups[id] {
		sel.Chat, sel.ChatID = strconv.FormatInt(id, 10), id
	}

	if action := q.Get("action"); isListedAuditAction(action) {
		sel.Action = action
	}

	if before, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && before > 0 {
		sel.Before = before
	}

	return sel
}

func isListedAuditAction(code string) bool {
	for _, group := range auditActions {
		for _, a := range group.Actions {
			if a.Code == code {
				return true
			}
		}
	}

	return false
}

// auditOption is one entry of a filter select.
type auditOption struct {
	Value, Label string
	Selected     bool
}

type auditOptionGroup struct {
	Label   string
	Options []auditOption
}

// auditRow is one record of the log, as shown.
type auditRow struct {
	Time      string
	Who       string
	Source    string
	Action    string
	ChatName  string
	ChatHref  string
	Target    string
	HasChange bool
	Old, New  string
	Detail    string
}

// auditPageData is the data of audit.html.
type auditPageData struct {
	Rows     []auditRow
	Admins   []auditOption
	Chats    []auditOption
	Actions  []auditOptionGroup
	Filtered bool
	// OlderHref leads to the next (older) page, NewestHref back to the first.
	OlderHref  string
	NewestHref string
	Paged      bool
}

func (s *Server) auditFailed(w http.ResponseWriter, r *http.Request, err error) {
	// The error text of the store never carries record values; still, only
	// the failure is logged, not the request's query.
	s.logger.Error("web audit log failed", "path", r.URL.Path, "error", err)
	s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong", "The request failed. The bot's log has the details.")
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	entries, err := s.deps.Admin.ChatList(ctx)
	if err != nil {
		s.auditFailed(w, r, err)

		return
	}

	people := auditPeople{chats: make(map[int64]adminconfig.ChatCatalogEntry, len(entries)), admins: s.deps.AdminIDs}
	names := scheduleNames{chats: people.chats}
	groups := map[int64]bool{}

	for _, entry := range entries {
		people.chats[entry.ChatID] = entry

		if !isPrivateChat(entry.ChatID) {
			groups[entry.ChatID] = true
		}
	}

	sel := auditSelectionOf(r, len(people.admins), groups)

	filter := audit.Filter{ChatID: sel.ChatID, Action: sel.Action, Before: sel.Before, Limit: auditPerPage + 1}
	if sel.Chat == auditGlobalChatForm {
		filter.Scope = audit.ScopeGlobal
	}

	if sel.Admin != 0 {
		filter.ActorID = people.admins[sel.Admin-1]
	}

	events, err := s.deps.AuditLog.List(ctx, filter)
	if err != nil {
		s.auditFailed(w, r, err)

		return
	}

	data := auditPageData{Filtered: sel.filtered(), Paged: sel.Before > 0}

	if len(events) > auditPerPage {
		events = events[:auditPerPage]
		next := sel
		next.Before = events[len(events)-1].ID
		data.OlderHref = "/audit?" + next.values().Encode()
	}

	if sel.Before > 0 {
		first := sel
		first.Before = 0

		data.NewestHref = "/audit"
		if enc := first.values().Encode(); enc != "" {
			data.NewestHref += "?" + enc
		}
	}

	for _, event := range events {
		data.Rows = append(data.Rows, auditRowOf(event, people, names))
	}

	data.Admins = []auditOption{{Value: "", Label: "All administrators", Selected: sel.Admin == 0}}
	for i := range people.admins {
		data.Admins = append(data.Admins, auditOption{
			Value: strconv.Itoa(i + 1), Label: people.label(people.admins[i]), Selected: sel.Admin == i+1,
		})
	}

	data.Chats = auditChatOptions(sel, entries, names)

	for _, group := range auditActions {
		g := auditOptionGroup{Label: group.Group}
		for _, a := range group.Actions {
			g.Options = append(g.Options, auditOption{Value: a.Code, Label: a.Label, Selected: sel.Action == a.Code})
		}

		data.Actions = append(data.Actions, g)
	}

	s.page(w, r, "audit", data)
}

// auditChatOptions is the chat filter: every chat, global changes, and the
// group chats of the catalog by name. Private chats are not offered.
func auditChatOptions(sel auditSelection, entries []adminconfig.ChatCatalogEntry, names scheduleNames) []auditOption {
	options := []auditOption{
		{Value: "", Label: "All chats and global", Selected: sel.Chat == ""},
		{Value: auditGlobalChatForm, Label: auditGlobalLabel + " (not tied to a chat)", Selected: sel.Chat == auditGlobalChatForm},
	}

	var groupOptions []auditOption

	for _, entry := range entries {
		if isPrivateChat(entry.ChatID) {
			continue
		}

		name, _ := names.chat(entry.ChatID)
		groupOptions = append(groupOptions, auditOption{
			Value: strconv.FormatInt(entry.ChatID, 10), Label: name, Selected: sel.ChatID == entry.ChatID,
		})
	}

	slices.SortFunc(groupOptions, func(a, b auditOption) int {
		if c := strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); c != 0 {
			return c
		}

		return strings.Compare(a.Value, b.Value)
	})

	return append(options, groupOptions...)
}

func auditRowOf(event audit.Event, people auditPeople, names scheduleNames) auditRow {
	row := auditRow{
		Time:   event.At.UTC().Format(auditTimeFmt) + " UTC",
		Who:    people.label(event.ActorID),
		Source: string(event.Source),
		Action: auditActionLabel(event.Action),
		Detail: event.Detail,
	}

	if event.Scope == audit.ScopeChat {
		row.ChatName, row.ChatHref = names.chat(event.ChatID)
	} else {
		row.ChatName = auditGlobalLabel
	}

	row.Target, row.Old, row.New = auditChange(event)
	row.HasChange = row.Old != "" || row.New != ""

	return row
}

// auditChange words the target and the old and new value of an event. A
// setting is shown by its label and its values as the settings pages show
// them; a prompt or multiline value arrives as a fingerprint and is shown as
// it is.
func auditChange(event audit.Event) (target, oldValue, newValue string) {
	switch event.Action {
	case audit.ActionSettingSet, audit.ActionSettingClear:
		spec, ok := findFieldSpec(adminconfig.GlobalFieldSpecs(), event.Target)
		if !ok {
			return event.Target, event.OldValue, event.NewValue
		}

		return spec.Label, auditSettingValue(spec, event.OldValue, ""), auditSettingValue(spec, event.NewValue, "")
	case audit.ActionChatOverrideSet, audit.ActionChatOverrideClear:
		spec, ok := findFieldSpec(adminconfig.ChatFieldSpecs(), event.Target)
		if !ok {
			return event.Target, event.OldValue, event.NewValue
		}

		return spec.Label, auditSettingValue(spec, event.OldValue, auditNotSet), auditSettingValue(spec, event.NewValue, auditNotSet)
	case audit.ActionPromptSet, audit.ActionPromptReset:
		return adminconfig.PromptFeatureLabel(adminconfig.PromptFeature(event.Target)),
			orText(event.OldValue, auditNoTemplate), orText(event.NewValue, auditNoTemplate)
	case audit.ActionAccessPolicy:
		return "Access policy", event.OldValue, event.NewValue
	case audit.ActionAccessAllowlistAdd, audit.ActionAccessAllowlistDrop:
		return "Allowlist", event.OldValue, event.NewValue
	case audit.ActionBackupImport, audit.ActionBackupExport:
		return "Configuration", event.OldValue, event.NewValue
	case audit.ActionProfileCreate, audit.ActionProfileUpdate, audit.ActionProfileDelete:
		// The target is the stored profile ID; the values are the compact
		// summaries (name, actions, thresholds), which name the profile.
		return auditProfileTarget, event.OldValue, event.NewValue
	case audit.ActionStickerImport, audit.ActionStickerSetEnable, audit.ActionStickerSetDisable, audit.ActionStickerSetRemove:
		return "Sticker set " + event.Target, event.OldValue, event.NewValue
	case audit.ActionStickerEntryUpdate:
		return "Sticker " + event.Target, event.OldValue, event.NewValue
	default:
		return event.Target, event.OldValue, event.NewValue
	}
}

func findFieldSpec(specs []adminconfig.FieldSpec, name string) (adminconfig.FieldSpec, bool) {
	for _, spec := range specs {
		if spec.Name == name {
			return spec, true
		}
	}

	return adminconfig.FieldSpec{}, false
}

// auditSettingValue shows a stored setting value as the settings pages do. An
// empty value shows as unset when the caller names what that means (a chat
// override inherits); otherwise DisplayValue words it. A multiline field holds
// a fingerprint, shown as is.
func auditSettingValue(spec adminconfig.FieldSpec, raw, unset string) string {
	switch {
	case raw == "" && unset != "":
		return unset
	case spec.Multiline && raw != "":
		return raw
	default:
		return adminconfig.DisplayValue(spec, raw)
	}
}

func orText(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}
