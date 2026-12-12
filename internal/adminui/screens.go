package adminui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// ButtonStyleDanger marks destructive buttons for the presentation layer.
const ButtonStyleDanger = "danger"

// Button is a UI-logic button: a plain label plus already-encoded callback
// data. Styles are hints; the adapter maps them to Telegram button styles.
type Button struct {
	Label string
	Data  string
	Style string
}

// ButtonRow is one row of buttons.
type ButtonRow []Button

// DocumentPayload carries a screen payload that is better delivered as a
// document (large prompt bodies).
type DocumentPayload struct {
	Filename string
	Content  []byte
}

// PhotoPayload carries a payload delivered as an inline photo (statistics
// PNG reports). Telegram re-encodes bot-sent photos, so the filename is
// only the upload's multipart name, not a preserved attachment name.
type PhotoPayload struct {
	Filename string
	Caption  string
	Content  []byte
}

// Screen is a renderable snapshot: plain text (no parse mode — titles,
// usernames, and values are third-party controlled) plus a button grid.
type Screen struct {
	Text       string
	Rows       []ButtonRow
	AsDocument *DocumentPayload
}

// PromptViewDocumentThreshold is the body size above which "View" sends a
// document instead of a plain message.
const PromptViewDocumentThreshold = 3500

// screenBuilder carries the sequence number every button must encode. It is
// constructed with the seq the screen's buttons will carry, i.e. the session
// Seq AFTER the commit that renders this screen.
type screenBuilder struct {
	seq uint32
}

func (b screenBuilder) btn(label, verb string, args ...string) Button {
	return Button{Label: label, Data: EncodeAction(verb, b.seq, args...)}
}

func (b screenBuilder) danger(label, verb string, args ...string) Button {
	button := b.btn(label, verb, args...)
	button.Style = ButtonStyleDanger

	return button
}

// footerRow is the last row of every screen below the dashboard: back in the
// navigation stack, the dashboard shortcut, and closing the menu.
func (b screenBuilder) footerRow() ButtonRow {
	return ButtonRow{b.btn("‹ Back", VerbBack), b.btn("⌂ Home", VerbHome), b.closeButton()}
}

func (b screenBuilder) closeButton() Button {
	return b.btn("✕ Close", VerbClose)
}

// DashboardData feeds the dashboard screen.
type DashboardData struct {
	Summary     adminconfig.AccessSummary
	RecentChats []adminconfig.ChatCatalogEntry
	Uptime      time.Duration
	// Stickers shows the sticker catalog entry (a catalog is wired).
	Stickers bool
	// PrivacyModeBlocked warns that participation cannot see group messages.
	PrivacyModeBlocked bool
	// DebugLogging warns that the stored log level is debug.
	DebugLogging bool
	// NoChatModel warns that no global chat model is selected: chats
	// without their own override get no replies.
	// REBASE(#231): raise a models.unavailable adminalert incident (#230)
	// for this state too; the dashboard line stays.
	NoChatModel bool
}

func (b screenBuilder) dashboard(data DashboardData) *Screen {
	var text strings.Builder
	text.WriteString("🛠 Admin\n\n")
	fmt.Fprintf(&text, "Access policy: %s — %d allowlisted chat(s)\n", data.Summary.Policy, data.Summary.AllowlistCount)
	fmt.Fprintf(&text, "Uptime: %s\n", formatDuration(data.Uptime))
	if data.NoChatModel {
		text.WriteString("\n⚠️ " + adminconfig.WarningNoChatModel + " " +
			"Pick one in 🌍 Global settings ▸ 🤖 Models.\n")
	}
	if data.PrivacyModeBlocked {
		text.WriteString("\n⚠️ Privacy mode is on: proactive participation sees all messages only in groups " +
			"where the bot is an admin. Disable it in @BotFather or set BOT__TELEGRAM__READ_ALL_GROUP_MESSAGES=true.\n")
	}
	if data.DebugLogging {
		text.WriteString("\n⚠️ " + adminconfig.WarningDebugLogging + " " +
			"Set the log level back in 🌍 Global settings ▸ ⚙ System when the investigation is done.\n")
	}

	rows := make([]ButtonRow, 0, 5)
	if len(data.RecentChats) > 0 {
		row := make(ButtonRow, 0, len(data.RecentChats))
		for _, chat := range data.RecentChats {
			row = append(row, b.btn(truncateRunes(ChatEntryName(chat), 20), VerbChat, strconv.FormatInt(chat.ChatID, 10)))
		}
		rows = append(rows, row)
	}

	rows = append(rows,
		ButtonRow{b.btn("💬 Chats", VerbCatalog, "1"), b.btn("🌍 Global settings", VerbGlobalSet)},
		ButtonRow{b.btn("📝 Prompts", VerbPrompts), b.btn("🔐 Access", VerbAccess)},
	)
	last := ButtonRow{b.btn("📊 Statistics", VerbStats)}
	if data.Stickers {
		last = append(last, b.btn("🎟 Stickers", VerbStickers))
	}
	rows = append(rows, last, ButtonRow{b.closeButton()})

	return &Screen{Text: text.String(), Rows: rows}
}

