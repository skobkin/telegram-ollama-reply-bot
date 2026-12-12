package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/vision"
)

func imageMessage(fileID string) state.Message {
	return state.Message{
		Text:      "photo " + fileID,
		HasImage:  true,
		ImageMeta: &state.ImageMeta{FileID: fileID, FileSize: len(jpegTestBody)},
	}
}

// hydrationImages is the image setting of an operation with recognition on.
var hydrationImages = llmcontext.ImageRecognition{Enabled: true, Recognizer: adminconfig.RecognizerOpenAICompat}

func newHydrationBot(t *testing.T, cache *mapImageCache) (*Bot, *fakeDescriber) {
	t.Helper()

	b, describer, _, _ := newImageTestBot(t, jpegTestBody)
	b.imageRecognition = ImageRecognitionSettings{MaxImageBytes: 1 << 20}
	b.imageCache = cache
	describer.recognition = vision.Recognition{Text: "a chart"}

	return b, describer
}

// A batch of messages reads the cache once, however many images it holds, and
// never falls back to per-image reads.
func TestHydrationUsesOneBatchRead(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{"cached": "from cache"}}
	b, describer := newHydrationBot(t, cache)

	quoting := imageMessage("quoting")
	quoted := imageMessage("quoted")
	quoting.ReplyTo = &quoted
	messages := []state.Message{
		imageMessage("cached"),
		{Text: "no image"},
		quoting,
		imageMessage("fresh"),
	}

	got := b.hydrateMessagesWithImageDescriptions(context.Background(), messages, hydrationImages)

	if cache.getManyCalls != 1 || cache.getCalls != 0 {
		t.Fatalf("cache reads: GetMany=%d Get=%d; want exactly one GetMany and no Get", cache.getManyCalls, cache.getCalls)
	}
	if got[0].Image != "from cache" {
		t.Fatalf("cached image = %q, want the cached description", got[0].Image)
	}
	if got[2].Image != "a chart" || got[2].ReplyTo.Image != "a chart" || got[3].Image != "a chart" {
		t.Fatalf("misses were not described: %q, %q, %q", got[2].Image, got[2].ReplyTo.Image, got[3].Image)
	}
	if describer.calls != 3 {
		t.Fatalf("describe calls = %d, want 3: one per distinct miss", describer.calls)
	}
	if cache.setCalls != 3 || cache.entries["fresh"] != "a chart" {
		t.Fatalf("described images must be cached: Set calls = %d, entries = %v", cache.setCalls, cache.entries)
	}
}

func TestHydrationWithoutImagesDoesNotTouchTheCache(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{}}
	b, _ := newHydrationBot(t, cache)

	got := b.hydrateMessagesWithImageDescriptions(context.Background(), []state.Message{{Text: "a"}, {Text: "b"}}, hydrationImages)

	if len(got) != 2 || cache.getManyCalls != 0 || cache.getCalls != 0 {
		t.Fatalf("got %d messages, GetMany=%d Get=%d; want no cache read without images", len(got), cache.getManyCalls, cache.getCalls)
	}
}

// A quoted copy of an image carries the same cache key as the original: one
// recognizer call serves both, as it did when the first description was cached
// before the quoted copy was looked up.
func TestQuotedImageIsDescribedOnce(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{}}
	b, describer := newHydrationBot(t, cache)

	// Two file IDs of one image: the unique ID is the cache key.
	original := state.Message{HasImage: true, ImageMeta: &state.ImageMeta{FileID: "file-a", FileUniqueID: "unique", FileSize: len(jpegTestBody)}}
	quote := state.Message{HasImage: true, ImageMeta: &state.ImageMeta{FileID: "file-b", FileUniqueID: "unique", FileSize: len(jpegTestBody)}}
	reply := state.Message{Text: "look at this", ReplyTo: &quote}

	got := b.hydrateMessagesWithImageDescriptions(context.Background(), []state.Message{original, reply}, hydrationImages)

	if describer.calls != 1 {
		t.Fatalf("describe calls = %d, want 1 for the original and its quoted copy", describer.calls)
	}
	if got[0].Image != "a chart" || got[1].ReplyTo.Image != "a chart" {
		t.Fatalf("both copies need the description, got %q and %q", got[0].Image, got[1].ReplyTo.Image)
	}
	if cache.setCalls != 1 {
		t.Fatalf("Set calls = %d, want 1", cache.setCalls)
	}
}

