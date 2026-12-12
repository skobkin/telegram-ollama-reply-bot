package tooluse

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/state"
)

func (r *Runtime) searchHistory(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	var payload struct {
		Keywords  []string `json:"keywords"`
		MatchMode string   `json:"match_mode"`
		Limit     int      `json:"limit"`
	}
	if !decodeToolJSON(args, &payload) && string(args) != "" && string(args) != "null" {
		return toolResult{}, invalidArguments("Provide keywords, match_mode and limit according to the schema.")
	}
	if len(payload.Keywords) == 0 {
		result := searchHistoryErrorResult("missing_required_field", "keywords must contain at least one search keyword")
		logToolResult(callCtx, result, "results_count", 0)

		return result, nil
	}
	matchMode := state.HistorySearchMatchMode(payload.MatchMode)
	if matchMode == "" {
		matchMode = state.HistorySearchMatchModeAll
	}
	if matchMode != state.HistorySearchMatchModeAll && matchMode != state.HistorySearchMatchModeAny {
		result := searchHistoryErrorResult("invalid_match_mode", "match_mode must be one of all, any")
		logToolResult(callCtx, result, "results_count", 0)

		return result, nil
	}
	if payload.Limit <= 0 {
		payload.Limit = defaultSearchHistoryResultLimit
	}
	if payload.Limit > maxSearchHistoryResultLimit {
		payload.Limit = maxSearchHistoryResultLimit
	}

	snapshot, err := r.history.Snapshot(ctx, callCtx.Scope)
	if err != nil {
		return toolResult{}, fmt.Errorf("read history snapshot: %w", err)
	}
	searchMatches, err := r.history.Search(ctx, callCtx.Scope, state.HistorySearchQuery{
		Keywords:  payload.Keywords,
		MatchMode: matchMode,
		Limit:     payload.Limit,
	})
	if err != nil {
		return toolResult{}, fmt.Errorf("search history: %w", err)
	}
	matches := make([]map[string]any, 0, len(searchMatches))
	for _, match := range searchMatches {
		msg := match.Message
		text := withAttachmentPlaceholder(msg, normalizeWhitespace(msg.Text))
		item := map[string]any{
			"name":             msg.Name,
			"username":         msg.Username,
			"text":             truncateUTF8(text, searchHistorySnippetCharLimit),
			"truncated":        utf8.RuneCountInString(text) > searchHistorySnippetCharLimit,
			"message_id":       msg.MessageID,
			"from_id":          msg.FromID,
			"is_me":            msg.IsMe,
			"created_at":       msg.CreatedAt.UTC().Format(time.RFC3339),
			"score":            match.Score,
			"match_kind":       match.MatchKind,
			"matched_keywords": match.MatchedKeywords,
		}
		if msg.Attachment != nil {
			item["attachment_kind"] = string(msg.Attachment.Kind)
		}
		matches = append(matches, item)
	}

	result := toolResult{
		Status:  "ok",
		Summary: fmt.Sprintf("Found %d history matches", len(matches)),
		Data: map[string]any{
			"keywords":   payload.Keywords,
			"match_mode": matchMode,
			"scope":      map[string]any{"chat_id": callCtx.Scope.ChatID, "topic_id": callCtx.Scope.TopicID},
			"matches":    matches,
			"searched":   len(snapshot.Messages),
		},
	}
	logToolResult(callCtx, result, "results_count", len(matches), "searched_count", len(snapshot.Messages))

	return result, nil
}

func searchHistoryErrorResult(code, message string) toolResult {
	return ErrorResult(NewToolError(code, ErrorArguments, message, true, "Provide keywords and select match_mode all or any."))
}
