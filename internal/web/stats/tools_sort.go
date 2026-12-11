package stats

import (
	"sort"
	"strings"

	"telegram-ollama-reply-bot/internal/statistics"
)

// toolColumn is one column of the tools table. key is the whitelisted value
// of ?sort=; value extracts what the column sorts by (ok false: the row has
// no value, which sorts last in both directions); defaultDesc is the natural
// direction.
type toolColumn struct {
	key, label  string
	defaultDesc bool
	// sortable is false for a column the table cannot be sorted by.
	sortable bool
	value    func(r statistics.ToolRowView) (v float64, ok bool)
	name     func(r statistics.ToolRowView) string
}

func rateValue(p *float64) (float64, bool) {
	if p == nil {
		return 0, false
	}

	return *p, true
}

func percentileValue(p *statistics.PercentileValue) (float64, bool) {
	switch {
	case p == nil:
		return 0, false
	case p.ApproxMs != nil:
		return *p.ApproxMs, true
	case p.AtLeastMs != nil:
		return *p.AtLeastMs, true
	default:
		return 0, false
	}
}

func counter(f func(r statistics.ToolRowView) uint64) func(statistics.ToolRowView) (float64, bool) {
	return func(r statistics.ToolRowView) (float64, bool) { return float64(f(r)), true }
}

// toolColumns is the table's columns in display order. Only the columns
// with a sort key can be sorted by; the whitelist is this list.
var toolColumns = []toolColumn{
	{key: "tool", label: "Tool", sortable: true, name: toolSortName},
	{key: "advertised", label: "Advertised turns", defaultDesc: true, sortable: true,
		value: counter(func(r statistics.ToolRowView) uint64 { return r.Counters.AdvertisedTurns })},
	{key: "utilization", label: "Utilization", defaultDesc: true, sortable: true,
		value: func(r statistics.ToolRowView) (float64, bool) { return rateValue(r.Rates.UtilizationRate) }},
	{key: "attempts", label: "Attempts", defaultDesc: true, sortable: true,
		value: counter(func(r statistics.ToolRowView) uint64 { return r.Counters.Attempts })},
	{key: "succeeded", label: "Succeeded", defaultDesc: true, sortable: true,
		value: counter(func(r statistics.ToolRowView) uint64 { return r.Counters.Succeeded })},
	{key: "failed", label: "Failed", defaultDesc: true, sortable: true,
		value: counter(func(r statistics.ToolRowView) uint64 { return r.Counters.Failed })},
	{key: "rejected", label: "Rejected", defaultDesc: true, sortable: true,
		value: counter(func(r statistics.ToolRowView) uint64 { return r.Counters.Rejected })},
	{key: "recovery", label: "Recovery", defaultDesc: true, sortable: true,
		value: func(r statistics.ToolRowView) (float64, bool) { return rateValue(r.Rates.RecoveryRate) }},
	{key: "p50", label: "p50", defaultDesc: true, sortable: true,
		value: func(r statistics.ToolRowView) (float64, bool) { return percentileValue(r.Percentiles.P50) }},
	{key: "p90", label: "p90", defaultDesc: true, sortable: true,
		value: func(r statistics.ToolRowView) (float64, bool) { return percentileValue(r.Percentiles.P90) }},
	{key: "flags", label: "Flags"},
}

func toolColumnByKey(key string) *toolColumn {
	if key == "" {
		return nil
	}

	for i := range toolColumns {
		if toolColumns[i].sortable && toolColumns[i].key == key {
			return &toolColumns[i]
		}
	}

	return nil
}

// toolSortName orders named tools alphabetically and the overflow tag rows
// after them.
func toolSortName(r statistics.ToolRowView) string {
	if r.Tool != nil {
		return strings.ToLower(*r.Tool) + "\x00" + *r.Tool
	}

	return "\xff" + r.Overflow
}

// effectiveDesc is the direction a query sorts in.
func (c toolColumn) effectiveDesc(dir string) bool {
	switch dir {
	case "asc":
		return false
	case "desc":
		return true
	default:
		return c.defaultDesc
	}
}

// sortToolRows returns the rows ordered by the query, leaving the snapshot's
// own order (attempts, then advertised turns, then name) when the query has
// no sort. Ties keep the snapshot's order, and rows without a value (a rate
// over nothing) sort last in both directions.
func sortToolRows(rows []statistics.ToolRowView, q ToolQuery) []statistics.ToolRowView {
	out := append([]statistics.ToolRowView(nil), rows...)

	col := toolColumnByKey(q.Sort)
	if col == nil {
		return out
	}

	desc := col.effectiveDesc(q.Dir)

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]

		if col.name != nil {
			an, bn := col.name(a), col.name(b)

			// Tag rows stay last, whatever the direction.
			aTag, bTag := a.Tool == nil, b.Tool == nil
			if aTag != bTag {
				return bTag
			}

			if desc {
				return an > bn
			}

			return an < bn
		}

		av, aok := col.value(a)
		bv, bok := col.value(b)

		switch {
		case aok != bok:
			return aok
		case !aok:
			return false
		case desc:
			return av > bv
		default:
			return av < bv
		}
	})

	return out
}
