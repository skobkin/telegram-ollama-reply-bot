package app

import (
	"context"

	"telegram-ollama-reply-bot/internal/support/modelcaps"
)

// modelLister is a backend that lists its models with their capability
// metadata: *llm.Service and *systemone.Client.
type modelLister interface {
	ListModels(ctx context.Context) ([]modelcaps.Model, error)
}

// purposeDiscovery feeds one admin picker: a backend's list, narrowed to the
// models that may serve the picked purpose. Models the backend says nothing
// about stay in.
type purposeDiscovery struct {
	lister  modelLister
	purpose modelcaps.Purpose
}

// ListModels implements the admin UI discovery provider.
func (d purposeDiscovery) ListModels(ctx context.Context) ([]string, error) {
	models, err := d.lister.ListModels(ctx)
	if err != nil {
		return nil, err
	}

	return modelcaps.Filter(models, d.purpose), nil
}
