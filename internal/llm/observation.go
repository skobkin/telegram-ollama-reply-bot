package llm

import (
	"context"
	"errors"
	"time"

	"telegram-ollama-reply-bot/internal/statistics"
)

// Origin says what triggered a generation request. It only feeds the request
// metrics (#194): it never changes how a request is sent. The zero value
// means OriginNone.
type Origin string

const (
	// OriginNone: no conversational trigger. Summaries and image recognition
	// are housekeeping steps of a turn or of history maintenance, not
	// conversational requests of their own.
	OriginNone Origin = "none"
	// OriginExplicit: a user addressed the bot.
	OriginExplicit Origin = "explicit"
	// OriginProactive: the bot chose to join in by itself.
	OriginProactive Origin = "proactive"
	// OriginScheduled: a scheduled task ran its stored prompt.
	OriginScheduled Origin = "scheduled"
)

// RequestObserver receives one content-free observation per backend request.
// *statistics.Collector implements it. The result reports whether the
// observation was recorded; the service ignores it.
type RequestObserver interface {
	ObserveLLM(obs statistics.LLMObservation) bool
}

// SetObserver connects the request metrics. A nil observer (the default)
// observes nothing. Call it during wiring, before the service serves
// requests: the field is not synchronized.
func (s *Service) SetObserver(observer RequestObserver) {
	s.observer = observer
}

// observe reports one finished backend request. Only the request's class,
// its model name (deployment configuration), the elapsed time, the outcome
// class and the token counts leave this function: never a message, a
// response or an error text. Requests that do not reach the backend (no
// model selected, an unsupported capability) are not observed: nothing was
// sent.
func (s *Service) observe(req Request, started time.Time, resp Response, err error) {
	if s.observer == nil {
		return
	}
	kind, ok := observationKind(req)
	if !ok {
		return
	}

	origin := req.Origin
	if origin == "" {
		origin = OriginNone
	}

	obs := statistics.LLMObservation{
		Kind:     kind,
		Origin:   statistics.LLMOrigin(origin),
		Model:    req.Model,
		Duration: time.Since(started),
		Outcome:  observationOutcome(err),
	}
	if err == nil {
		obs.PromptTokens = int64(resp.Usage.PromptTokens)
		obs.CompletionTokens = int64(resp.Usage.CompletionTokens)
		obs.HasUsage = resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0
	}

	s.observer.ObserveLLM(obs)
}

// observationKind derives the metrics kind from the request's feature and,
// for chat, its position in the tool loop: the first request of a turn is a
// chat request, every later one a tool turn.
func observationKind(req Request) (statistics.LLMKind, bool) {
	switch req.Feature {
	case FeatureChat:
		if req.Iteration > 0 {
			return statistics.LLMKindToolTurn, true
		}

		return statistics.LLMKindChat, true
	case FeatureSummarize:
		return statistics.LLMKindSummary, true
	case FeatureImageRecognition:
		return statistics.LLMKindImage, true
	default:
		return "", false
	}
}

func observationOutcome(err error) statistics.LLMOutcome {
	switch {
	case err == nil:
		return statistics.LLMOutcomeOK
	case errors.Is(err, context.DeadlineExceeded):
		return statistics.LLMOutcomeTimeout
	case errors.Is(err, context.Canceled):
		return statistics.LLMOutcomeCanceled
	default:
		return statistics.LLMOutcomeFailed
	}
}

type originContextKey struct{}

// ContextWithOrigin carries the origin of the turn a nested model request
// (a System One decision made by a decision tool) belongs to, for requests
// that are not built through Request.
func ContextWithOrigin(ctx context.Context, origin Origin) context.Context {
	return context.WithValue(ctx, originContextKey{}, origin)
}

// OriginFromContext returns the origin set by ContextWithOrigin, or fallback
// when none was set.
func OriginFromContext(ctx context.Context, fallback Origin) Origin {
	if origin, ok := ctx.Value(originContextKey{}).(Origin); ok && origin != "" {
		return origin
	}

	return fallback
}