// The cache is an optimisation: when it fails the image is described as if it
// had missed, the turn goes on, and the log carries no description.
func TestImageCacheErrorStillDescribesImage(t *testing.T) {
	t.Parallel()

	errCache := errors.New("cache backend down")

	t.Run("batch", func(t *testing.T) {
		t.Parallel()

		cache := &mapImageCache{entries: map[string]string{"cached": "from cache"}, getManyErr: errCache, setErr: errCache}
		b, describer := newHydrationBot(t, cache)
		var logs bytes.Buffer
		b.logger = slog.New(slog.NewTextHandler(&logs, nil))

		got := b.hydrateMessagesWithImageDescriptions(context.Background(), []state.Message{imageMessage("cached"), imageMessage("fresh")}, hydrationImages)

		if got[0].Image != "a chart" || got[1].Image != "a chart" {
			t.Fatalf("images = %q, %q; want both described despite the cache error", got[0].Image, got[1].Image)
		}
		if describer.calls != 2 || cache.getCalls != 0 {
			t.Fatalf("describe calls = %d, Get calls = %d; want 2 and 0", describer.calls, cache.getCalls)
		}
		if !strings.Contains(logs.String(), "image cache") {
			t.Fatalf("a cache failure must be logged, got %q", logs.String())
		}
		if strings.Contains(logs.String(), "a chart") {
			t.Fatalf("the log leaks a description: %q", logs.String())
		}
	})

	t.Run("single", func(t *testing.T) {
		t.Parallel()

		cache := &mapImageCache{entries: map[string]string{}, getErr: errCache, setErr: errCache}
		b, describer := newHydrationBot(t, cache)
		var logs bytes.Buffer
		b.logger = slog.New(slog.NewTextHandler(&logs, nil))

		msg := imageMessage("fresh")
		b.ensureMessageImageDescription(context.Background(), &msg, hydrationImages)

		if msg.Image != "a chart" || describer.calls != 1 {
			t.Fatalf("image = %q after %d describe calls; want the description from one call", msg.Image, describer.calls)
		}
		if !strings.Contains(logs.String(), "image cache") || strings.Contains(logs.String(), "a chart") {
			t.Fatalf("want the cache failure logged without the description, got %q", logs.String())
		}
	})
}

// With recognition off no image is described and the cache is not consulted.
func TestHydrationRecognitionDisabledSkipsTheCache(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{}}
	b, describer := newHydrationBot(t, cache)

	quoted := imageMessage("quoted")
	msg := imageMessage("one")
	msg.ReplyTo = &quoted
	got := b.hydrateMessagesWithImageDescriptions(context.Background(), []state.Message{msg}, llmcontext.ImageRecognition{})

	if !strings.Contains(got[0].Image, "recognition disabled") || !strings.Contains(got[0].ReplyTo.Image, "recognition disabled") {
		t.Fatalf("want the placeholder on the message and its quote, got %q and %q", got[0].Image, got[0].ReplyTo.Image)
	}
	if describer.calls != 0 || cache.getManyCalls != 0 || cache.getCalls != 0 {
		t.Fatalf("describe=%d GetMany=%d Get=%d; want no work with recognition disabled", describer.calls, cache.getManyCalls, cache.getCalls)
	}
}

