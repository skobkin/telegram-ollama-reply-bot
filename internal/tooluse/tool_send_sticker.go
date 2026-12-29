package tooluse

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/stickers"
	"telegram-ollama-reply-bot/internal/telegram/msgdesc"

	tu "github.com/mymmrac/telego/telegoutil"
)

const (
	sendStickerToolName = "send_sticker"

	// stickerMissLimit bounds calls per turn that name no single sticker; they
	// never consume the send attempt, but guessing is not unlimited. An exact
	// id still works after the limit.
	stickerMissLimit = 3

	stickerQueryMaxRunes = 100
	stickerCandidateMax  = 5
)

func (r *Runtime) stickerClock() time.Time {
	if r.stickerNow != nil {
		return r.stickerNow()
	}

	return time.Now()
}

// canSendSticker reports whether the run may still dispatch a sticker send:
// one admitted attempt per turn (failed and ambiguous ones included). After the
// miss limit it stays for one more call, as an exact id still works; a refusal
// ends that, so a model cannot repeat a bad call until the tool rounds run out.
func (s *runState) canSendSticker() bool {
	return s != nil && !s.stickerAttempted && !s.stickerLookupRefused
}

// unsolicited reports whether nobody asked for this run's output: a proactive
// turn or a scheduled task run. Only unsolicited runs are held to the sticker
// cooldown.
func (s *runState) unsolicited() bool {
	return s != nil && (s.proactive || s.scheduled)
}

// proactivelyCooling reports whether this run is unsolicited (proactive or
// scheduled) and its chat is inside the sticker cooldown. The cooldown is the
// per-chat spacing between a sticker send and the next UNSOLICITED one, from
// the run's settings snapshot (0 = off). Explicit requests (mention, reply to
// the bot, private chat) are never declined by it.
func (r *Runtime) proactivelyCooling(call CallContext) bool {
	return call.run.unsolicited() &&
		r.stickerCooldown.cooling(call.Scope.ChatID, r.stickerClock(), call.run.runtime.StickerProactiveCooldown)
}

// sendStickerPresentation hides send_sticker whenever calling it cannot
// succeed: nothing active, the turn's attempt used up, a lookup refused for too
// many misses, or a proactive turn inside the cooldown.
func (r *Runtime) sendStickerPresentation(call CallContext, p Presentation) (Presentation, bool) {
	if p, ok := r.stickersPresentation(call, p); !ok {
		return p, false
	}
	if call.run != nil && !call.run.canSendSticker() {
		return p, false
	}

	return p, true
}

func stickerSendError(code, message, hint string, class ErrorClass, retryable bool) toolResult {
	return ErrorResult(NewToolError(code, class, message, retryable, hint))
}

func stickerCancelledResult() toolResult {
	return stickerSendError("cancelled", "The sticker was cancelled before it was sent.", "", ErrorCancelled, false)
}

// stickerCandidate is one sticker the model can choose by id. It carries no
// set title: that text comes from Telegram.
type stickerCandidate struct {
	ID          string `json:"id"`
	Emoji       string `json:"emoji,omitempty"`
	Description string `json:"description,omitempty"`
}

// stickerChoiceResult offers the candidates of an unclear query. Descriptions
// are shortened until all candidates fit the result budget.
func stickerChoiceResult(hits []stickers.Hit, lastMiss bool) toolResult {
	hint := "Call send_sticker again with one candidate id."
	if lastMiss {
		hint = "Only an exact candidate id still works now; otherwise reply without a sticker."
	}
	result := stickerSendError("sticker_choice_needed", "No single sticker clearly matches, so nothing was sent.", hint, ErrorNotFound, true)
	for _, limit := range []int{80, stickerReducedDescriptionRunes, 24, 0} {
		candidates := make([]stickerCandidate, 0, len(hits))
		for _, hit := range hits {
			candidate := stickerCandidate{ID: hit.ID, Emoji: hit.Emoji}
			if limit > 0 {
				candidate.Description = ellipsize(hit.Description, limit)
			}
			candidates = append(candidates, candidate)
		}
		result.Data = map[string]any{"candidates": candidates}
		if _, preparation := prepareResult(result, sendStickerResultCharBudget); preparation == ResultPreparationComplete {
			break
		}
	}

	return result
}