// CatalogData feeds the chat catalog screen.
type CatalogData struct {
	Page   adminconfig.ChatPage
	Filter adminconfig.ChatFilter
	Search string
}

func (b screenBuilder) catalog(data CatalogData) *Screen {
	var text strings.Builder
	title := "💬 Chats"
	if data.Search != "" {
		title += fmt.Sprintf(" — search %q", truncateRunes(data.Search, 48))
	}
	text.WriteString(title + "\n")
	fmt.Fprintf(&text, "Filter: %s — %d chat(s) — page %d/%d\n\n", catalogFilterLabel(data.Filter), data.Page.Total, data.Page.Page, data.Page.Pages)

	if len(data.Page.Entries) == 0 {
		text.WriteString("No chats found.\n")
	}
	for i, chat := range data.Page.Entries {
		number := (data.Page.Page-1)*adminconfig.DefaultChatPageSize + i + 1
		fmt.Fprintf(&text, "%d. %s — %s — %d\n", number,
			truncateRunes(ChatEntryName(chat), 32), chatTypeShort(chat.ChatType), chat.ChatID)
	}

	rows := make([]ButtonRow, 0, 8)

	// The global scope heads the list for quick access; search results hold
	// chats only.
	if data.Search == "" {
		rows = append(rows, ButtonRow{b.btn("🌍 Global", VerbGlobalSet)})
	}

	// Two chat buttons per row.
	for i := 0; i < len(data.Page.Entries); i += 2 {
		row := ButtonRow{b.chatEntryButton(data.Page.Entries[i])}
		if i+1 < len(data.Page.Entries) {
			row = append(row, b.chatEntryButton(data.Page.Entries[i+1]))
		}
		rows = append(rows, row)
	}

	nav := ButtonRow{}
	if data.Page.Page > 1 {
		nav = append(nav, b.btn("‹ Prev", VerbCatalog, strconv.Itoa(data.Page.Page-1)))
	}
	nav = append(nav, b.btn(filterToggleLabel(data.Filter, adminconfig.ChatFilterAll), VerbCatalog, string(adminconfig.ChatFilterAll)))
	nav = append(nav, b.btn(filterToggleLabel(data.Filter, adminconfig.ChatFilterGroups), VerbCatalog, string(adminconfig.ChatFilterGroups)))
	nav = append(nav, b.btn(filterToggleLabel(data.Filter, adminconfig.ChatFilterPrivate), VerbCatalog, string(adminconfig.ChatFilterPrivate)))
	if data.Page.Page < data.Page.Pages {
		nav = append(nav, b.btn("Next ›", VerbCatalog, strconv.Itoa(data.Page.Page+1)))
	}
	rows = append(rows, nav)

	rows = append(rows,
		ButtonRow{b.btn("🔍 Search", VerbCatalog, "s")},
		b.footerRow(),
	)

	return &Screen{Text: text.String(), Rows: rows}
}

func (b screenBuilder) chatEntryButton(chat adminconfig.ChatCatalogEntry) Button {
	return b.btn(truncateRunes(ChatEntryName(chat), 18), VerbChat, strconv.FormatInt(chat.ChatID, 10))
}

type PromptsMenuData struct {
	ChatScope int64 // 0 = global scope
	ChatName  string
	Overview  []adminconfig.PromptStatus
}