// A failed description leaves the image empty and does not stop the others.
func TestHydrationDescribeFailureLeavesOtherImages(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{}}
	b, describer := newHydrationBot(t, cache)
	describer.describeErr = errors.New("vision down")
	describer.recognition = vision.Recognition{}

	got := b.hydrateMessagesWithImageDescriptions(context.Background(), []state.Message{imageMessage("one"), imageMessage("two")}, hydrationImages)

	if got[0].Image != "" || got[1].Image != "" || cache.setCalls != 0 {
		t.Fatalf("a failed description must stay empty and uncached: %q, %q, Set calls = %d", got[0].Image, got[1].Image, cache.setCalls)
	}
	if describer.calls != 2 {
		t.Fatalf("describe calls = %d, want both images tried", describer.calls)
	}
}

// A batch read that fails because the turn is over ends hydration at once: no
// image is downloaded or described, and nothing is logged as an error per image.
func TestHydrationStopsWhenTheContextIsDone(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cache := &mapImageCache{entries: map[string]string{}, getManyErr: context.Canceled}
	b, describer := newHydrationBot(t, cache)
	var logs bytes.Buffer
	b.logger = slog.New(slog.NewTextHandler(&logs, nil))

	got := b.hydrateMessagesWithImageDescriptions(ctx, []state.Message{imageMessage("one"), imageMessage("two")}, hydrationImages)

	if len(got) != 2 || got[0].Image != "" || got[1].Image != "" {
		t.Fatalf("hydration on a done context = %+v, want the messages undescribed", got)
	}
	if describer.calls != 0 || cache.setCalls != 0 {
		t.Fatalf("describe calls = %d, Set calls = %d on a done context; want none", describer.calls, cache.setCalls)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a done context must not log errors per image:\n%s", logs.String())
	}
}

// Two copies of one image whose description fails are tried once: the second
// copy does not repeat the failed recognition, and both stay undescribed.
func TestFailedDescriptionIsTriedOncePerKey(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{}}
	b, describer := newHydrationBot(t, cache)
	describer.describeErr = errors.New("vision down")
	describer.recognition = vision.Recognition{}

	original := state.Message{HasImage: true, ImageMeta: &state.ImageMeta{FileID: "file-a", FileUniqueID: "unique", FileSize: len(jpegTestBody)}}
	quote := state.Message{HasImage: true, ImageMeta: &state.ImageMeta{FileID: "file-b", FileUniqueID: "unique", FileSize: len(jpegTestBody)}}
	reply := state.Message{Text: "look at this", ReplyTo: &quote}

	got := b.hydrateMessagesWithImageDescriptions(context.Background(), []state.Message{original, reply}, hydrationImages)

	if describer.calls != 1 {
		t.Fatalf("describe calls = %d, want 1 for two copies of one failing image", describer.calls)
	}
	if got[0].Image != "" || got[1].ReplyTo.Image != "" || cache.setCalls != 0 {
		t.Fatalf("a failed description must leave both copies empty and uncached: %q, %q, Set calls = %d", got[0].Image, got[1].ReplyTo.Image, cache.setCalls)
	}
}

// sequenceDescriber returns a distinct description per call, so a description
// that lands on the wrong image is visible.
type sequenceDescriber struct {
	fakeDescriber
}

func (d *sequenceDescriber) Describe(ctx context.Context, recognizer string, imageData []byte) (vision.Recognition, error) {
	recognition, err := d.fakeDescriber.Describe(ctx, recognizer, imageData)
	recognition.Text = fmt.Sprintf("description %d", d.calls)

	return recognition, err
}

