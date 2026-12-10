// Package imagegen generates images behind a focused, Telegram-free contract.
//
// A Backend turns a text prompt into one image. Service wraps a Backend with
// the bounds every backend needs — prompt/model validation, a global
// concurrency cap, a per-request timeout, a decoded-size limit and MIME
// sniffing — so a new backend only implements the wire format. Nothing in
// this package imports Telegram code or stores image data; callers own the
// bytes, and generated images are never cached.
//
// Adding a backend: implement Backend in its own file, add a config
// subsection and a case in NewFromConfig, and register its credentials in the
// app's secret scrubber.
package imagegen

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"telegram-ollama-reply-bot/internal/logging"
	"telegram-ollama-reply-bot/internal/provider"
	"telegram-ollama-reply-bot/internal/vision"
)

// Generation errors. Errors returned by this package wrap these sentinels or
// are *provider.Error values; messages carry only kinds, sizes and numeric
// statuses — never prompts, provider text, image bytes or URLs.
var (
	// ErrBusy reports a request refused locally because MaxConcurrent
	// generations are already running. No backend call was made.
	ErrBusy = errors.New("image generation concurrency limit reached")
	// ErrPromptEmpty reports a blank generation prompt.
	ErrPromptEmpty = errors.New("image generation prompt is empty")
	// ErrModelEmpty reports that no generation model is configured.
	ErrModelEmpty = errors.New("image generation model is empty")
	// ErrInvalidAspect reports an aspect outside the supported set.
	ErrInvalidAspect = errors.New("image generation aspect is not supported")
	// ErrMalformedResponse reports a backend answer that is not a usable
	// image: undecodable, empty, an unsupported format, or a per-image error.
	ErrMalformedResponse = errors.New("image generator returned a malformed response")
	// ErrImageTooLarge reports a generated image above the configured bound.
	ErrImageTooLarge = errors.New("generated image exceeds size bound")
)

// Aspect is the coarse shape of the requested image. Each backend maps it to
// whatever size or ratio parameters its API takes.
type Aspect string

const (
	AspectSquare    Aspect = "square"
	AspectLandscape Aspect = "landscape"
	AspectPortrait  Aspect = "portrait"
)

// Aspects lists every supported aspect, in presentation order.
var Aspects = []Aspect{AspectSquare, AspectLandscape, AspectPortrait}

// Valid reports whether a is a supported aspect.
func (a Aspect) Valid() bool {
	for _, known := range Aspects {
		if a == known {
			return true
		}
	}

	return false
}

// Request is one generation request.
type Request struct {
	Model  string
	Prompt string
	// Aspect defaults to AspectSquare when empty.
	Aspect Aspect
	// MaxConcurrent caps simultaneous generations, this one included. It
	// comes from the caller's settings snapshot, so a change applies to the
	// next request. Zero or less means 1.
	MaxConcurrent int
}

// Image is one generated image. MIME is detected from the bytes by Service;
// backend-reported types are never trusted.
type Image struct {
	Data []byte
	MIME string // image/jpeg, image/png, or image/webp
	// RevisedPrompt is the prompt the backend actually used, when it reports
	// one. It is advisory text from the provider; callers must bound it.
	RevisedPrompt string
}

// Backend generates one image per call. Implementations must not retry:
// generation is billed and not idempotent. They return *provider.Error
// values for provider-side failures and must never put provider message
// text, prompts or credentials in an error.
type Backend interface {
	// Name identifies the backend in logs and errors.
	Name() string
	// Generate renders req. The returned Image's MIME may be empty.
	Generate(ctx context.Context, req Request) (Image, error)
}

// MaxTimeout is the hard ceiling of one generation: the generation timeout
// runtime setting stays within it.
const MaxTimeout = 5 * time.Minute

// Options bounds a Service.
type Options struct {
	// Timeout is the hard ceiling of one Backend.Generate call. Zero
	// disables it (the caller's context still applies). The admin-tuned
	// generation timeout reaches the service through the caller's context.
	Timeout time.Duration
	// MaxImageBytes caps the decoded image size. Zero disables the check.
	MaxImageBytes int64
}

// Service validates requests and dispatches them to a Backend.
type Service struct {
	backend Backend
	opts    Options
	logger  *slog.Logger

	mu       sync.Mutex
	inFlight int
}

// NewService builds a Service around backend.
func NewService(backend Backend, opts Options, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}

	return &Service{backend: backend, opts: opts, logger: logger}
}

// Name returns the active backend's name.
func (s *Service) Name() string { return s.backend.Name() }

// acquire takes a generation slot when fewer than limit generations run.
// The limit comes with each request, so a lowered limit refuses new work
// at once while running generations finish.
func (s *Service) acquire(limit int) bool {
	limit = max(limit, 1)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.inFlight >= limit {
		return false
	}
	s.inFlight++

	return true
}

func (s *Service) release() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.inFlight--
}

// Generate renders one image. It never waits for a free slot: when the
// concurrency cap is reached it fails immediately with a rate-limited
// provider error, so queueing can never eat into the caller's turn budget.
func (s *Service) Generate(ctx context.Context, req Request) (Image, error) {
	logger := logging.FromContext(ctx, s.logger)

	if strings.TrimSpace(req.Prompt) == "" {
		return Image{}, ErrPromptEmpty
	}
	if strings.TrimSpace(req.Model) == "" {
		return Image{}, ErrModelEmpty
	}
	if req.Aspect == "" {
		req.Aspect = AspectSquare
	}
	if !req.Aspect.Valid() {
		return Image{}, ErrInvalidAspect
	}

	if !s.acquire(req.MaxConcurrent) {
		logger.Warn("image generation concurrency cap reached", "backend", s.backend.Name(), "max_concurrent", max(req.MaxConcurrent, 1))

		return Image{}, errors.Join(ErrBusy, provider.NewError(s.backend.Name(), provider.ErrorKindRateLimited))
	}
	defer s.release()

	if s.opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.opts.Timeout)
		defer cancel()
	}

	image, err := s.backend.Generate(ctx, req)
	if err != nil {
		return Image{}, err
	}

	if len(image.Data) == 0 {
		return Image{}, fmt.Errorf("%w: empty image", ErrMalformedResponse)
	}
	if s.opts.MaxImageBytes > 0 && int64(len(image.Data)) > s.opts.MaxImageBytes {
		logger.Warn("generated image exceeds size bound", "backend", s.backend.Name(), "image_bytes", len(image.Data), "max_image_bytes", s.opts.MaxImageBytes)

		return Image{}, fmt.Errorf("%w: %d bytes exceeds bound %d", ErrImageTooLarge, len(image.Data), s.opts.MaxImageBytes)
	}

	mime, err := vision.DetectMIME(image.Data)
	if err != nil {
		return Image{}, fmt.Errorf("%w: unsupported image format", ErrMalformedResponse)
	}
	image.MIME = mime

	logger.Debug(
		"image generated",
		"backend", s.backend.Name(),
		"aspect", req.Aspect,
		"mime", mime,
		"image_bytes", len(image.Data),
		"prompt_length", len(req.Prompt),
	)

	return image, nil
}
