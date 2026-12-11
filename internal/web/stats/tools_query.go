package stats

import (
	"net/url"
	"strconv"
	"strings"

	"telegram-ollama-reply-bot/internal/statistics"
)

// Views of the tools page.
const (
	// ToolsViewAll lists every tool (the default); ToolsViewModels compares
	// the generation models, per mode.
	ToolsViewAll    = ""
	ToolsViewModels = "models"
)

// toolsPath is the page the tool views live under.
const toolsPath = "/statistics/tools"

// ToolQuery is the selection of a tools URL: a chat or all, the view, and
// the table's sort order. Unlike the interaction views the tool dataset has
// no profile or decision-model dimension, so those parameters do not apply.
type ToolQuery struct {
	Chat    int64
	ChatSet bool
	View    string
	// Sort is a key of toolColumns (empty for the default order); Dir is
	// "asc", "desc" or empty for the column's natural direction.
	Sort, Dir string
}

// ParseToolQuery reads the selection from URL parameters. Everything is
// validated against a whitelist: an unknown column, view or direction is
// ignored, so a hand-edited URL falls back to the default order.
func ParseToolQuery(v url.Values) ToolQuery {
	base := ParseQuery(v)
	q := ToolQuery{Chat: base.Chat, ChatSet: base.ChatSet}

	if v.Get("view") == ToolsViewModels {
		q.View = ToolsViewModels
	}

	if col := toolColumnByKey(v.Get("sort")); col != nil {
		q.Sort = col.key

		if d := v.Get("dir"); d == "asc" || d == "desc" {
			q.Dir = d
		}
	}

	return q
}

// Scope is the snapshot scope of the selection.
func (q ToolQuery) Scope() statistics.InteractionScope {
	return Query{Chat: q.Chat, ChatSet: q.ChatSet}.Scope()
}

// values encodes the selection; keys with empty values are left out.
func (q ToolQuery) values() url.Values {
	v := Query{Chat: q.Chat, ChatSet: q.ChatSet}.Values()

	if q.View != "" {
		v.Set("view", q.View)
	}

	if q.Sort != "" {
		v.Set("sort", q.Sort)

		if q.Dir != "" {
			v.Set("dir", q.Dir)
		}
	}

	return v
}

// ChatSuffix is the part of the selection a link to another tool page keeps.
func (q ToolQuery) ChatSuffix() string {
	return Query{Chat: q.Chat, ChatSet: q.ChatSet}.Suffix()
}

// href is the tools page with the selection.
func (q ToolQuery) href() string {
	if enc := q.values().Encode(); enc != "" {
		return toolsPath + "?" + enc
	}

	return toolsPath
}

// detailHref is a tool's detail page, keeping the chat.
func (q ToolQuery) detailHref(name string) string {
	return toolsPath + "/" + url.PathEscape(name) + q.ChatSuffix()
}

// toolChatChoices builds the scope bar: the tracked group chats, plus the
// selected one if it has vanished (a reset). Private chats (positive IDs)
// are never listed.
func newToolScopeBar(snap statistics.ToolSnapshot, chats []int64, q ToolQuery, action string, hidden map[string]string) *ScopeBar {
	bar := &ScopeBar{
		Action: action, Hidden: hidden, Resets: snap.Period.Resets,
		PeriodStart: formatTime(snap.Period.StartedAt), Narrowed: q.ChatSet, ClearHref: action,
		Label: "All chats",
	}

	if len(hidden) > 0 {
		v := url.Values{}
		for k, val := range hidden {
			v.Set(k, val)
		}

		bar.ClearHref += "?" + v.Encode()
	}

	if q.ChatSet {
		bar.Label = chatLabel(q.Chat)
	}

	bar.Chats = []Choice{{Value: "", Label: "All chats", Selected: !q.ChatSet}}

	listed := false

	for _, id := range chats {
		if id >= 0 {
			continue
		}

		listed = listed || (q.ChatSet && id == q.Chat)

		bar.Chats = append(bar.Chats, Choice{
			Value: strconv.FormatInt(id, 10), Label: chatLabel(id), Selected: q.ChatSet && q.Chat == id,
		})
	}

	if q.ChatSet && !listed {
		bar.Chats = append(bar.Chats, Choice{Value: strconv.FormatInt(q.Chat, 10), Label: chatLabel(q.Chat), Selected: true})
	}

	return bar
}

// toolHidden are the page's own form parameters kept by the scope bar.
func toolHidden(q ToolQuery) map[string]string {
	h := map[string]string{}

	if q.View != "" {
		h["view"] = q.View
	}

	if q.Sort != "" {
		h["sort"] = q.Sort

		if q.Dir != "" {
			h["dir"] = q.Dir
		}
	}

	return h
}

// toolNotices are the warnings that belong to a whole tool selection: the
// same facts the Telegram screen and the JSON export disclose.
func toolNotices(snap statistics.ToolSnapshot, q ToolQuery) []string {
	var notes []string

	if snap.UntrackedSelection != "" {
		notes = append(notes, strings.ToUpper(snap.UntrackedSelection[:1])+snap.UntrackedSelection[1:]+".")
	}

	if !snap.PerChatComplete {
		notes = append(notes, "Per-chat attribution is incomplete: chat overflow folded some observations, which cannot be attributed to a chat.")
	}

	if !q.ChatSet && !snap.ModelAttributionComplete {
		notes = append(notes, "Model attribution is incomplete: model overflow folded some observations into the overflow model.")
	}

	if snap.Catalog.Omitted > 0 {
		notes = append(notes, strconv.Itoa(snap.Catalog.Omitted)+" registered tools are folded into the other_registered row: the collector tracks a bounded number of tools.")
	}

	if snap.OversizedIDFolds > 0 {
		notes = append(notes, "Some identifiers were over the size bound and were folded into overflow rows.")
	}

	switch snap.Persistence.State {
	case statistics.PersistWriteFailing:
		notes = append(notes, "Saving statistics is failing; recent data is held in memory and retried.")
	case statistics.PersistDisabledNewerFormat:
		notes = append(notes, "Persistence is disabled (the stored data uses a newer format); statistics are memory-only.")
	case statistics.PersistDisabledQuarantineFailed:
		notes = append(notes, "Persistence is disabled (the stored data was unreadable and could not be set aside); statistics are memory-only.")
	case statistics.PersistEnabled, statistics.PersistNotConfigured:
	}

	return notes
}

// toolHasData reports whether a snapshot holds any tool observation. Rows of
// registered tools without use exist even in a fresh period, so they do not
// count.
func toolHasData(snap statistics.ToolSnapshot) bool {
	for _, t := range snap.Turns {
		if t.Turns > 0 {
			return true
		}
	}

	return snap.Totals.Counters.Attempts > 0
}

func toolEmptyMessage(q ToolQuery) string {
	if q.ChatSet {
		return "No tool observations match the selected chat. Observations may exist in other chats, or may have been folded into overflow rows."
	}

	return "No tool observations in this period yet. A turn is recorded when it advertised tools to the model, whether or not it called one."
}