func (b screenBuilder) promptsMenu(data PromptsMenuData) *Screen {
	var text strings.Builder
	if data.ChatScope != 0 {
		fmt.Fprintf(&text, "📝 Prompts — chat %s\n\n", truncateRunes(data.ChatName, 48))
	} else {
		text.WriteString("📝 Prompts — global\n\n")
	}

	for _, status := range data.Overview {
		line := fmt.Sprintf("• %s — effective: %s", promptFeatureLabel(status.Feature), promptSourceLabel(status.Effective))
		if data.ChatScope != 0 && status.HasChatStored {
			line += " [chat override]"
		}
		text.WriteString(line + "\n")
	}

	rows := []ButtonRow{}
	for _, feature := range []adminconfig.PromptFeature{
		adminconfig.PromptFeatureChat,
		adminconfig.PromptFeatureSummarize,
		adminconfig.PromptFeatureImageRecognition,
		decisionInstructions,
	} {
		code, _ := PromptFeatureCode(feature)
		rows = append(rows, ButtonRow{b.btn(promptFeatureLabel(feature), VerbPromptFeat, code)})
	}
	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

// instructionsPreviewRunes bounds the instructions shown on their screen.
const instructionsPreviewRunes = 300

// PromptDetailData feeds one prompt's detail screen.
type PromptDetailData struct {
	Feature      adminconfig.PromptFeature
	ChatScope    int64
	ChatName     string
	Status       adminconfig.PromptStatus
	ActiveBody   string
	ActiveSource adminconfig.PromptSource
	BuiltinBody  string
	HasBuiltin   bool
}

func (b screenBuilder) promptDetail(data PromptDetailData) *Screen {
	code, _ := PromptFeatureCode(data.Feature)

	var text strings.Builder
	scope := "global"
	if data.ChatScope != 0 {
		scope = "chat " + truncateRunes(data.ChatName, 40)
	}
	fmt.Fprintf(&text, "📝 Prompt: %s — %s\n\n", promptFeatureLabel(data.Feature), scope)
	fmt.Fprintf(&text, "Effective source: %s\n", promptSourceLabel(data.ActiveSource))
	fmt.Fprintf(&text, "Active body: %d chars\n", utf8.RuneCountInString(data.ActiveBody))
	if data.ChatScope != 0 && data.Status.HasChatStored {
		text.WriteString("Chat override stored.\n")
	}
	if data.Feature == decisionInstructions {
		if data.ActiveBody != "" {
			fmt.Fprintf(&text, "\n%s\n", truncateRunes(data.ActiveBody, instructionsPreviewRunes))
		}
	} else if data.Status.HasGlobalStored {
		text.WriteString("Global template stored.\n")
	}

	rows := []ButtonRow{
		{b.btn("View", VerbPromptView, code)},
		{b.btn("⬇️ Download active", VerbPromptDL, code)},
	}
	if data.HasBuiltin {
		rows = append(rows, ButtonRow{b.btn("⬇️ Download built-in", VerbPromptBL, code)})
	}
	rows = append(rows,
		ButtonRow{b.btn("✏️ Replace via text", VerbPromptText, code)},
		ButtonRow{b.btn("📎 Upload file", VerbPromptUp, code)},
	)

	if data.ChatScope != 0 {
		if data.Status.HasChatStored {
			rows = append(rows, ButtonRow{b.danger("↺ Use global prompt", VerbPromptRstC, code)})
		}
	} else if data.Status.HasGlobalStored {
		label := "↺ Reset to built-in"
		if data.Feature == decisionInstructions {
			label = "↺ Reset to default (none)"
		}
		rows = append(rows, ButtonRow{b.danger(label, VerbPromptRstG, code)})
	}

	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

// AccessData feeds the access policy screen. Entries is ONE page of the
// allowlist (paginated like the catalog so the screen always fits Telegram's
// message and keyboard limits); Total is the full entry count.
type AccessData struct {
	Summary adminconfig.AccessSummary
	Entries []adminconfig.AllowlistEntry
	Total   int
	Page    int
	Pages   int
}

func (b screenBuilder) access(data AccessData) *Screen {
	var text strings.Builder
	text.WriteString("🔐 Access\n\n")
	fmt.Fprintf(&text, "Policy: %s\n", data.Summary.Policy)
	if data.Summary.Policy == adminconfig.AccessPolicyAllowlist {
		text.WriteString("Only allowlisted chats are served (admin DMs are always exempt).\n")
	} else {
		text.WriteString("Every chat is served; allowlist membership is kept for reference.\n")
	}
	fmt.Fprintf(&text, "\nAllowlist (%d", data.Total)
	if data.Pages > 1 {
		fmt.Fprintf(&text, ", page %d of %d", data.Page, data.Pages)
	}
	text.WriteString("):\n")
	if len(data.Entries) == 0 {
		text.WriteString("(empty — no ordinary chats are allowed under the allowlist policy)\n")
	}
	first := (data.Page - 1) * adminconfig.DefaultChatPageSize
	for i, entry := range data.Entries {
		fmt.Fprintf(&text, "%d. %s — %d%s\n", first+i+1,
			truncateRunes(allowlistEntryName(entry), 32), entry.ChatID, allowlistAddedMark(entry))
	}

	rows := make([]ButtonRow, 0, 8)
	for _, entry := range data.Entries {
		// One per row, so the name and the ID both stay readable.
		id := strconv.FormatInt(entry.ChatID, 10)
		label := id
		if name := allowlistEntryName(entry); name != id {
			label = truncateRunes(name, 28) + " (" + id + ")"
		}
		rows = append(rows, ButtonRow{b.danger("✕ "+label, VerbAllowRem, id)})
	}

	if data.Pages > 1 {
		nav := ButtonRow{}
		if data.Page > 1 {
			nav = append(nav, b.btn("‹ Prev", VerbAccess, strconv.Itoa(data.Page-1)))
		}
		if data.Page < data.Pages {
			nav = append(nav, b.btn("Next ›", VerbAccess, strconv.Itoa(data.Page+1)))
		}
		rows = append(rows, nav)
	}

	rows = append(rows, ButtonRow{b.btn("➕ Add chat", VerbCatalog, "a")})

	if data.Summary.Policy == adminconfig.AccessPolicyAllowlist {
		rows = append(rows, ButtonRow{b.danger("Switch to allow_all", VerbAccessPol, string(adminconfig.AccessPolicyAllowAll))})
	} else {
		rows = append(rows, ButtonRow{b.btn("Switch to allowlist", VerbAccessPol, string(adminconfig.AccessPolicyAllowlist))})
	}

	rows = append(rows, b.footerRow())

	return &Screen{Text: text.String(), Rows: rows}
}

// StatisticsData feeds the statistics screen: the general JSON blob plus,
// when the collector is wired, the interaction view.
type StatisticsData struct {
	General     string
	Interaction *InteractionStatsView
}

// InteractionStatsView is the rendered interaction-statistics section. The
// summary lines are pre-formatted; the screen shows scope-level totals only
// (per-bucket detail lives in the JSON export).
type InteractionStatsView struct {
	Mode            string
	RubricVersion   int
	PeriodStartedAt time.Time
	PeriodResets    uint64
	ScopeLabel      string
	ProfileLabel    string
	ModelLabel      string
	Summary         []string
	Warning         string
	HasData         bool
	// Narrowed marks a scope/filter-narrowed view: its empty state says
	// "no observations match" instead of claiming an empty dataset.
	Narrowed bool
}

// statisticsScreenBudget caps the statistics screen text (runes).
const statisticsScreenBudget = 3800

// statistics lays out the header, the JSON, then the interaction section.
// The interaction section is composed first and always shown whole; the
// JSON gets what is left of the budget and is cut at a line boundary.
func (b screenBuilder) statistics(data StatisticsData) *Screen {
	const header = "📊 Statistics\n\n"
	interaction := ""

	var rows []ButtonRow
	refresh := b.btn("Refresh", VerbStats)

	if data.Interaction == nil {
		rows = append(rows, ButtonRow{refresh})
	} else {
		v := data.Interaction
		interaction = "\n\n🔗 Interaction (" + v.Mode + ", rubric v" + strconv.Itoa(v.RubricVersion) + ")\n"
		interaction += "Period since " + v.PeriodStartedAt.Format("2006-01-02 15:04") +
			" · resets: " + strconv.FormatUint(v.PeriodResets, 10) + "\n"
		interaction += "Scope: " + v.ScopeLabel + " · profile: " + v.ProfileLabel + " · model: " + v.ModelLabel + "\n\n"
		switch {
		case v.HasData:
			for _, line := range v.Summary {
				interaction += line + "\n"
			}
		case v.Narrowed:
			interaction += "No observations match this selection.\n"
		default:
			interaction += "No interaction observations yet.\n"
		}
		if v.Warning != "" {
			interaction += "\n⚠️ " + v.Warning + "\n"
		}

		rows = append(rows,
			ButtonRow{
				b.btn("Scope ▸ "+truncateRunes(v.ScopeLabel, 16), VerbStatsScope),
				b.btn("Profile ▸ "+truncateRunes(v.ProfileLabel, 16), VerbStatsProfile),
			},
			ButtonRow{
				b.btn("Model ▸ "+truncateRunes(v.ModelLabel, 16), VerbStatsModel),
				b.btn("⬇ Export JSON", VerbStatsExport),
			},
			ButtonRow{
				b.danger("Reset interaction", VerbStatsResetI),
				b.danger("Reset general", VerbStatsResetG),
			},
			ButtonRow{refresh, b.btn("🧰 Tool statistics", VerbToolStats)},
		)
	}

	rows = append(rows, b.footerRow())

	room := statisticsScreenBudget - utf8.RuneCountInString(header) - utf8.RuneCountInString(interaction)
	text := header + truncateLines(data.General, room) + interaction

	return &Screen{Text: truncateRunes(text, statisticsScreenBudget), Rows: rows}
}

// truncateLines shortens text to at most limit runes by dropping whole
// trailing lines and ending with a line holding only "…".
func truncateLines(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}

	const marker = "…"
	if limit < utf8.RuneCountInString(marker) {
		return ""
	}

	used := 0
	kept := 0 // byte length of the whole lines kept
	for kept < len(text) {
		end := strings.IndexByte(text[kept:], '\n')
		if end < 0 {
			break
		}
		line := text[kept : kept+end]
		// The kept lines plus "\n…" must fit.
		next := used + utf8.RuneCountInString(line) + 1
		if next+utf8.RuneCountInString(marker) > limit {
			break
		}
		used = next
		kept += end + 1
	}

	return text[:kept] + marker
}

// ToolStatsData feeds the tool statistics screen.
type ToolStatsData struct {
	View *ToolStatsView
}

// ToolStatsView is the rendered tool-usage section. The summary lines are
// pre-formatted; the full per-tool detail lives in the JSON export and PNG.
type ToolStatsView struct {
	ScopeLabel      string
	PeriodStartedAt time.Time
	PeriodResets    uint64
	Persistence     string
	Summary         []string
	Warning         string
	HasData         bool
	// Narrowed marks a chat-scoped view: its empty state says "no
	// observations match" instead of claiming an empty dataset.
	Narrowed bool
}

func (b screenBuilder) toolStats(data ToolStatsData) *Screen {
	refresh := b.btn("Refresh", VerbToolStats)
	if data.View == nil {
		return &Screen{Text: "🧰 Tool statistics\n\nStatistics are not available.", Rows: []ButtonRow{{refresh}, b.footerRow()}}
	}

	v := data.View
	text := "🧰 Tool statistics\n\n"
	text += "Period since " + v.PeriodStartedAt.Format("2006-01-02 15:04") + " · resets: " + strconv.FormatUint(v.PeriodResets, 10) + "\n"
	text += "Scope: " + v.ScopeLabel + "\n" + v.Persistence + "\n\n"
	switch {
	case v.HasData:
		for _, line := range v.Summary {
			text += line + "\n"
		}
	case v.Narrowed:
		text += "No observations match this selection.\n"
	default:
		text += "No tool statistics yet.\n"
	}
	if v.Warning != "" {
		text += "\n⚠️ " + v.Warning + "\n"
	}

	rows := []ButtonRow{
		{
			b.btn("Scope ▸ "+truncateRunes(v.ScopeLabel, 16), VerbStatsScope),
			b.btn("⬇ Export JSON + PNG", VerbToolExport),
		},
		{refresh, b.danger("Reset tool statistics", VerbStatsResetT)},
		b.footerRow(),
	}

	return &Screen{Text: truncateRunes(text, 3800), Rows: rows}
}

// StatsScopeData feeds the statistics scope picker.
type StatsScopeData struct {
	Chats   []adminconfig.ChatCatalogEntry
	Current int64
	Total   int
	Page    int
	Pages   int
}

func (b screenBuilder) statsScope(data StatsScopeData) *Screen {
	var text strings.Builder
	text.WriteString("🎯 Statistics scope\n\nPick the chat whose interaction or tool statistics to view, or stay global.\n")
	if data.Total > len(data.Chats) {
		fmt.Fprintf(&text, "Showing %d of %d chats (page %d/%d)\n\n", len(data.Chats), data.Total, data.Page, data.Pages)
	}

	rows := []ButtonRow{{b.btn(boolMark(data.Current == 0)+" Global", VerbStatsScopeSet, "g")}}
	for i := 0; i < len(data.Chats); i += 2 {
		row := ButtonRow{b.statsScopeChatButton(data.Chats[i], data.Current)}
		if i+1 < len(data.Chats) {
			row = append(row, b.statsScopeChatButton(data.Chats[i+1], data.Current))
		}
		rows = append(rows, row)
	}

	if data.Pages > 1 {
		nav := ButtonRow{}
		if data.Page > 1 {
			nav = append(nav, b.btn("‹ Prev", VerbStatsScope, strconv.Itoa(data.Page-1)))
		}
		if data.Page < data.Pages {
			nav = append(nav, b.btn("Next ›", VerbStatsScope, strconv.Itoa(data.Page+1)))
		}
		rows = append(rows, nav)
	}

	rows = append(rows, b.footerRow())

	return &Screen{Text: truncateRunes(text.String(), 3800), Rows: rows}
}

func (b screenBuilder) statsScopeChatButton(chat adminconfig.ChatCatalogEntry, current int64) Button {
	label := boolMark(chat.ChatID == current) + " " + truncateRunes(ChatEntryName(chat), 22)

	return b.btn(label, VerbStatsScopeSet, strconv.FormatInt(chat.ChatID, 10))
}

// ConfirmData feeds the confirmation screen.
type ConfirmData struct {
	Description string
	Danger      bool
}

func (b screenBuilder) confirm(data ConfirmData) *Screen {
	text := "⚠️ Confirm\n\n" + data.Description + "\n"

	confirmButton := b.btn("Confirm", VerbConfirmYes)
	if data.Danger {
		confirmButton = b.danger("Confirm (danger)", VerbConfirmYes)
	}

	rows := []ButtonRow{{confirmButton, b.btn("Cancel", VerbConfirmNo)}, {b.closeButton()}}

	return &Screen{Text: text, Rows: rows}
}

// ChatEntryName picks the best display name of a catalog entry.
func ChatEntryName(chat adminconfig.ChatCatalogEntry) string {
	switch {
	case chat.Title != "":
		return chat.Title
	case chat.DisplayName != "":
		return chat.DisplayName
	case chat.Username != "":
		return "@" + chat.Username
	default:
		return strconv.FormatInt(chat.ChatID, 10)
	}
}

func allowlistEntryName(entry adminconfig.AllowlistEntry) string {
	switch {
	case entry.Title != "":
		return entry.Title
	case entry.DisplayName != "":
		return entry.DisplayName
	case entry.Username != "":
		return "@" + entry.Username
	default:
		return strconv.FormatInt(entry.ChatID, 10)
	}
}

func allowlistAddedMark(entry adminconfig.AllowlistEntry) string {
	if entry.AddedBy == 0 {
		return ""
	}

	return fmt.Sprintf(" — added by %d", entry.AddedBy)
}

func chatTypeShort(chatType string) string {
	return chatType
}

func catalogFilterLabel(filter adminconfig.ChatFilter) string {
	switch filter {
	case adminconfig.ChatFilterGroups:
		return "groups"
	case adminconfig.ChatFilterPrivate:
		return "private"
	default:
		return "all"
	}
}

func filterToggleLabel(current, target adminconfig.ChatFilter) string {
	label := catalogFilterLabel(target)
	if current == target {
		return "● " + label
	}

	return "○ " + label
}

func promptSourceLabel(source adminconfig.PromptSource) string {
	if source == adminconfig.PromptSourceBuiltin {
		return "built-in"
	}

	return string(source)
}

func promptFeatureLabel(feature adminconfig.PromptFeature) string {
	return adminconfig.PromptFeatureLabel(feature)
}

func sourceMark(overridden bool) string {
	if overridden {
		return " (chat override)"
	}

	return ""
}

func boolMark(on bool) string {
	if on {
		return "●"
	}

	return "○"
}

func truncateRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}

	runes := []rune(text)

	return string(runes[:limit]) + "…"
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}

	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60

	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
