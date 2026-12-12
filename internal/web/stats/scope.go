package stats

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/statistics"
)

// Query is the selection a statistics URL carries: one chat or all, a
// profile, a decision model.
type Query struct {
	Chat    int64
	ChatSet bool
	Profile string
	Model   string
}

// maxModelIDBytes mirrors the collector's bound on a model identifier.
const maxModelIDBytes = 128

// IsKnownProfileID reports whether a URL's profile value can name an
// interaction profile: a built-in one or one of the custom shape. A custom ID
// need not exist any more: statistics outlive a deleted profile and still read
// as "Deleted profile". The collector only matches the string, so an ID that
// never existed selects nothing.
func IsKnownProfileID(profile string) bool {
	id := adminconfig.InteractionProfile(profile)

	return adminconfig.IsValidInteractionProfile(id) || adminconfig.IsCustomProfileID(id)
}

// ParseQuery reads the selection from URL parameters. Unknown profiles,
// oversized or malformed values are ignored (the page falls back to All),
// so a hand-edited URL cannot reach the collector with garbage.
func ParseQuery(v url.Values) Query {
	var q Query

	if raw := v.Get("chat"); raw != "" {
		// A positive ID is a private chat, whose ID is the user's: the pages
		// never name, link or select one.
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id < 0 {
			q.Chat, q.ChatSet = id, true
		}
	}

	if p := v.Get("profile"); p != "" && IsKnownProfileID(p) {
		q.Profile = p
	}

	if m := v.Get("model"); m != "" && len(m) <= maxModelIDBytes && !strings.ContainsFunc(m, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		q.Model = m
	}

	return q
}

// Scope is the snapshot scope of the selection.
func (q Query) Scope() statistics.InteractionScope {
	if !q.ChatSet {
		return statistics.GlobalScope()
	}

	return statistics.ChatScope(q.Chat)
}

// Filters is the snapshot filter set of the selection.
func (q Query) Filters() statistics.InteractionFilters {
	return statistics.InteractionFilters{Profile: q.Profile, DecisionModel: q.Model}
}

// Narrowed reports whether the selection is not the whole dataset.
func (q Query) Narrowed() bool { return q.ChatSet || q.Profile != "" || q.Model != "" }

// Values encodes the selection as URL parameters (empty values left out).
func (q Query) Values() url.Values {
	v := url.Values{}
	if q.ChatSet {
		v.Set("chat", strconv.FormatInt(q.Chat, 10))
	}

	if q.Profile != "" {
		v.Set("profile", q.Profile)
	}

	if q.Model != "" {
		v.Set("model", q.Model)
	}

	return v
}

// Suffix is the selection as a query string for a link: "" or "?profile=x".
func (q Query) Suffix() string {
	if enc := q.Values().Encode(); enc != "" {
		return "?" + enc
	}

	return ""
}

// Choice is one option of a scope-bar select.
type Choice struct {
	Value, Label string
	Selected     bool
}

// ScopeBar is the selection bar on top of the interaction views: a GET form
// with the chat, profile and decision-model filters, and the start of the
// observation period.
type ScopeBar struct {
	// Action is the page the form submits to; Hidden carries the page's own
	// parameters (compare's "by").
	Action string
	Hidden map[string]string

	Chats    []Choice
	Profiles []Choice
	Models   []Choice
	// Kinds and Origins are the LLM request page's selects.
	Kinds   []Choice
	Origins []Choice

	// Label describes the current selection in words.
	Label string
	// PeriodStart is the observation period start (UTC); Resets how many
	// resets the dataset has seen.
	PeriodStart string
	Resets      uint64
	Narrowed    bool
	// ClearHref drops the selection.
	ClearHref string
}

// periodFormat is the layout of every timestamp on the statistics pages.
const periodFormat = "2006-01-02 15:04 UTC"

func formatTime(t time.Time) string { return t.UTC().Format(periodFormat) }

// chatLabel names a chat without revealing a person: a group is shown by its
// numeric ID; a positive ID is a private chat, whose ID is the user's, so it
// is never printed.
func chatLabel(id int64) string {
	if id > 0 {
		return "Private chat"
	}

	return "Chat " + strconv.FormatInt(id, 10)
}