// Each distinct miss gets its own description, in first-seen order, and the
// cache stores each under its own key.
func TestHydrationKeepsDescriptionsWithTheirImages(t *testing.T) {
	t.Parallel()

	cache := &mapImageCache{entries: map[string]string{"cached": "from cache"}}
	b, _ := newHydrationBot(t, cache)
	describer := &sequenceDescriber{}
	b.vision = describer

	first := imageMessage("first")
	quoted := imageMessage("second")
	first.ReplyTo = &quoted
	messages := []state.Message{first, imageMessage("cached"), imageMessage("third"), imageMessage("first")}

	got := b.hydrateMessagesWithImageDescriptions(context.Background(), messages, hydrationImages)

	want := map[string]string{"first": "description 1", "second": "description 2", "third": "description 3"}
	if got[0].Image != want["first"] || got[0].ReplyTo.Image != want["second"] || got[1].Image != "from cache" ||
		got[2].Image != want["third"] || got[3].Image != want["first"] {
		t.Fatalf("descriptions crossed between images: %q, %q, %q, %q, %q",
			got[0].Image, got[0].ReplyTo.Image, got[1].Image, got[2].Image, got[3].Image)
	}
	for key, description := range want {
		if cache.entries[key] != description {
			t.Fatalf("cache[%s] = %q, want %q", key, cache.entries[key], description)
		}
	}
	if describer.calls != 3 {
		t.Fatalf("describe calls = %d, want 3", describer.calls)
	}
}

// The single-image path stops on a done context like the batch path: the cache
// read failed only because the turn is over, so nothing is described and
// nothing is logged above debug level.
func TestSingleImageHydrationStopsWhenTheContextIsDone(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cache := &mapImageCache{entries: map[string]string{}, getErr: context.Canceled}
	b, describer := newHydrationBot(t, cache)
	var logs bytes.Buffer
	b.logger = slog.New(slog.NewTextHandler(&logs, nil))

	msg := imageMessage("one")
	b.ensureMessageImageDescription(ctx, &msg, hydrationImages)

	if msg.Image != "" || describer.calls != 0 || cache.setCalls != 0 {
		t.Fatalf("image = %q, describe calls = %d, Set calls = %d on a done context; want nothing done", msg.Image, describer.calls, cache.setCalls)
	}
	if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a done context must not log a warning or an error:\n%s", logs.String())
	}
}

// cancellingDescriber ends the turn while the first image is being described.
type cancellingDescriber struct {
	fakeDescriber

	cancel context.CancelFunc
}

func (d *cancellingDescriber) Describe(ctx context.Context, recognizer string, imageData []byte) (vision.Recognition, error) {
	recognition, err := d.fakeDescriber.Describe(ctx, recognizer, imageData)
	d.cancel()

	return recognition, err
}

// contextRecordingCache records whether the context of a Set was done.
type contextRecordingCache struct {
	*mapImageCache

	setContextErrs []error
}

func (c *contextRecordingCache) Set(ctx context.Context, meta *state.ImageMeta, description string) error {
	c.setContextErrs = append(c.setContextErrs, ctx.Err())

	return c.mapImageCache.Set(ctx, meta, description)
}

// A turn that ends while one image is being described keeps that description
// (it is cached on a context of its own) and skips the remaining images
// instead of failing and logging an error for each.
func TestHydrationStopsBetweenImagesAndKeepsThePaidDescription(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cache := &contextRecordingCache{mapImageCache: &mapImageCache{entries: map[string]string{}}}
	b, _ := newHydrationBot(t, cache.mapImageCache)
	b.imageCache = cache
	describer := &cancellingDescriber{cancel: cancel}
	describer.recognition = vision.Recognition{Text: "a chart"}
	b.vision = describer
	var logs bytes.Buffer
	b.logger = slog.New(slog.NewTextHandler(&logs, nil))

	got := b.hydrateMessagesWithImageDescriptions(ctx, []state.Message{imageMessage("one"), imageMessage("two"), imageMessage("three")}, hydrationImages)

	if describer.calls != 1 {
		t.Fatalf("describe calls = %d, want 1: the turn ended during the first image", describer.calls)
	}
	if got[0].Image != "a chart" || got[1].Image != "" || got[2].Image != "" {
		t.Fatalf("images = %q, %q, %q; want only the first described", got[0].Image, got[1].Image, got[2].Image)
	}
	if len(cache.setContextErrs) != 1 || cache.setContextErrs[0] != nil || cache.entries["one"] != "a chart" {
		t.Fatalf("the finished description must be cached on a live context: Set context errors = %v, entries = %v", cache.setContextErrs, cache.entries)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a turn that ended mid-batch must not log errors per image:\n%s", logs.String())
	}
}
