package stats

import (
	"net/url"
	"sort"
	"strconv"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/statistics"
)

// CompareBy is the dimension a comparison puts in its rows.
type CompareBy string

// The comparison dimensions.
const (
	ByProfile CompareBy = "profile"
	ByModel   CompareBy = "model"
	ByChat    CompareBy = "chat"
)

// ParseCompareBy reads the "by" parameter; anything unknown is by profile.
func ParseCompareBy(s string) CompareBy {
	switch CompareBy(s) {
	case ByModel:
		return ByModel
	case ByChat:
		return ByChat
	case ByProfile:
		return ByProfile
	default:
		return ByProfile
	}
}

func (b CompareBy) label() string {
	switch b {
	case ByModel:
		return "Decision model"
	case ByChat:
		return "Chat"
	case ByProfile:
		return "Profile"
	default:
		return "Profile"
	}
}

// cmpRow accumulates one row of a comparison.
type cmpRow struct {
	label    string
	rank     int // sort group: known first, then unknown, overflow last
	sortName string
	dec      statistics.InteractionOutcomeTotals
	exec     statistics.ExecutionCounters
}

// Compare answers "which profile, decision model or chat behaves
// differently?": the key rates of Participation in one table, one row per
// profile, model or chat, each rate over its own row's counts.
func Compare(snap statistics.InteractionSnapshot, q Query, by CompareBy) Page {
	p := Page{
		Key:     "compare",
		Title:   "Compare",
		Heading: "Which profile, decision model or chat behaves differently?",
		Notices: SnapshotNotices(snap),
		SubTabs: compareTabs(by, q),
	}

	if !HasData(snap) {
		p.Empty = emptyMessage(q)

		return p
	}

	rows := compareRows(snap, by)

	table := Table{
		Caption: "One row per " + lower(by.label()),
		Head: []string{by.label(), "Decisions", "Ignore", "React", "Reply", "No verdict",
			"Turns", "Reactions applied", "Text replies sent", "Turns with effect", "Turns failed"},
		Note: "Decision rates are shares of the row's decisions; turn rates are shares of the row's executed turns. No verdict: the phase ended without Ignore, React or Reply (profile disabled, model not configured, or a failure).",
	}

	var stacked []StackedInput

	for _, r := range rows {
		o := r.dec
		decided := o.Sum()
		ignore := o.SelectedIgnoreVeto + o.SelectedIgnoreBelow
		noVerdict := satSub(decided, ignore, o.SelectedReact, o.SelectedReply)
		turns := r.exec.DispatchedReact + r.exec.DispatchedReply

		table.Rows = append(table.Rows, []string{
			r.label, num(decided),
			ratio(ignore, decided), ratio(o.SelectedReact, decided), ratio(o.SelectedReply, decided), ratio(noVerdict, decided),
			num(turns),
			ratio(r.exec.ReactionsConfirmed, turns), ratio(r.exec.TextsConfirmed, turns),
			ratio(r.exec.TurnsWithEffect, turns), ratio(r.exec.TurnsFailed, turns),
		})

		stacked = append(stacked, StackedInput{
			Label: r.label, Detail: num(decided) + " decisions",
			Segments: []SegmentInput{
				{Label: "Ignore", Count: ignore, Class: classIgnore},
				{Label: "React", Count: o.SelectedReact, Class: classReact},
				{Label: "Reply", Count: o.SelectedReply, Class: classReply},
				{Label: "No verdict", Count: noVerdict, Class: classNeutral},
			},
		})
	}

	s := NewStackedBars(stacked)

	fig := Figure{
		ID: "compare", Title: "Decisions and turns by " + lower(by.label()),
		Note:  "The bars split each row's decisions; every row is scaled to its own total.",
		Table: &table, Stacked: &s,
	}

	for _, r := range rows {
		if r.rank == 2 {
			fig.Caveats = append(fig.Caveats, "The overflow row combines observations the collector folded together because it tracks a bounded number of "+
				lower(by.label())+"s; it is not one "+lower(by.label())+", and the rows above are incomplete.")

			break
		}
	}

	p.Figures = append(p.Figures, fig.Seal())

	return p
}

func lower(s string) string {
	switch s {
	case "Decision model":
		return "decision model"
	case "Chat":
		return "chat"
	default:
		return "profile"
	}
}

func compareTabs(active CompareBy, q Query) []Tab {
	var tabs []Tab

	for _, b := range []CompareBy{ByProfile, ByModel, ByChat} {
		v := q.Values()
		v.Set("by", string(b))

		tabs = append(tabs, Tab{
			Key: string(b), Label: "By " + lower(b.label()), Active: b == active,
			Href: "/statistics/compare?" + v.Encode(),
		})
	}

	return tabs
}

// CompareHidden are the scope bar's hidden fields for the compare page.
func CompareHidden(by CompareBy) map[string]string { return map[string]string{"by": string(by)} }

// CompareQuery is the "by" parameter of a compare URL.
func CompareQuery(v url.Values) CompareBy { return ParseCompareBy(v.Get("by")) }

