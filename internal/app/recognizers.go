package app

import (
	"context"
	"log/slog"

	"telegram-ollama-reply-bot/internal/adminconfig"
	core "telegram-ollama-reply-bot/internal/adminui"
	"telegram-ollama-reply-bot/internal/vision"
)

// Reasons an image recognizer cannot serve requests, shown in the admin UI
// and in the boot warning. They name no credential value.
const (
	minimaxNoKeyReason       = "no API key, set LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY"
	minimaxRejectedKeyReason = "its API key was rejected at start, check LLM__IMAGE_RECOGNITION__MINIMAX_VLM__API_KEY"
)

// recognizerSet is this deployment's image recognizers: the ones that can
// serve requests, and why each other one cannot. Each operation uses the
// recognizer its settings select (image_recognizer); when that one is
// unavailable, recognition is off for the operation — there is no fallback
// to another recognizer, so images only reach the service the admin picked.
type recognizerSet struct {
	available   []vision.Recognizer
	unavailable map[string]string
}

// newRecognizerSet builds the set from the OpenAI-compatible recognizer
// (always available) and MiniMax, nil when its API key is not set. A MiniMax
// key the boot probe rejects marks it unavailable with a warning instead of
// aborting the boot; a probe that merely fails keeps it available.
func newRecognizerSet(ctx context.Context, compat, minimax vision.Recognizer, logger *slog.Logger) recognizerSet {
	set := recognizerSet{available: []vision.Recognizer{compat}, unavailable: map[string]string{}}

	switch {
	case minimax == nil:
		set.unavailable[adminconfig.RecognizerMiniMaxVLM] = minimaxNoKeyReason
	case verifyRecognizerAuth(ctx, minimax, logger) != nil:
		logger.Warn("image recognizer rejected its API key, it stays off until the key is fixed", "recognizer", minimax.Name())
		set.unavailable[adminconfig.RecognizerMiniMaxVLM] = minimaxRejectedKeyReason
	default:
		set.available = append(set.available, minimax)
	}

	return set
}

// has reports whether the named recognizer can serve requests.
func (s recognizerSet) has(name string) bool {
	for _, r := range s.available {
		if r.Name() == name {
			return true
		}
	}

	return false
}

// controllerOptions shows each unavailable recognizer in the admin UI with
// its reason; such a recognizer cannot be selected.
func (s recognizerSet) controllerOptions() []core.ControllerOption {
	opts := make([]core.ControllerOption, 0, len(s.unavailable))
	for name, reason := range s.unavailable {
		opts = append(opts, core.WithUnavailableOption("image_recognizer", name, reason))
	}

	return opts
}

// warnIfUnavailable warns at boot when the stored recognizer cannot serve
// requests: image recognition stays off until the admin selects another
// recognizer or the deployment fixes the reason.
func (s recognizerSet) warnIfUnavailable(runtime adminconfig.RuntimeSettings, logger *slog.Logger) {
	reason, unavailable := s.unavailable[runtime.ImageRecognizer]
	if !unavailable {
		return
	}

	logger.Warn("selected image recognizer is unavailable, image recognition is off",
		"recognizer", runtime.ImageRecognizer, "reason", reason)
}