// NewScopeBar builds the scope bar. global is the unfiltered snapshot (the
// source of the choices), snap the snapshot of the selection (the source of
// the period).
func NewScopeBar(global, snap statistics.InteractionSnapshot, q Query, action string, hidden map[string]string) *ScopeBar {
	bar := &ScopeBar{
		Action: action, Hidden: hidden, Resets: snap.Period.Resets,
		PeriodStart: formatTime(snap.Period.StartedAt), Narrowed: q.Narrowed(),
		ClearHref: action,
	}

	if len(hidden) > 0 {
		v := url.Values{}
		for k, val := range hidden {
			v.Set(k, val)
		}

		bar.ClearHref += "?" + v.Encode()
	}

	// Chats: groups only, as observed; a selected chat stays selectable even
	// when it has vanished from the dataset (a reset).
	bar.Chats = []Choice{{Value: "", Label: "All chats", Selected: !q.ChatSet}}

	chats := observedChats(global)
	if q.ChatSet && q.Chat < 0 && !slices.Contains(chats, q.Chat) {
		chats = append(chats, q.Chat)
		slices.Sort(chats)
	}

	for _, id := range chats {
		bar.Chats = append(bar.Chats, Choice{
			Value: strconv.FormatInt(id, 10), Label: chatLabel(id), Selected: q.ChatSet && q.Chat == id,
		})
	}

	bar.Profiles = profileChoices(global, q)

	bar.Models = []Choice{{Value: "", Label: "All decision models", Selected: q.Model == ""}}

	models := observedDecisionModels(global)
	if q.Model != "" && !slices.Contains(models, q.Model) {
		models = append(models, q.Model)
		slices.Sort(models)
	}

	for _, m := range models {
		bar.Models = append(bar.Models, Choice{Value: m, Label: m, Selected: q.Model == m})
	}

	bar.Label = selectionLabel(q)

	return bar
}

// profileChoices lists "All profiles", the built-in profiles, the custom
// profiles by name, then the custom profiles the dataset still holds
// statistics for although they were deleted (labelled "Deleted profile"), and
// the selected profile when it is none of those.
func profileChoices(global statistics.InteractionSnapshot, q Query) []Choice {
	choices := []Choice{{Value: "", Label: "All profiles", Selected: q.Profile == ""}}
	listed := map[string]bool{}

	for _, option := range adminconfig.ProfileEnumOptions() {
		listed[option.Value] = true
		choices = append(choices, Choice{Value: option.Value, Label: option.Label, Selected: q.Profile == option.Value})
	}

	extra := observedCustomProfiles(global)
	if q.Profile != "" && adminconfig.IsCustomProfileID(adminconfig.InteractionProfile(q.Profile)) && !slices.Contains(extra, q.Profile) {
		extra = append(extra, q.Profile)
		slices.Sort(extra)
	}

	for _, id := range extra {
		if listed[id] {
			continue
		}

		choices = append(choices, Choice{
			Value: id, Label: profileLabel(id), Selected: q.Profile == id,
		})
	}

	return choices
}

// observedCustomProfiles lists the tracked custom profile IDs of a snapshot.
// The overflow bucket has no ID.
func observedCustomProfiles(snap statistics.InteractionSnapshot) []string {
	seen := map[string]struct{}{}

	add := func(profile string, overflow bool) {
		if !overflow && adminconfig.IsCustomProfileID(adminconfig.InteractionProfile(profile)) {
			seen[profile] = struct{}{}
		}
	}

	for _, b := range snap.Decision.Buckets {
		add(b.Profile, b.ProfileOverflow)
	}

	for _, b := range snap.Execution.Buckets {
		add(b.Profile, b.ProfileOverflow)
	}

	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}

	slices.Sort(out)

	return out
}

func selectionLabel(q Query) string {
	parts := []string{"All chats"}
	if q.ChatSet {
		parts[0] = chatLabel(q.Chat)
	}

	if q.Profile != "" {
		parts = append(parts, "profile "+profileLabel(q.Profile))
	}

	if q.Model != "" {
		parts = append(parts, "decision model "+q.Model)
	}

	return strings.Join(parts, ", ")
}

// observedChats lists the group chats a snapshot knows, by ID. Overflow
// buckets have no ID; private chats (positive IDs) are not listed.
func observedChats(snap statistics.InteractionSnapshot) []int64 {
	seen := map[int64]struct{}{}

	add := func(id *int64) {
		if id != nil && *id < 0 {
			seen[*id] = struct{}{}
		}
	}

	for _, b := range snap.Decision.Buckets {
		add(b.ChatID)
	}

	for _, b := range snap.Execution.Buckets {
		add(b.ChatID)
	}

	if snap.Preflight != nil {
		for _, c := range snap.Preflight.Chats {
			add(c.ChatID)
		}
	}

	out := make([]int64, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}

	slices.Sort(out)

	return out
}

// observedDecisionModels lists the tracked decision models of a snapshot.
// Overflow buckets and the unset model are not offered as filters.
func observedDecisionModels(snap statistics.InteractionSnapshot) []string {
	seen := map[string]struct{}{}

	for _, b := range snap.Decision.Buckets {
		if b.DecisionModelOverflow || b.DecisionModel == nil || *b.DecisionModel == "" {
			continue
		}

		seen[*b.DecisionModel] = struct{}{}
	}

	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}

	slices.Sort(out)

	return out
}
