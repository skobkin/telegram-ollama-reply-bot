package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/llmcontext"
	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/systemone"
	"telegram-ollama-reply-bot/internal/vision"

	tg "github.com/mymmrac/telego"
)

// echoDescriber is a recognizer that describes an image as "desc:<file id>"
// (the fake file server serves the file ID as the file body) and records
// every call, so tests can tell which images were recognized and when.
type echoDescriber struct {
	mu    sync.Mutex
	files []string
}

func (d *echoDescriber) Describe(_ context.Context, _ string, imageData []byte) (vision.Recognition, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.files = append(d.files, string(imageData))

	return vision.Recognition{Text: "desc:" + string(imageData)}, nil
}

func (d *echoDescriber) Analyze(context.Context, string, []byte, string) (vision.Recognition, error) {
	return vision.Recognition{}, fmt.Errorf("unexpected analyze call")
}

func (d *echoDescriber) described() []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	return slices.Clone(d.files)
}

// lockedImageCache is a goroutine-safe in-memory image description cache.
type lockedImageCache struct {
	mu      sync.Mutex
	entries map[string]string
}

func (c *lockedImageCache) Get(_ context.Context, meta *state.ImageMeta) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	desc, ok := c.entries[meta.CacheKey()]

	return desc, ok, nil
}

func (c *lockedImageCache) GetMany(_ context.Context, metas []*state.ImageMeta) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := make(map[string]string)
	for _, meta := range metas {
		if desc, ok := c.entries[meta.CacheKey()]; ok {
			found[meta.CacheKey()] = desc
		}
	}

	return found, nil
}

func (c *lockedImageCache) Set(_ context.Context, meta *state.ImageMeta, description string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[meta.CacheKey()] = description

	return nil
}

func (c *lockedImageCache) Stats(context.Context) (state.ImageStats, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return state.ImageStats{Entries: len(c.entries)}, nil
}

// recognitionObservingClient wraps the decision client and records how many
// recognizer calls had happened when the decision request went out.
type recognitionObservingClient struct {
	inner     *fakeDecisionClient
	describer *echoDescriber
	atRequest []int
	at        []time.Time
	mu        sync.Mutex
}

func (c *recognitionObservingClient) Evaluate(ctx context.Context, req systemone.Request) (map[string]systemone.Answer, error) {
	c.mu.Lock()
	c.atRequest = append(c.atRequest, len(c.describer.described()))
	c.at = append(c.at, time.Now())
	c.mu.Unlock()

	return c.inner.Evaluate(ctx, req)
}

// imageParticipation is a proactive harness over the real decision engine
// with a recognizer that counts its calls.
type imageParticipation struct {
	p         *proactiveTestBot
	describer *echoDescriber
	cache     *lockedImageCache
	client    *recognitionObservingClient
}

const (
	imageChatID       int64 = -100999
	targetPhotoID           = "target-photo"
	repliedPhotoID          = "replied-photo"
	historyPhotoID          = "history-photo"
	imageTargetMsgID        = 71
	imageRepliedMsgID       = 70
)

// newImageParticipation wires the harness: recognition on, the "Describe
// images before deciding" switch set from describeBefore, the real engine
// behind a fake decision backend, and one older history message with a
// picture.
func newImageParticipation(t *testing.T, describeBefore bool, answers map[string]systemone.Answer) *imageParticipation {
	t.Helper()

	p := newProactiveTestBot(t, func(s *adminStoreStub) {
		s.DefaultInteractivityMode = adminconfig.InteractivityMentionsReplies
		s.DefaultInteractionProfile = adminconfig.ProfileTalkLow
		s.SystemOneModel = "decision-model"
		s.ChatModel = "generation-model"
		s.ImageRecognitionEnabled = true
		s.DescribeImagesBeforeDeciding = describeBefore
	})
	p.api.serveFiles = true

	describer := &echoDescriber{}
	cache := &lockedImageCache{entries: map[string]string{}}
	p.bot.vision = describer
	p.bot.imageCache = cache
	p.bot.imageRecognition = ImageRecognitionSettings{MaxImageBytes: 1 << 20}

	client := &recognitionObservingClient{inner: &fakeDecisionClient{answers: answers}, describer: describer}
	stop := p.bot.SetProactiveDecisions(client, &fakePersonaSource{})
	t.Cleanup(stop)

	mustAppend(t, p.history, state.ConversationScope{ChatID: imageChatID}, state.Message{
		ChatID: imageChatID, MessageID: 5, Name: "Hana", Text: "an older picture",
		HasImage: true, ImageMeta: &state.ImageMeta{FileID: historyPhotoID},
		CreatedAt: time.Now().Add(-time.Hour),
	})

	return &imageParticipation{p: p, describer: describer, cache: cache, client: client}
}

