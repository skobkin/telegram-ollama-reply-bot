package stats

import (
	"telegram-ollama-reply-bot/internal/statistics"
)

// Latency answers "how long does a decision take?" with the decision-phase
// histogram, the single model request inside it, and the whole proactive
// turn that follows a selected action. Percentiles are approximations from
// the fixed-bin histograms and are marked as such.
func Latency(snap statistics.InteractionSnapshot, q Query) Page {
	p := Page{
		Key:     "latency",
		Title:   "Latency",
		Heading: "How long does a decision take?",
		Notices: SnapshotNotices(snap),
	}

	if !HasData(snap) {
		p.Empty = emptyMessage(q)

		return p
	}

	d := snap.Decision.Totals.Latency
	ex := snap.Execution.Totals

	latencyFigure := func(id, title, note string, h statistics.HistogramSnapshot, pc statistics.LatencyPercentiles) Figure {
		hist := NewLatencyHist(title, h)
		table := PercentileTable(title, pc, hist.Total)

		return Figure{ID: id, Title: title, Note: note, Hists: []Hist{hist}, Table: &table}.Seal()
	}

	p.Figures = append(p.Figures,
		latencyFigure("decision", "Decision latency",
			"The whole decision phase. While image descriptions before deciding are on, it includes the image recognition; it never includes the wait for the chat's slot or the action turn.",
			d.Decision, d.Percentiles.Decision),
		latencyFigure("inference", "Model request latency",
			"One request to the decision model. A request that failed is included.",
			d.Inference, d.Percentiles.Inference),
		latencyFigure("execution", "Executed turn duration",
			"A proactive turn after a React or Reply was selected, from dispatch to completion.",
			ex.Duration, ex.Percentiles),
	)

	return p
}
