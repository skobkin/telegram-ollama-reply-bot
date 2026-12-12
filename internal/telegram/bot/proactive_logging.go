package bot

import (
	"context"
	"log/slog"
	"math"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/interactivity"
)

// logProactiveDecision reports one completed decision. Like the rest of the
// proactive diagnostics it carries no chat or message identifier and no
// content: only the verdict, the settings that shaped it, and the scores the
// policy gated on. Evaluated decisions are INFO; decisions that stopped
// before inference are DEBUG, because a Non-interactive profile produces one
// for every message.
func logProactiveDecision(
	ctx context.Context,
	logger *slog.Logger,
	resolved adminconfig.ResolvedChatConfig,
	profile interactivity.Profile,
	decision interactivity.ActionDecision,
	duration time.Duration,
) {
	level := slog.LevelDebug
	attrs := []slog.Attr{
		slog.String("action", decision.Action.String()),
		slog.String("reason", decision.Reason.String()),
		slog.String("profile", string(resolved.InteractionProfile)),
		slog.String("model", resolved.SystemOneModel),
		slog.String("duration", duration.Round(time.Millisecond).String()),
	}

	if scores := decisionScoresOf(profile, decision); scores != nil {
		level = slog.LevelInfo
		rounded := func(key string, value float64) slog.Attr {
			return slog.Float64(key, math.Round(value*1000)/1000)
		}
		attrs = append(attrs,
			rounded("base", scores.Base),
			rounded("relevance", scores.Relevance),
			rounded("intrusion", scores.Intrusion),
			rounded("contribution", scores.Contribution),
			rounded("react_suitable", scores.ReactSuitability),
			rounded("reply_suitable", scores.ReplySuitability),
		)
	}

	logger.LogAttrs(ctx, level, "proactive decision", attrs...)
}
