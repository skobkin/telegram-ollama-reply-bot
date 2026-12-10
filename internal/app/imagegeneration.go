package app

import (
	"log/slog"

	"telegram-ollama-reply-bot/internal/config"
	"telegram-ollama-reply-bot/internal/imagegen"
	"telegram-ollama-reply-bot/internal/tooluse"
)

// attachImageGeneration registers generate_image on the runtime only when a
// generation service exists. The nil check happens on the concrete pointer on
// purpose: passing a nil *imagegen.Service as the ImageGenerator interface
// would produce a non-nil interface value, and the runtime would register a
// tool whose every call dereferences nil.
func attachImageGeneration(tools *tooluse.Runtime, svc *imagegen.Service) {
	if svc == nil {
		return
	}

	tools.AttachImageGenerator(svc)
}

// logImageGenerationConfig reports whether image generation is configured.
// Only non-sensitive settings are logged: the endpoint URL is never
// included. The cooldown, timeout and parallel limit are runtime settings,
// shown with the processing timeout check in the admin menu's Images
// section.
func logImageGenerationConfig(logger *slog.Logger, cfg *config.Config) {
	ig := cfg.ImageGeneration
	if !ig.Enabled() {
		logger.Info("image generation disabled")

		return
	}

	logger.Info(
		"image generation configured",
		"backend", ig.Backend,
		"max_image_bytes", ig.MaxImageBytes,
	)
}