// deliverTargetPhoto delivers a non-explicit picture that replies to
// another picture.
func (h *imageParticipation) deliverTargetPhoto(t *testing.T) {
	t.Helper()

	h.p.deliver(t, tg.Update{UpdateID: 90, Message: &tg.Message{
		MessageID: imageTargetMsgID,
		Chat:      tg.Chat{ID: imageChatID, Type: tg.ChatTypeSupergroup, Title: "Test Group"},
		From:      &tg.User{ID: 21, FirstName: "Ivan"},
		Caption:   "look at this",
		Photo:     []tg.PhotoSize{{FileID: targetPhotoID, Width: 100, Height: 100}},
		ReplyToMessage: &tg.Message{
			MessageID: imageRepliedMsgID,
			Chat:      tg.Chat{ID: imageChatID, Type: tg.ChatTypeSupergroup},
			From:      &tg.User{ID: 30, FirstName: "Olga"},
			Caption:   "the original",
			Photo:     []tg.PhotoSize{{FileID: repliedPhotoID, Width: 100, Height: 100}},
		},
	}})
	awaitParticipation(t, h.p)
}

// decisionRequest is the single decision request as JSON.
func (h *imageParticipation) decisionRequest(t *testing.T) string {
	t.Helper()

	h.client.inner.mu.Lock()
	defer h.client.inner.mu.Unlock()
	if len(h.client.inner.requests) != 1 {
		t.Fatalf("want exactly one decision request, got %d", len(h.client.inner.requests))
	}
	encoded, err := json.Marshal(h.client.inner.requests[0].State)
	if err != nil {
		t.Fatalf("marshal decision state: %v", err)
	}

	return string(encoded)
}

// Recognition before the decision is a switch: off, an ignored picture costs
// no vision request and the reaction or reply turn describes what it answers;
// on, the pictures are described first, so the decision sees them.
func TestProactiveImageRecognitionTimingFollowsTheSwitch(t *testing.T) {
	ignore := decisionAnswers(0.0, 0.0, 0.0)
	react := decisionAnswers(0.0, 1.0, 0.0)
	reply := decisionAnswers(0.0, 0.0, 1.0)

	allImages := []string{historyPhotoID, targetPhotoID, repliedPhotoID}

	for _, tc := range []struct {
		name           string
		describeBefore bool
		answers        map[string]systemone.Answer
		wantAtDecision int
		wantDescribed  []string
	}{
		{"off ignore", false, ignore, 0, nil},
		{"off react", false, react, 0, allImages},
		{"off reply", false, reply, 0, allImages},
		{"on ignore", true, ignore, 3, allImages},
		{"on react", true, react, 3, allImages},
		{"on reply", true, reply, 3, allImages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newImageParticipation(t, tc.describeBefore, tc.answers)

			h.deliverTargetPhoto(t)

			if got := h.client.atRequest; len(got) != 1 || got[0] != tc.wantAtDecision {
				t.Fatalf("recognizer calls when the decision was requested = %v, want [%d]", got, tc.wantAtDecision)
			}
			got := h.describer.described()
			slices.Sort(got)
			want := slices.Clone(tc.wantDescribed)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("recognized images = %v, want %v", got, want)
			}
		})
	}
}

// With the switch off the decision context names an undescribed picture and
// keeps the placeholder out of the stored target, so the action turn still
// recognizes it.
func TestProactiveDecisionContextWithoutRecognition(t *testing.T) {
	h := newImageParticipation(t, false, decisionAnswers(0.0, 0.0, 1.0))

	h.deliverTargetPhoto(t)

	request := h.decisionRequest(t)
	for _, want := range []string{
		`"image_description":"[image attached]"`,
		`"replying_to_image_description":"[image attached]"`,
	} {
		if !strings.Contains(request, want) {
			t.Fatalf("decision context lacks %s:\n%s", want, request)
		}
	}
	if strings.Contains(request, "desc:") {
		t.Fatalf("nothing was described before the decision:\n%s", request)
	}
	if !slices.Contains(h.describer.described(), targetPhotoID) {
		t.Fatalf("the reply turn must describe the target picture, recognized %v", h.describer.described())
	}
	if text := h.p.lastDeliveredText(); text == "" {
		t.Fatal("the reply decision must deliver a reply")
	}
}

// A description the cache already holds is used with the switch off, for the
// history picture and the replied-to picture alike, without a recognizer call.
func TestProactiveDecisionContextUsesCachedDescriptionsWhenOff(t *testing.T) {
	h := newImageParticipation(t, false, decisionAnswers(0.0, 0.0, 0.0))
	h.cache.entries[historyPhotoID] = "cached history picture"
	h.cache.entries[repliedPhotoID] = "cached replied picture"

	h.deliverTargetPhoto(t)

	request := h.decisionRequest(t)
	for _, want := range []string{
		`"image_description":"cached history picture"`,
		`"replying_to_image_description":"cached replied picture"`,
		`"image_description":"[image attached]"`, // the target itself
	} {
		if !strings.Contains(request, want) {
			t.Fatalf("decision context lacks %s:\n%s", want, request)
		}
	}
	if got := h.describer.described(); len(got) != 0 {
		t.Fatalf("an ignored message must not reach the recognizer, got %v", got)
	}
}

