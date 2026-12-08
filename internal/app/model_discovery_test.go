package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"telegram-ollama-reply-bot/internal/support/modelcaps"
)

type stubLister struct {
	payload string
	err     error
}

func (l stubLister) ListModels(context.Context) ([]modelcaps.Model, error) {
	if l.err != nil {
		return nil, l.err
	}

	var models []modelcaps.Model

	return models, json.Unmarshal([]byte(l.payload), &models)
}

func TestPurposeDiscoveryFiltersByPurpose(t *testing.T) {
	t.Parallel()

	lister := stubLister{payload: `[
		{"id":"text","architecture":{"input_modalities":["text"],"output_modalities":["text"]}},
		{"id":"vlm","architecture":{"input_modalities":["text","image"],"output_modalities":["text"]}},
		{"id":"d1","architecture":{"output_modalities":["decisions"]}},
		{"id":"flux","architecture":{"input_modalities":["text"],"output_modalities":["image"]}},
		{"id":"unknown"}
	]`}

	for purpose, want := range map[modelcaps.Purpose][]string{
		modelcaps.Chat:            {"text", "vlm", "unknown"},
		modelcaps.Vision:          {"vlm", "unknown"},
		modelcaps.Decisions:       {"d1", "unknown"},
		modelcaps.ImageGeneration: {"flux", "unknown"},
	} {
		got, err := purposeDiscovery{lister: lister, purpose: purpose}.ListModels(context.Background())
		if err != nil {
			t.Fatalf("purpose %d: %v", purpose, err)
		}

		if !slices.Equal(got, want) {
			t.Errorf("purpose %d: got %v, want %v", purpose, got, want)
		}
	}
}

func TestPurposeDiscoveryPassesErrorsThrough(t *testing.T) {
	t.Parallel()

	failure := errors.New("down")

	_, err := purposeDiscovery{lister: stubLister{err: failure}}.ListModels(context.Background())
	if !errors.Is(err, failure) {
		t.Fatalf("got %v", err)
	}
}
