// Package vision provides image recognition behind a focused, Telegram-free
// contract.
//
// A Recognizer describes an Image under a caller-supplied prompt. The prompt
// parameter is deliberate: today the bot renders the operator-managed
// image-recognition template, and a future tool can pass a model-authored
// prompt straight through without coupling recognition to Telegram or adding
// new caches. Nothing in this package imports Telegram code or stores image
// data; callers keep full ownership of the bytes.
package vision

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/logging"
)

// Recognition errors. Errors returned by this package wrap these sentinels;
// messages carry only sizes, MIME types, and numeric statuses — never image
// bytes, prompts, provider text, or URLs.
var (
	// ErrUnsupportedImageType reports image data whose detected format is not
	// supported. Detection inspects the leading byte signature only; it is
	// not a full image integrity check.
	ErrUnsupportedImageType = errors.New("unsupported image type")
	// ErrImageTooLarge reports image data above the configured client-side bound.
	ErrImageTooLarge = errors.New("image exceeds size bound")
	// ErrPromptEmpty reports an empty recognition prompt.
	ErrPromptEmpty = errors.New("image recognition prompt is empty")
)

// Image is downloaded image data with its MIME type detected from the actual
// bytes (never from Telegram metadata, filenames, or content-type headers).
type Image struct {
	Data []byte
	MIME string // image/jpeg, image/png, or image/webp
}

// Recognition is one successful image description.
type Recognition struct {
	// Text is the recognizer's description of the image.
	Text string
	// Usage reports token usage when the back-end provides it; nil otherwise
	// (the MiniMax VLM response carries no usage fields, so that route
	// contributes nothing to usage accounting rather than guessing numbers).
	Usage *llm.TokenUsage
}

// Recognizer describes an image under a caller-supplied prompt.
type Recognizer interface {
	// Name identifies the recognizer in logs and startup diagnostics.
	Name() string
	// Supports reports whether the recognizer can handle the MIME type.
	Supports(mime string) bool
	// RequiresModel reports whether the recognizer routes through an LLM
	// feature model. Startup model checks consult this: a model-free
	// recognizer must not force an unused image LLM model to exist.
	RequiresModel() bool
	// Recognize describes the image under the prompt.
	Recognize(ctx context.Context, image Image, prompt string) (Recognition, error)
}

// Service renders the operator-managed image-recognition prompt and dispatches
// to a Recognizer. It holds every recognizer available in this deployment;
// each call names the one its settings snapshot selected (image_recognizer).
type Service struct {
	recognizers   map[string]Recognizer
	prompts       llm.PromptRenderer
	maxImageBytes int64
	logger        *slog.Logger
}

// NewService builds a vision service over the available recognizers, keyed
// by Name. maxImageBytes is the client-side bound on accepted image data —
// this bot's own conservative choice, not a provider-documented limit. A
// non-positive bound disables the check (production wiring always passes
// the configured value).
func NewService(recognizers []Recognizer, prompts llm.PromptRenderer, maxImageBytes int64, logger *slog.Logger) *Service {
	byName := make(map[string]Recognizer, len(recognizers))
	for _, r := range recognizers {
		byName[r.Name()] = r
	}

	return &Service{
		recognizers:   byName,
		prompts:       prompts,
		maxImageBytes: maxImageBytes,
		logger:        logger,
	}
}

// Has reports whether the named recognizer is available.
func (s *Service) Has(name string) bool {
	_, ok := s.recognizers[name]

	return ok
}

// RequiresModel reports whether the named recognizer needs an LLM feature
// model; false when it is not available.
func (s *Service) RequiresModel(name string) bool {
	r, ok := s.recognizers[name]

	return ok && r.RequiresModel()
}

// recognizer returns the named recognizer, or ErrRecognizerUnavailable: a
// selection that is not available never falls back to another recognizer,
// so images only reach the service the admin picked.
func (s *Service) recognizer(name string) (Recognizer, error) {
	r, ok := s.recognizers[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s is not available", ErrRecognizerUnavailable, name)
	}

	return r, nil
}

// Describe validates the image data, renders the image-recognition prompt,
// and returns the named recognizer's description.
func (s *Service) Describe(ctx context.Context, recognizerName string, imageData []byte) (Recognition, error) {
	logger := logging.FromContext(ctx, s.logger)

	recognizer, err := s.recognizer(recognizerName)
	if err != nil {
		return Recognition{}, err
	}

	mime, err := s.validateImage(logger, recognizer, imageData)
	if err != nil {
		return Recognition{}, err
	}

	prompt, err := s.prompts.RenderImageRecognitionSystemPrompt(ctx, llm.PromptScope{})
	if err != nil {
		// Render failures can echo operator-managed template text (template
		// execution errors quote the offending expression and literals), so
		// only the stable kind is logged; the raw error is not retained in
		// logs, the returned chain, or Sentry.
		logger.Error("image recognition template processing failed", "error", llm.ErrTemplateProcessing)

		return Recognition{}, llm.ErrTemplateProcessing
	}

	return s.dispatch(ctx, logger, recognizer, imageData, mime, prompt)
}

// Analyze describes the image under an explicit caller-supplied prompt —
// the model-authored re-recognition path. The same bounds and MIME checks as
// Describe apply, but the operator-managed template is not rendered. A blank
// prompt is rejected without any recognizer call.
func (s *Service) Analyze(ctx context.Context, recognizerName string, imageData []byte, prompt string) (Recognition, error) {
	logger := logging.FromContext(ctx, s.logger)

	if strings.TrimSpace(prompt) == "" {
		return Recognition{}, ErrPromptEmpty
	}

	recognizer, err := s.recognizer(recognizerName)
	if err != nil {
		return Recognition{}, err
	}

	mime, err := s.validateImage(logger, recognizer, imageData)
	if err != nil {
		return Recognition{}, err
	}

	return s.dispatch(ctx, logger, recognizer, imageData, mime, prompt)
}

// validateImage enforces the client-side size bound and detects and checks
// the image's MIME type against the recognizer's capabilities.
func (s *Service) validateImage(logger *slog.Logger, recognizer Recognizer, imageData []byte) (string, error) {
	if s.maxImageBytes > 0 && int64(len(imageData)) > s.maxImageBytes {
		logger.Warn(
			"image exceeds size bound",
			"recognizer", recognizer.Name(),
			"image_bytes", len(imageData),
			"max_image_bytes", s.maxImageBytes,
		)

		return "", fmt.Errorf("%w: %d bytes exceeds bound %d", ErrImageTooLarge, len(imageData), s.maxImageBytes)
	}

	mime, err := DetectMIME(imageData)
	if err != nil {
		return "", err
	}

	if !recognizer.Supports(mime) {
		return "", fmt.Errorf("%w: %s is not supported by recognizer %s", ErrUnsupportedImageType, mime, recognizer.Name())
	}

	return mime, nil
}

// dispatch hands the validated image and prompt to the recognizer and emits
// the redacted debug log.
func (s *Service) dispatch(ctx context.Context, logger *slog.Logger, recognizer Recognizer, imageData []byte, mime, prompt string) (Recognition, error) {
	recognition, err := recognizer.Recognize(ctx, Image{Data: imageData, MIME: mime}, prompt)
	if err != nil {
		return Recognition{}, err
	}

	logger.Debug(
		"image recognized",
		"recognizer", recognizer.Name(),
		"mime", mime,
		"image_bytes", len(imageData),
		"description_length", len(recognition.Text),
	)

	return recognition, nil
}
