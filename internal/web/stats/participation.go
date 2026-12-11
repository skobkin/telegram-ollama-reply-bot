package stats

import (
	"telegram-ollama-reply-bot/internal/statistics"
)

// Series classes of the rate figures (app.css maps them to colours).
const (
	classNeutral = "c1"
	classIgnore  = "c2"
	classReact   = "c3"
	classReply   = "c4"
	classEffect  = "c5"
	classFailure = "c6"
)

// satSub is a - b, never below zero: derived counts of a live dataset must
// not wrap around when operations are in flight.
func satSub(a uint64, b ...uint64) uint64 {
	for _, v := range b {
		if v >= a {
			return 0
		}

		a -= v
	}

	return a
}

// Participation answers "how often does the bot join in, and does it follow
// through?": the path a message takes from eligibility through the decision
// to an executed turn, one stage per row, each rate over its own
// denominator. The page's data is the snapshot of the selection q.
func Participation(snap statistics.InteractionSnapshot, q Query) Page {
	p := Page{
		Key:     "participation",
		Title:   "Participation",
		Heading: "How often does the bot join in, and does it follow through?",
		Notices: SnapshotNotices(snap),
	}

	if snap.Submission == nil {
		p.Notices = append(p.Notices, "Eligible messages and pre-engine skips are counted per chat, so they are not available under a profile or decision-model filter. Rates that need them show —.")
	}

	if !HasData(snap) {
		p.Empty = emptyMessage(q)

		return p
	}

	dec, ex := snap.Decision.Totals, snap.Execution.Totals
	o := dec.Outcomes
	ignore := o.SelectedIgnoreVeto + o.SelectedIgnoreBelow
	selected := o.SelectedReact + o.SelectedReply
	dispatched := ex.DispatchedReact + ex.DispatchedReply

	var eligible uint64
	if snap.Submission != nil {
		eligible = snap.Submission.Accepted()
	}

	p.Figures = append(p.Figures,
		RateFigure("funnel", "From an eligible message to an executed turn",
			"Each rate is a share of the stage named under Of. A turn can apply a reaction and send text at once, so the effect rows can add up to more than the executed turns.",
			[]RateRow{
				{Label: "Eligible messages", Count: eligible, Class: classNeutral, Unavailable: snap.Submission == nil},
				{Label: "Evaluated by the model", Count: dec.EvaluatedAttempts, Of: "eligible messages", Den: eligible, Class: classNeutral},
				{Label: "Selected Ignore", Count: ignore, Of: "evaluated", Den: dec.EvaluatedAttempts, Class: classIgnore},
				{Label: "Selected React", Count: o.SelectedReact, Of: "evaluated", Den: dec.EvaluatedAttempts, Class: classReact},
				{Label: "Selected Reply", Count: o.SelectedReply, Of: "evaluated", Den: dec.EvaluatedAttempts, Class: classReply},
				{Label: "Executed turns", Count: dispatched, Of: "selected React and Reply", Den: selected, Class: classNeutral},
				{Label: "Reactions applied", Count: ex.ReactionsConfirmed, Of: "executed turns", Den: dispatched, Class: classEffect},
				{Label: "Text replies sent", Count: ex.TextsConfirmed, Of: "executed turns", Den: dispatched, Class: classEffect},
				{Label: "Turns with any effect", Count: ex.TurnsWithEffect, Of: "executed turns", Den: dispatched, Class: classEffect},
				{Label: "Turns without effect", Count: ex.TurnsWithoutEffect, Of: "executed turns", Den: dispatched, Class: classIgnore},
				{Label: "Turns failed", Count: ex.TurnsFailed, Of: "executed turns", Den: dispatched, Class: classFailure},
				{Label: "Turns interrupted by restart", Count: ex.TurnsInterrupted, Of: "executed turns", Den: dispatched, Class: classFailure},
			}),
		RateFigure("outcomes", "How did the decision phases end?",
			"Every decision phase ends in exactly one outcome; the shares add up to 100%. Backend and validation failures are outcomes of their own, never counted as Ignore.",
			outcomeRows(o)),
		RateFigure("failures", "Why did executed turns fail?",
			"A turn that applied a reaction and then failed counts in both the effect rows above and here.",
			[]RateRow{
				{Label: "Timeout", Count: ex.Failures.Timeout, Of: "failed turns", Den: ex.TurnsFailed, Class: classFailure},
				{Label: "Cancelled", Count: ex.Failures.Cancelled, Of: "failed turns", Den: ex.TurnsFailed, Class: classFailure},
				{Label: "Generation failed", Count: ex.Failures.Generation, Of: "failed turns", Den: ex.TurnsFailed, Class: classFailure},
				{Label: "Delivery failed", Count: ex.Failures.Delivery, Of: "failed turns", Den: ex.TurnsFailed, Class: classFailure},
				{Label: "Abandoned target", Count: ex.Failures.AbandonedTarget, Of: "failed turns", Den: ex.TurnsFailed, Class: classFailure},
			}),
	)

	if snap.Submission != nil {
		p.Figures = append(p.Figures, ledgerFigure(snap))
	}

	if snap.Preflight != nil {
		p.Figures = append(p.Figures, preflightFigure(snap.Preflight.Totals))
	}

	return p
}