// With the switch on, the replied-to picture's description reaches the
// decision model: the recognition of it is no longer wasted.
func TestProactiveDecisionContextRendersRepliedToDescriptionWhenOn(t *testing.T) {
	h := newImageParticipation(t, true, decisionAnswers(0.0, 0.0, 0.0))

	h.deliverTargetPhoto(t)

	request := h.decisionRequest(t)
	for _, want := range []string{
		`"image_description":"desc:target-photo"`,
		`"image_description":"desc:history-photo"`,
		`"replying_to_image_description":"desc:replied-photo"`,
	} {
		if !strings.Contains(request, want) {
			t.Fatalf("decision context lacks %s:\n%s", want, request)
		}
	}
}

// The switch only moves the decision's recognition: an explicit mention
// describes its picture the same way with either value.
func TestExplicitMentionDescribesImagesRegardlessOfTheSwitch(t *testing.T) {
	for _, describeBefore := range []bool{false, true} {
		t.Run(fmt.Sprintf("switch=%t", describeBefore), func(t *testing.T) {
			h := newImageParticipation(t, describeBefore, decisionAnswers(0.0, 0.0, 1.0))

			h.p.deliver(t, tg.Update{UpdateID: 91, Message: &tg.Message{
				MessageID: 80,
				Chat:      tg.Chat{ID: imageChatID, Type: tg.ChatTypeSupergroup, Title: "Test Group"},
				From:      &tg.User{ID: 21},
				Caption:   "@testbot what is this?",
				Photo:     []tg.PhotoSize{{FileID: "mention-photo", Width: 100, Height: 100}},
				CaptionEntities: []tg.MessageEntity{
					{Type: tg.EntityTypeMention, Offset: 0, Length: 8},
				},
			}})

			if got := h.client.inner.calls(); got != 0 {
				t.Fatalf("an explicit mention is not decided, got %d decision requests", got)
			}
			got := h.describer.described()
			if !slices.Contains(got, "mention-photo") {
				t.Fatalf("the mention's picture must be described, recognized %v", got)
			}
			if count := countOf(got, "mention-photo"); count != 1 {
				t.Fatalf("the mention's picture must be described once, got %d", count)
			}
			if h.p.deliveredCount() == 0 {
				t.Fatal("the mention must be answered")
			}
		})
	}
}

func countOf(items []string, item string) int {
	count := 0
	for _, candidate := range items {
		if candidate == item {
			count++
		}
	}

	return count
}

// The cache-only setting fills descriptions from the cache, through the
// reply chain, and never calls the recognizer or leaves a placeholder behind.
func TestEnsureMessageImageDescriptionCachedOnly(t *testing.T) {
	b, describer, _, _ := newImageTestBot(t, jpegTestBody)
	cache := &lockedImageCache{entries: map[string]string{"cached": "a cached picture"}}
	b.imageCache = cache

	message := func() *state.Message {
		return &state.Message{
			HasImage: true, ImageMeta: &state.ImageMeta{FileID: "fresh"},
			ReplyTo: &state.Message{HasImage: true, ImageMeta: &state.ImageMeta{FileID: "cached"}},
		}
	}
	images := llmcontext.ImageRecognition{Enabled: true, Recognizer: adminconfig.RecognizerOpenAICompat, CachedOnly: true}

	msg := message()
	b.ensureMessageImageDescription(context.Background(), msg, images)
	if msg.Image != "" {
		t.Fatalf("an uncached picture stays undescribed, got %q", msg.Image)
	}
	if msg.ReplyTo.Image != "a cached picture" {
		t.Fatalf("the replied-to picture takes its cached description, got %q", msg.ReplyTo.Image)
	}
	if describer.calls != 0 {
		t.Fatalf("cache-only must not call the recognizer, got %d calls", describer.calls)
	}

	// A later, full pass still recognizes the picture: nothing was cached
	// or stamped by the cache-only pass.
	describer.recognition = vision.Recognition{Text: "a fresh picture"}
	b.imageRecognition = ImageRecognitionSettings{MaxImageBytes: 1 << 20}
	images.CachedOnly = false
	b.ensureMessageImageDescription(context.Background(), msg, images)
	if msg.Image != "a fresh picture" || describer.calls != 1 {
		t.Fatalf("a full pass describes the picture: %q after %d calls", msg.Image, describer.calls)
	}

	// Recognition off keeps its placeholder, cache-only or not.
	off := message()
	b.ensureMessageImageDescription(context.Background(), off, llmcontext.ImageRecognition{CachedOnly: true})
	if off.Image == "" || off.ReplyTo.Image == "" {
		t.Fatalf("a disabled recognition still renders its placeholder: %q / %q", off.Image, off.ReplyTo.Image)
	}
}
