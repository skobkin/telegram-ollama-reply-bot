package adminui

import (
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
)

// The option functions and WithDeployment write into one Deployment, so the
// order a deployment is assembled in does not lose facts.
func TestControllerOptionsFillTheDeployment(t *testing.T) {
	t.Parallel()

	var opts ControllerOptions
	for _, apply := range []ControllerOption{
		WithDeployment(adminconfig.Deployment{HideWebSearch: true}),
		WithUnavailableOption("image_recognizer", "minimax_vlm", "no key"),
		WithImageRecognitionEndpoint("dedicated endpoint"),
		WithHiddenImageGeneration(),
	} {
		apply(&opts)
	}

	d := opts.Deployment
	if !d.HideWebSearch || !d.HideImageGeneration || d.ImageRecognitionEndpoint != "dedicated endpoint" {
		t.Fatalf("deployment = %+v", d)
	}
	if reason, ok := d.UnavailableReason("image_recognizer", "minimax_vlm"); !ok || reason != "no key" {
		t.Fatalf("unavailable reason = %q, %v", reason, ok)
	}
}

// WithDeployment copies the Unavailable map: options applied later must not
// write into the map the caller (and the web UI) keeps.
func TestWithDeploymentDoesNotShareTheUnavailableMap(t *testing.T) {
	t.Parallel()

	shared := adminconfig.Deployment{Unavailable: map[string]map[string]string{"search_providers": {"tavily": "no key"}}}
	var opts ControllerOptions
	WithDeployment(shared)(&opts)
	WithUnavailableOption("search_providers", "kagi", "no key")(&opts)
	WithUnavailableOption("image_recognizer", "minimax_vlm", "no key")(&opts)

	if len(shared.Unavailable) != 1 || len(shared.Unavailable["search_providers"]) != 1 {
		t.Fatalf("the caller's map was changed: %v", shared.Unavailable)
	}
	if _, ok := opts.Deployment.UnavailableReason("search_providers", "tavily"); !ok {
		t.Fatal("the copied option is missing")
	}
}
