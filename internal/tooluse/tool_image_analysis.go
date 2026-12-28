package tooluse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/state"
	"telegram-ollama-reply-bot/internal/vision"

	"telegram-ollama-reply-bot/internal/execution"
)

const (
	defaultRecentImagesResultLimit = 5
	maxRecentImagesResultLimit     = 10

	recentImagesDescriptionCharLimit = 200
	recentImagesTextCharLimit        = 180
	recentImagesNameCharLimit        = 40
	analyzeImageAnalysisCharLimit    = 2200
	analyzeImageMinAnalysisChars     = 64
	analyzeImagePromptMaxChars       = 4000
)

// Stable error codes surfaced to the model by the image tools.
const (
	analyzeErrorCodeImageNotFound     = "image_not_found"
	analyzeErrorCodePromptInvalid     = "prompt_invalid"
	analyzeErrorCodeImageTooLarge     = "image_too_large"
	analyzeErrorCodeUnsupportedType   = "unsupported_image_type"
	analyzeErrorCodeRecognitionFailed = "recognition_failed"
)

// imageEntryDetail is the listRecentImages fit-ladder detail level: entries
// degrade from full metadata to compact identities to bare message_ids so
// every requested identity stays discoverable under the wire budget before
// any entry is dropped.
type imageEntryDetail int

const (
	imageEntryFull imageEntryDetail = iota
	imageEntryCompact
	imageEntryIDOnly
)

