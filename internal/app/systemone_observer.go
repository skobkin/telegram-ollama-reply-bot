package app

import (
	"context"
	"errors"
	"time"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/statistics"
	"telegram-ollama-reply-bot/internal/systemone"
)

// systemOneEvaluator is the decision boundary shared by the interaction
// engine and the decision tools; *systemone.Client implements it.
type systemOneEvaluator interface {
	Evaluate(ctx context.Context, req systemone.Request) (map[string]systemone.Answer, error)
}

// observedSystemOne records every System One decision request as a router
// request in the LLM request metrics (#194): its duration and outcome class
// under the decision model's name, without tokens (the decision protocol
// reports none) and without any request or answer content. The origin is
// proactive, since the interaction engine is the proactive decision path;
// decision tools run inside a turn and carry that turn's origin on the
// context (llm.ContextWithOrigin). Requests the client rejects before
// sending anything are not observed.
type observedSystemOne struct {
	inner    systemOneEvaluator
	observer llm.RequestObserver
}

func (o observedSystemOne) Evaluate(ctx context.Context, req systemone.Request) (map[string]systemone.Answer, error) {
	started := time.Now()
	answers, err := o.inner.Evaluate(ctx, req)
	if errors.Is(err, systemone.ErrNotConfigured) || errors.Is(err, systemone.ErrInvalidRequest) {
		return answers, err
	}

	if o.observer != nil {
		o.observer.ObserveLLM(statistics.LLMObservation{
			Kind:     statistics.LLMKindRouter,
			Origin:   statistics.LLMOrigin(llm.OriginFromContext(ctx, llm.OriginProactive)),
			Model:    req.Model,
			Duration: time.Since(started),
			Outcome:  routerOutcome(err),
		})
	}

	return answers, err
}

func routerOutcome(err error) statistics.LLMOutcome {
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