func compareRows(snap statistics.InteractionSnapshot, by CompareBy) []cmpRow {
	rows := map[string]*cmpRow{}

	private := privateOrdinals(snap)

	row := func(chatID *int64, chatOverflow bool, profile string, profileOverflow bool, model *string, modelOverflow bool) *cmpRow {
		var key, label, name string

		rank := 0

		switch by {
		case ByChat:
			switch {
			case chatOverflow || chatID == nil:
				key, label, rank = "~overflow", "Other chats (overflow)", 2
			case *chatID > 0:
				label = "Private chat " + strconv.Itoa(private[*chatID])
				key, rank = "p"+strconv.Itoa(private[*chatID]), 1
				name = key
			default:
				label = chatLabel(*chatID)
				key, name = strconv.FormatInt(*chatID, 10), label
			}
		case ByModel:
			switch {
			case modelOverflow:
				key, label, rank = "~overflow", "Other models (overflow)", 2
			case model == nil || *model == "":
				key, label, rank, name = "", "(not set)", 1, ""
			default:
				key, label, name = *model, *model, *model
			}
		case ByProfile:
			if profileOverflow {
				key, label, rank = "~overflow", "Other profiles (overflow)", 2

				break
			}

			key, name = profile, profile
			label = profileLabel(profile)
			rank = profileRank(profile)
		}

		r, ok := rows[key]
		if !ok {
			r = &cmpRow{label: label, rank: rank, sortName: name}
			rows[key] = r
		}

		return r
	}

	for _, b := range snap.Decision.Buckets {
		r := row(b.ChatID, b.ChatOverflow, b.Profile, b.ProfileOverflow, b.DecisionModel, b.DecisionModelOverflow)
		r.dec = addOutcomes(r.dec, b.Counters)
	}

	for _, b := range snap.Execution.Buckets {
		r := row(b.ChatID, b.ChatOverflow, b.Profile, b.ProfileOverflow, b.DecisionModel, b.DecisionModelOverflow)
		r.exec = addExecution(r.exec, b.Counters)
	}

	out := make([]cmpRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].rank != out[j].rank {
			return out[i].rank < out[j].rank
		}

		return out[i].sortName < out[j].sortName
	})

	return out
}

// profileRank orders known profiles by the settings enum, ahead of unknown
// ones.
func profileRank(profile string) int {
	for i, p := range adminconfig.InteractionProfiles() {
		if string(p) == profile {
			return -100 + i
		}
	}

	return 0
}

// privateOrdinals numbers the private chats of a snapshot (positive IDs) in
// ID order, so rows can be told apart without printing the IDs.
func privateOrdinals(snap statistics.InteractionSnapshot) map[int64]int {
	ids := map[int64]struct{}{}

	collect := func(id *int64) {
		if id != nil && *id > 0 {
			ids[*id] = struct{}{}
		}
	}

	for _, b := range snap.Decision.Buckets {
		collect(b.ChatID)
	}

	for _, b := range snap.Execution.Buckets {
		collect(b.ChatID)
	}

	sorted := make([]int64, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}

	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	out := make(map[int64]int, len(sorted))
	for i, id := range sorted {
		out[id] = i + 1
	}

	return out
}

func addOutcomes(a, b statistics.InteractionOutcomeTotals) statistics.InteractionOutcomeTotals {
	a.NoopProfileDisabled += b.NoopProfileDisabled
	a.Unconfigured += b.Unconfigured
	a.PreparationFailed += b.PreparationFailed
	a.BackendTimeout += b.BackendTimeout
	a.BackendCancelled += b.BackendCancelled
	a.BackendAuth += b.BackendAuth
	a.BackendFailed += b.BackendFailed
	a.InvalidResponse += b.InvalidResponse
	a.EvidenceInvalid += b.EvidenceInvalid
	a.SelectedIgnoreVeto += b.SelectedIgnoreVeto
	a.SelectedIgnoreBelow += b.SelectedIgnoreBelow
	a.SelectedReact += b.SelectedReact
	a.SelectedReply += b.SelectedReply

	return a
}

func addExecution(a, b statistics.ExecutionCounters) statistics.ExecutionCounters {
	a.DispatchedReact += b.DispatchedReact
	a.DispatchedReply += b.DispatchedReply
	a.ReactionsConfirmed += b.ReactionsConfirmed
	a.TextsConfirmed += b.TextsConfirmed
	a.OtherSideEffects += b.OtherSideEffects
	a.TurnsWithEffect += b.TurnsWithEffect
	a.TurnsWithoutEffect += b.TurnsWithoutEffect
	a.TurnsFailed += b.TurnsFailed
	a.TurnsInterrupted += b.TurnsInterrupted
	a.Failures.Timeout += b.Failures.Timeout
	a.Failures.Cancelled += b.Failures.Cancelled
	a.Failures.Generation += b.Failures.Generation
	a.Failures.Delivery += b.Failures.Delivery
	a.Failures.AbandonedTarget += b.Failures.AbandonedTarget

	return a
}
