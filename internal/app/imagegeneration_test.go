package app

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/imagegen"
	"telegram-ollama-reply-bot/internal/tooluse"
)

func newImageTestRuntime() *tooluse.Runtime {
	return tooluse.New(nil, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), tooluse.Config{})
}

func enabledImageGenerationConfig() *config.Config {
	cfg := &config.Config{}
	cfg.ImageGeneration = config.ImageGenerationConfig{
		Backend:       config.ImageGenerationBackendOpenAICompat,
		OpenAICompat:  config.ImageGenerationOpenAICompatConfig{BaseURL: "https://images.example/v1", APIToken: "TOKENFIXTURE"},
		Timeout:       60 * time.Second,
		MaxImageBytes: 10_000_000,
		MaxConcurrent: 2,
		ChatCooldown:  time.Minute,
	}

	return cfg
}

// A disabled feature yields a nil *imagegen.Service. Passing that nil pointer
// on as the tool's interface would register a tool whose every call crashes,
// so the helper must keep the tool unregistered.
func TestAttachImageGenerationKeepsToolAbsentForANilService(t *testing.T) {
	t.Parallel()

	disabledSvc, err := imagegen.NewFromConfig(config.ImageGenerationConfig{}, http.DefaultClient, nil)
	if err != nil || disabledSvc != nil {
		t.Fatalf("a disabled config must yield no service, got (%v, %v)", disabledSvc, err)
	}

	runtime := newImageTestRuntime()
	attachImageGeneration(runtime, disabledSvc, time.Minute)
	if runtime.HasTool("generate_image") {
		t.Fatal("generate_image must stay unregistered without a generation service")
	}
}

func TestAttachImageGenerationRegistersToolForARealService(t *testing.T) {
	t.Parallel()

	cfg := enabledImageGenerationConfig()
	svc, err := imagegen.NewFromConfig(cfg.ImageGeneration, http.DefaultClient, nil)
	if err != nil || svc == nil {
		t.Fatalf("an enabled config must yield a service, got (%v, %v)", svc, err)
	}

	runtime := newImageTestRuntime()
	attachImageGeneration(runtime, svc, cfg.ImageGeneration.ChatCooldown)
	if !runtime.HasTool("generate_image") {
		t.Fatal("generate_image must be registered once a service exists")
	}
}

func TestLogImageGenerationConfigDisabled(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logImageGenerationConfig(slog.New(slog.NewTextHandler(&logs, nil)), &config.Config{})

	if !strings.Contains(logs.String(), "image generation disabled") || strings.Contains(logs.String(), "WARN") {
		t.Fatalf("unexpected log output: %s", logs.String())
	}
}

func TestLogImageGenerationConfigNeverLogsEndpointOrToken(t *testing.T) {
	t.Parallel()

	cfg := enabledImageGenerationConfig()
	cfg.ImageGeneration.OpenAICompat.BaseURL = "https://ops:URLPASSFIXTURE@images.example/v1"

	var logs bytes.Buffer
	logImageGenerationConfig(slog.New(slog.NewTextHandler(&logs, nil)), cfg)

	out := logs.String()
	if !strings.Contains(out, "image generation configured") || !strings.Contains(out, "openai_compat") {
		t.Fatalf("expected the configured backend to be logged: %s", out)
	}
	for _, secret := range []string{"TOKENFIXTURE", "URLPASSFIXTURE", "images.example"} {
		if strings.Contains(out, secret) {
			t.Fatalf("startup log leaked %q: %s", secret, out)
		}
	}
	if strings.Contains(out, "WARN") {
		t.Fatalf("the deadline check moved to the admin menu, no boot warning expected: %s", out)
	}
}
