package app

import (
	"maps"
	"testing"

	"telegram-ollama-reply-bot/internal/config"
)

func TestEnvModelDefaultsFollowTheFeatureRoutes(t *testing.T) {
	got := envModelDefaults(config.LLMConfig{Features: config.FeatureConfig{
		Chat:             config.FeatureRouteConfig{Model: "chat-m"},
		Summarize:        config.FeatureRouteConfig{Model: "sum-m"},
		ImageRecognition: config.FeatureRouteConfig{Model: "vision-m"},
	}})

	want := map[string]string{
		"chat_model":              "chat-m",
		"summarize_model":         "sum-m",
		"image_recognition_model": "vision-m",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