func outcomeRows(o statistics.InteractionOutcomeTotals) []RateRow {
	total := o.Sum()
	row := func(label string, n uint64, class string) RateRow {
		return RateRow{Label: label, Count: n, Of: "decision phases", Den: total, Class: class}
	}

	return []RateRow{
		row("Ignore: below the thresholds", o.SelectedIgnoreBelow, classIgnore),
		row("Ignore: intrusion veto", o.SelectedIgnoreVeto, classIgnore),
		row("React", o.SelectedReact, classReact),
		row("Reply", o.SelectedReply, classReply),
		row("Profile disabled (no-op)", o.NoopProfileDisabled, classNeutral),
		row("Decision model not configured", o.Unconfigured, classNeutral),
		row("Preparation failed", o.PreparationFailed, classFailure),
		row("Backend timeout", o.BackendTimeout, classFailure),
		row("Backend cancelled", o.BackendCancelled, classFailure),
		row("Backend authentication failed", o.BackendAuth, classFailure),
		row("Backend failed", o.BackendFailed, classFailure),
		row("Invalid response", o.InvalidResponse, classFailure),
		row("Invalid evidence", o.EvidenceInvalid, classFailure),
	}
}

// ledgerFigure is the submission ledger: where the messages submitted for a
// decision went. In-progress is derived and never negative.
func ledgerFigure(snap statistics.InteractionSnapshot) Figure {
	s := *snap.Submission
	accepted := s.Accepted()

	var skipped uint64
	if snap.Preflight != nil {
		skipped = snap.Preflight.Totals.Sum()
	}

	decided := snap.Decision.Totals.Outcomes.Sum()
	inProgress := satSub(accepted, s.AcceptedThenCancelled, skipped, decided, s.InterruptedByRestart)

	return RateFigure("ledger", "Where did the submitted messages go?",
		"Submitted messages are accepted for a decision unless the runner refused them. Still in progress is derived: accepted minus every ended or skipped operation.",
		[]RateRow{
			{Label: "Submitted", Count: s.Submitted, Class: classNeutral},
			{Label: "Rejected at submission", Count: s.SubmitRejected, Of: "submitted", Den: s.Submitted, Class: classFailure},
			{Label: "Accepted (eligible)", Count: accepted, Of: "submitted", Den: s.Submitted, Class: classNeutral},
			{Label: "Cancelled before running", Count: s.AcceptedThenCancelled, Of: "accepted", Den: accepted, Class: classIgnore},
			{Label: "Skipped before the engine", Count: skipped, Of: "accepted", Den: accepted, Class: classIgnore},
			{Label: "Decision phases ended", Count: decided, Of: "accepted", Den: accepted, Class: classEffect},
			{Label: "Interrupted by restart", Count: s.InterruptedByRestart, Of: "accepted", Den: accepted, Class: classFailure},
			{Label: "Still in progress", Count: inProgress, Of: "accepted", Den: accepted, Class: classNeutral},
		})
}

func preflightFigure(t statistics.PreflightTotals) Figure {
	total := t.Sum()
	row := func(label string, n uint64) RateRow {
		return RateRow{Label: label, Count: n, Of: "pre-engine skips", Den: total, Class: classIgnore}
	}

	return RateFigure("preflight", "Why were messages skipped before the decision?",
		"These checks run before the model is asked.",
		[]RateRow{
			row("Access denied", t.AccessDenied),
			row("Settings could not be resolved", t.ConfigResolutionFailed),
			row("Eligibility lost", t.EligibilityLost),
			row("Persona capture failed", t.PersonaCaptureFailed),
			row("Engine wiring failed", t.EngineWiringFailed),
		})
}
