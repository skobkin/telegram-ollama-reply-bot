package stats

import (
	"fmt"
	"strconv"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

// Overview answers "what has the bot been doing since it started?" from the
// general counters: requests by kind, token usage, and the counters that
// have no natural denominator. The general dataset has its own observation
// period (and its own reset), separate from the interaction views.
func Overview(g statistics.GeneralSnapshot, now time.Time) Page {
	p := Page{
		Key:     "overview",
		Title:   "Statistics",
		Heading: "What has the bot been doing since it started?",
		Intro: fmt.Sprintf("Counting since %s. The bot has been running for %s. The interaction views (Participation to Compare) have their own observation period.",
			formatTime(g.PeriodStartedAt), uptimeText(now.Sub(g.RunningSince))),
	}

	requests := g.GroupRequests + g.PrivateRequests + g.InlineQueries

	p.Figures = append(p.Figures,
		RateFigure("requests", "Requests by kind",
			"Requests that addressed the bot. Mentions and summarize requests are counted below, not here.",
			[]RateRow{
				{Label: "Group chats", Count: g.GroupRequests, Of: "all requests", Den: requests, Class: classNeutral},
				{Label: "Private chats", Count: g.PrivateRequests, Of: "all requests", Den: requests, Class: classReact},
				{Label: "Inline queries", Count: g.InlineQueries, Of: "all requests", Den: requests, Class: classReply},
			}),
		RateFigure("usage", "Token usage",
			"As reported by the model backend.",
			[]RateRow{
				{Label: "Prompt tokens", Count: g.PromptTokens, Of: "total tokens", Den: g.TotalTokens, Class: classNeutral},
				{Label: "Completion tokens", Count: g.CompletionTokens, Of: "total tokens", Den: g.TotalTokens, Class: classReact},
				{Label: "Total tokens", Count: g.TotalTokens, Class: classEffect},
			}),
	)

	counters := Table{
		Caption: "Other counters",
		Head:    []string{"Item", "Value"},
		Rows: [][]string{
			{"Mentions handled", num(g.Mentions)},
			{"Summarize requests", num(g.SummarizeRequests)},
			{"Chat history resets", num(g.ChatHistoryResets)},
			{"LLM timeouts", num(g.LlmTimeouts)},
			{"Total cost", strconv.FormatFloat(g.TotalCost, 'f', 4, 64)},
		},
		Note: "The cost is in the backend's own unit, as reported with each usage.",
	}

	// Nothing counted at all: the page says so instead of listing zeros.
	untouched := g.Mentions == 0 && g.SummarizeRequests == 0 && g.ChatHistoryResets == 0 && g.LlmTimeouts == 0 && g.TotalCost == 0

	p.Figures = append(p.Figures, Figure{ID: "counters", Title: "Other counters", Table: &counters, Empty: untouched}.Seal())

	return p
}

// uptimeText renders a duration as days, hours and minutes ("1d2h30m",
// "1h30m", "0m"), without fractional seconds.
func uptimeText(d time.Duration) string {
	if d < 0 {
		d = 0
	}

	d = d.Truncate(time.Minute)
	days := int(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	h := int(d / time.Hour)
	m := int((d - time.Duration(h)*time.Hour) / time.Minute)

	switch {
	case days > 0:
		return fmt.Sprintf("%dd%dh%dm", days, h, m)
	case h > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	default:
		return fmt.Sprintf("%dm", m)
	}
}