func (r *Runtime) sendSticker(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	var payload struct {
		Sticker string `json:"sticker"`
	}
	decoded := decodeToolJSON(args, &payload)
	query := strings.TrimSpace(payload.Sticker)
	if !decoded || query == "" || utf8.RuneCountInString(query) > stickerQueryMaxRunes {
		return toolResult{}, invalidArguments(fmt.Sprintf(`Provide a JSON object with one "sticker" field of 1 to %d characters: an id, an emoji or a short English mood.`, stickerQueryMaxRunes))
	}
	run := callCtx.run
	if run == nil {
		return stickerSendError("run_state_unavailable", "Sticker state is unavailable for this call.", "", ErrorUnavailable, false), nil
	}

	// The turn's single attempt is checked before the query: a blocked turn
	// must not be coaxed into guessing.
	if run.stickerAttempted {
		return stickerSendError("sticker_limit_reached", "This turn already used its sticker send.", "Reply with text or say nothing instead.", ErrorPermanent, false), nil
	}
	var index *stickers.Index
	if r.stickers != nil {
		index = r.stickers.Snapshot()
	}
	match := index.Match(query, stickerCandidateMax)
	if match.Kind != stickers.MatchExactID && run.stickerMisses >= stickerMissLimit {
		run.stickerLookupRefused = true
		result := stickerSendError("sticker_lookup_limit", "Too many unclear sticker requests in this turn.", "Reply without a sticker.", ErrorPermanent, false)
		logToolResult(callCtx, result, "match", match.Kind)

		return result, nil
	}
	switch match.Kind {
	case stickers.MatchNone:
		run.stickerMisses++
		hint := "Try another emoji or English mood, or use list_stickers."
		if run.stickerMisses >= stickerMissLimit {
			hint = "Only an exact sticker id still works now; otherwise reply without a sticker."
		}
		result := stickerSendError("unknown_sticker", "No active sticker matches.", hint, ErrorNotFound, true)
		logToolResult(callCtx, result, "match", match.Kind)

		return result, nil
	case stickers.MatchChoice:
		run.stickerMisses++
		result := stickerChoiceResult(match.Candidates, run.stickerMisses >= stickerMissLimit)
		logToolResult(callCtx, result, "match", match.Kind, "candidates", len(match.Candidates))

		return result, nil
	}
	entry := match.Entry
	if r.actions == nil {
		return stickerSendError("sender_unavailable", "Sticker sending is not available.", "", ErrorUnavailable, false), nil
	}

	// Nothing that can decline or cancel the call may sit between the
	// admission below and the send: a reserved cooldown slot must always be
	// followed by a real dispatch attempt.
	if contextDone(ctx) {
		return stickerCancelledResult(), nil
	}
	if admitted, wait := r.stickerCooldown.admit(callCtx.Scope.ChatID, run.unsolicited(), r.stickerClock(), run.runtime.StickerProactiveCooldown); !admitted {
		declined := NewToolError("sticker_cooldown", ErrorRateLimited, "A sticker was sent in this chat moments ago.", false, "Reply with text or say nothing instead.")
		declined.RetryAfterSeconds = int((wait + time.Second - 1) / time.Second)

		result := ErrorResult(declined)
		logToolResult(callCtx, result, "match", match.Kind)

		return result, nil
	}

	params := tu.Sticker(tu.ID(callCtx.Scope.ChatID), tu.FileFromID(entry.FileID))
	if callCtx.Scope.TopicID != 0 {
		params.MessageThreadID = callCtx.Scope.TopicID
	}
	run.stickerAttempted = true
	message, err := r.actions.SendSticker(ctx, params)
	if err != nil {
		// One attempt per turn: whatever the transport said, no retry.
		classified := ClassifyError(err, true)
		classified.Retryable = false
		result := ErrorResult(classified)
		logToolResult(callCtx, result, "sticker_set_known", true, "match", match.Kind)

		return result, nil
	}
	if message == nil || message.MessageID <= 0 {
		// A "successful" response without a message id confirms nothing.
		result := stickerSendError("invalid_send_response", "Telegram's answer did not confirm the sticker.", "Do not repeat the send without verifying its outcome.", ErrorAmbiguous, false)
		logToolResult(callCtx, result, "match", match.Kind)

		return result, nil
	}

	r.recordSent(ctx, callCtx, message, msgdesc.Sticker(entry.Emoji, entry.Description))

	result := toolResult{
		Status:  "ok",
		Summary: "Sticker sent",
		Data: map[string]any{
			"id":          entry.SemanticID,
			"description": entry.Description,
			"chat_id":     callCtx.Scope.ChatID,
			"topic_id":    callCtx.Scope.TopicID,
			"message_id":  message.MessageID,
		},
	}
	logToolResult(callCtx, result, "message_id", message.MessageID, "match", match.Kind)

	return result, nil
}