// listRecentImages lists recent image-bearing messages in the current
// chat/topic so the model can pick the right message_id before a paid
// analysis. It is strictly local: no cache wiring, no network fetch, no
// recognition.
func (r *Runtime) listRecentImages(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	var payload struct {
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(args, &payload); err != nil && string(args) != "" && string(args) != "null" {
		return toolResult{}, invalidArguments("Provide a JSON object matching the tool schema.")
	}
	if payload.Limit <= 0 {
		payload.Limit = defaultRecentImagesResultLimit
	}
	if payload.Limit > maxRecentImagesResultLimit {
		payload.Limit = maxRecentImagesResultLimit
	}

	sources, err := r.recentImageSources(ctx, callCtx, payload.Limit)
	if err != nil {
		return toolResult{}, err
	}

	if len(sources) == 0 {
		result := toolResult{
			Status:  execution.StatusEmpty,
			Summary: "No image-bearing messages were found in the current chat/topic history",
			Data: map[string]any{
				"chat_id":  callCtx.Scope.ChatID,
				"topic_id": callCtx.Scope.TopicID,
			},
		}
		logToolResult(callCtx, result, "images_count", 0)

		return result, nil
	}

	totalFound := len(sources)

	// renderImages builds the wire entries at a detail level. Compact keeps
	// a bounded identity (name, time, description presence); IDOnly keeps
	// only the message_id — every requested identity stays discoverable
	// under the wire budget before any entry is dropped.
	renderImages := func(descLimit, textLimit int, detail imageEntryDetail) []map[string]any {
		images := make([]map[string]any, 0, len(sources))
		for _, msg := range sources {
			entry := map[string]any{
				"message_id": msg.MessageID,
			}

			switch detail {
			case imageEntryIDOnly:
				images = append(images, entry)

				continue
			case imageEntryCompact:
				entry["name"] = truncateUTF8(msg.Name, recentImagesNameCharLimit)
				entry["created_at"] = formatToolTime(msg.CreatedAt)
				entry["has_description"] = msg.Image != ""

				images = append(images, entry)

				continue
			}

			entry["reply_to_message_id"] = replyToMessageID(msg)
			entry["from_id"] = msg.FromID
			entry["name"] = msg.Name
			entry["username"] = msg.Username
			entry["created_at"] = formatToolTime(msg.CreatedAt)
			entry["has_description"] = msg.Image != ""
			// The description fields mirror the stored message only: hydration
			// fills cloned prompt copies and caches text in the image cache, so
			// the stored text is often empty — has_description:false is normal
			// and does not mean the image was never described.
			if msg.Image != "" && descLimit > 0 {
				entry["description_preview"] = truncateUTF8(normalizeWhitespace(msg.Image), descLimit)
			}
			if text := normalizeWhitespace(msg.Text); text != "" && textLimit > 0 {
				entry["text_preview"] = truncateUTF8(text, textLimit)
			}

			images = append(images, entry)
		}

		return images
	}

	buildResult := func(images []map[string]any, omitted int, detail imageEntryDetail) toolResult {
		summary := fmt.Sprintf("Found %d recent image-bearing message(s)", len(images))
		data := map[string]any{
			"chat_id":  callCtx.Scope.ChatID,
			"topic_id": callCtx.Scope.TopicID,
			"images":   images,
		}
		if detail >= imageEntryCompact {
			data["compact"] = true
		}
		if detail >= imageEntryIDOnly {
			data["ids_only"] = true
		}
		if omitted > 0 {
			summary += fmt.Sprintf(", omitted %d older due to result size", omitted)
			data["total_found"] = totalFound
			data["omitted_count"] = omitted
		}

		return toolResult{Status: "ok", Summary: summary, Data: data}
	}

	// Wire-budget fit ladder, identities first: shrink previews (halving),
	// then strip entries to compact identities, then to bare message_ids —
	// keeping every requested identity discoverable — and only as a true
	// last resort drop the oldest entries with truthful counts. The common
	// marshaler never has to hard-cut the JSON mid-string.
	images := renderImages(recentImagesDescriptionCharLimit, recentImagesTextCharLimit, imageEntryFull)
	descLimit, textLimit := recentImagesDescriptionCharLimit, recentImagesTextCharLimit
	detail := imageEntryFull
	omitted := 0
	for marshaledRunes(buildResult(images, omitted, detail)) > listImagesResultCharBudget {
		switch {
		case descLimit > 0 || textLimit > 0:
			descLimit /= 2
			textLimit /= 2
			images = renderImages(descLimit, textLimit, detail)
		case detail < imageEntryIDOnly:
			detail++
			images = renderImages(descLimit, textLimit, detail)
		case len(sources) > 1:
			sources = sources[:len(sources)-1]
			omitted++
			images = renderImages(descLimit, textLimit, detail)
		default:
			// Nothing left to shrink without losing the only identity; the
			// common marshaler's hard cut is the last resort.
			result := buildResult(images, omitted, detail)
			logToolResult(callCtx, result, "images_count", len(images), "omitted_count", omitted)

			return result, nil
		}
	}

	result := buildResult(images, omitted, detail)
	logToolResult(callCtx, result, "images_count", len(images), "omitted_count", omitted, "compact", detail >= imageEntryCompact, "ids_only", detail >= imageEntryIDOnly)

	return result, nil
}

// imageRecognitionOn reports whether the call's run has image recognition
// on: no run means no snapshot, so the image tools stay off.
func imageRecognitionOn(call CallContext) bool {
	return call.run != nil && call.run.imageRecognitionEnabled
}

// imageRecognitionPresentation shows the image tools only to runs with
// image recognition on.
func imageRecognitionPresentation(call CallContext, p Presentation) (Presentation, bool) {
	return p, imageRecognitionOn(call)
}

// analyzeImage re-analyzes a retained image under the model's own prompt via
// the attached ImageAnalyzer. Resolution accepts only scope-validated
// message identities; file IDs, URLs, and paths are never accepted from the
// model. Each invocation performs exactly one recognition request.
func (r *Runtime) analyzeImage(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	if !imageRecognitionOn(callCtx) {
		return ErrorResult(NewToolError("tool_unavailable", ErrorUnavailable, "Image recognition is off for this turn.", false, "")), nil
	}

	var payload struct {
		MessageID int    `json:"message_id"`
		Prompt    string `json:"prompt"`
	}
	if !decodeToolJSON(args, &payload) {
		return toolResult{}, invalidArguments("Provide an object with only message_id (a positive integer) and prompt (a string).")
	}
	if payload.MessageID < 1 {
		return toolResult{}, invalidArguments("message_id must be a positive integer")
	}

	prompt := strings.TrimSpace(payload.Prompt)
	if prompt == "" || utf8.RuneCountInString(prompt) > analyzeImagePromptMaxChars {
		result := imageAnalysisErrorResult(callCtx, analyzeErrorCodePromptInvalid,
			"prompt must be non-empty and at most 4000 characters", payload.MessageID)
		logToolResult(callCtx, result, "message_id", payload.MessageID)

		return result, nil
	}

	meta, err := r.resolveImage(ctx, callCtx, payload.MessageID)
	if err != nil {
		return toolResult{}, err
	}
	if meta == nil {
		// Deliberately indistinguishable for never-existed, evicted,
		// another chat/topic, and text-only message ids — no probing.
		result := imageAnalysisErrorResult(callCtx, analyzeErrorCodeImageNotFound, "No image is available for that message in the current chat/topic.", payload.MessageID)
		logToolResult(callCtx, result, "message_id", payload.MessageID)

		return result, nil
	}

	rawAnalysis, err := r.imageAnalyzer.AnalyzeImage(ctx, *meta, prompt, callCtx.run.runtime.ImageRecognizer)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ErrorResult(ClassifyError(err, false)), nil
		}
		result := imageAnalysisErrorResult(callCtx, analyzeErrorCode(err), "Image analysis could not complete. Check the image type and size or try a different image.", payload.MessageID)
		logToolResult(callCtx, result, "message_id", payload.MessageID, "analysis_length", 0)

		return result, nil
	}

	// Wire-budget fit: keep the LONGEST useful analysis prefix whose
	// serialized result fits the budget, so the common marshaler never
	// hard-cuts the JSON mid-string. Escaped runes cost several wire
	// characters each (quotes, backslashes, newlines, HTML-style
	// characters), so the largest fitting length is measured with a bounded
	// binary search over the marshal check rather than derived from raw
	// rune counts.
	buildResult := func(analysis string) toolResult {
		data := map[string]any{
			"chat_id":    callCtx.Scope.ChatID,
			"topic_id":   callCtx.Scope.TopicID,
			"message_id": payload.MessageID,
			"analysis":   analysis,
			"note":       "fresh analysis under your prompt; the cached baseline description is unchanged",
		}
		if utf8.RuneCountInString(analysis) < utf8.RuneCountInString(rawAnalysis) {
			data["truncated"] = true
		}

		return toolResult{Status: "ok", Summary: "Image analyzed under the requested prompt", Data: data}
	}

	fits := func(analysis string) bool {
		return marshaledRunes(buildResult(analysis)) <= analyzeImageResultCharBudget
	}

	current := truncateUTF8(rawAnalysis, analyzeImageAnalysisCharLimit)
	if !fits(current) {
		// Monotone in the prefix length: binary search the longest fitting
		// prefix between 1 rune and one below the preview limit.
		best := 0
		for lo, hi := 1, utf8.RuneCountInString(current)-1; lo <= hi; {
			mid := lo + (hi-lo)/2
			if fits(truncateUTF8(rawAnalysis, mid)) {
				best = mid
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if best > 0 {
			current = truncateUTF8(rawAnalysis, best)
		} else {
			// The structured reducer handles a pathological remaining budget.
			current = truncateUTF8(rawAnalysis, analyzeImageMinAnalysisChars)
		}
	}

	result := buildResult(current)
	logToolResult(callCtx, result,
		"message_id", payload.MessageID,
		"analysis_length", len(rawAnalysis),
		"analysis_returned", utf8.RuneCountInString(current),
	)

	return result, nil
}

// marshaledRunes reports the wire length the common result marshaling would
// produce, accounting for JSON escaping and metadata overhead.
func marshaledRunes(result toolResult) int {
	data, err := json.Marshal(result)
	if err != nil {
		return 1 << 30
	}

	return utf8.RuneCountInString(string(data))
}

// messageInScope enforces the scope-equality rule for every image-tool
// candidate: ChatID and TopicID must match exactly (topic 0 is an exact
// value, never a wildcard).
func messageInScope(msg state.Message, scope state.ConversationScope) bool {
	return msg.ChatID == scope.ChatID && msg.TopicID == scope.TopicID
}

// recentImageSources returns up to limit image-bearing candidates in
// image-tool resolution order: the requester's reply chain first, then the
// stored image messages newest first, paged until the limit is reached or
// history is exhausted.
func (r *Runtime) recentImageSources(ctx context.Context, callCtx CallContext, limit int) ([]state.Message, error) {
	candidates := newScopeCandidates(callCtx.Scope, callCtx.Requester)
	sources := make([]state.Message, 0, limit)
	take := func(msg state.Message) {
		if len(sources) < limit && msg.MessageID != 0 && msg.HasImage {
			sources = append(sources, msg)
		}
	}
	for _, msg := range candidates.messages {
		take(msg)
	}

	for before := int64(0); len(sources) < limit; {
		page, err := r.history.ScanBackward(ctx, callCtx.Scope, state.ScanFilter{HasImage: true}, before, historyScanPageSize)
		if err != nil {
			return nil, fmt.Errorf("scan history for images: %w", err)
		}
		for _, msg := range page.Messages {
			if candidates.addStored(msg) {
				take(msg)
			}
		}
		if page.NextBefore == 0 {
			break
		}
		before = page.NextBefore
	}

	return sources, nil
}

// resolveImage finds the image metadata for messageID among the requester's
// reply chain and, when the chain does not hold that message, its stored copy.
// A nil result carries no information about why (see resolveScopeImage).
func (r *Runtime) resolveImage(ctx context.Context, callCtx CallContext, messageID int) (*state.ImageMeta, error) {
	chain := newScopeCandidates(callCtx.Scope, callCtx.Requester).messages
	if slices.ContainsFunc(chain, func(msg state.Message) bool { return msg.MessageID == messageID }) {
		return resolveScopeImage(callCtx.Scope, callCtx.Requester, nil, messageID), nil
	}

	stored, err := r.history.GetMessages(ctx, callCtx.Scope, []int{messageID})
	if err != nil {
		return nil, fmt.Errorf("read image message: %w", err)
	}

	return resolveScopeImage(callCtx.Scope, callCtx.Requester, stored, messageID), nil
}

// scopeCandidates collects messages in image-tool resolution order — the
// requester, then its recursive reply chain innermost-first, then stored
// messages in the order added — keeping only scope-validated, deduplicated
// (by message_id) nodes. A scope-mismatched reply-chain node is skipped and
// stops the traversal (its ancestors sit outside the current scope's
// context); the chain is bounded by messageThreadChainLimit with visited-id
// cycle protection.
type scopeCandidates struct {
	scope    state.ConversationScope
	seen     map[int]struct{}
	messages []state.Message
}

func newScopeCandidates(scope state.ConversationScope, requester state.Message) *scopeCandidates {
	c := &scopeCandidates{scope: scope, seen: make(map[int]struct{}, messageThreadChainLimit+1)}
	if !messageInScope(requester, scope) {
		return c
	}

	c.add(requester)
	node := requester.ReplyTo
	for depth := 0; node != nil && depth < messageThreadChainLimit; depth++ {
		if !messageInScope(*node, scope) {
			break
		}
		if !c.add(*node) {
			break
		}
		node = node.ReplyTo
	}

	return c
}

func (c *scopeCandidates) add(msg state.Message) bool {
	if msg.MessageID != 0 {
		if _, ok := c.seen[msg.MessageID]; ok {
			return false
		}
		c.seen[msg.MessageID] = struct{}{}
	}
	c.messages = append(c.messages, msg)

	return true
}

// addStored adds a stored message and reports whether it became a candidate.
// The EVERY-candidate scope rule: stored nodes are scope-checked too, so a
// foreign node can never supply an image or shadow an in-scope duplicate
// (per-scope streams normally mask this, but the helper contract must hold on
// its own).
func (c *scopeCandidates) addStored(msg state.Message) bool {
	if !messageInScope(msg, c.scope) {
		return false
	}

	return c.add(msg)
}

// scopeMessageCandidates returns the requester chain followed by the stored
// messages newest first (stored is oldest first), as scopeCandidates orders
// them.
func scopeMessageCandidates(scope state.ConversationScope, requester state.Message, stored []state.Message) []state.Message {
	c := newScopeCandidates(scope, requester)
	for i := len(stored) - 1; i >= 0; i-- {
		c.addStored(stored[i])
	}

	return c.messages
}

// resolveScopeImage finds the retained image metadata for messageID using
// only scope-validated candidates. A nil result is definitive and carries no
// information about why: never-existed, evicted, another chat/topic, and
// text-only message ids are indistinguishable.
func resolveScopeImage(scope state.ConversationScope, requester state.Message, stored []state.Message, messageID int) *state.ImageMeta {
	for _, msg := range scopeMessageCandidates(scope, requester, stored) {
		if msg.MessageID != messageID {
			continue
		}

		// Identity matched a scope-validated message: it is the definitive
		// answer even when it carries no image.
		if msg.HasImage && msg.ImageMeta != nil {
			meta := *msg.ImageMeta

			return &meta
		}

		return nil
	}

	return nil
}

// analyzeErrorCode maps analyzer failures to stable tool error codes. The
// analyzer's error chains are already secret-free (classified and discarded
// at the bot boundary), so their text can surface to the model unchanged.
func analyzeErrorCode(err error) string {
	switch {
	case errors.Is(err, vision.ErrImageTooLarge):
		return analyzeErrorCodeImageTooLarge
	case errors.Is(err, vision.ErrUnsupportedImageType):
		return analyzeErrorCodeUnsupportedType
	default:
		return analyzeErrorCodeRecognitionFailed
	}
}

func imageAnalysisErrorResult(callCtx CallContext, code, message string, messageID int) toolResult {
	data := map[string]any{
		"chat_id":    callCtx.Scope.ChatID,
		"topic_id":   callCtx.Scope.TopicID,
		"message_id": messageID,
	}

	class := ErrorArguments
	retry := true
	hint := "Use a supported image and a non-empty focused prompt of at most 4000 characters."
	if code == analyzeErrorCodeImageNotFound {
		class = ErrorNotFound
		hint = "Use list_recent_images to find an available message_id."
	}
	if code == analyzeErrorCodeRecognitionFailed {
		class = ErrorTransient
		hint = "Try again if the analysis is still needed."
	}

	return toolResult{
		Status:  "error",
		Summary: "Image analysis failed",
		Error:   NewToolError(code, class, message, retry, hint),
		Data:    data,
	}
}

func formatToolTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}

	return value.UTC().Format(time.RFC3339)
}
