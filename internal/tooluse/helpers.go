package tooluse

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/llm"
	"telegram-ollama-reply-bot/internal/logging"
)

const (
	fetchURLContentTextCharLimit    = 2600
	searchHistorySnippetCharLimit   = 280
	recentLinksSnippetCharLimit     = 180
	messageThreadSnippetCharLimit   = 220
	defaultSearchHistoryResultLimit = 5
	maxSearchHistoryResultLimit     = 20
	defaultRecentLinksResultLimit   = 5
	maxRecentLinksResultLimit       = 10

	// historyScanPageSize is the page the list tools ask ScanBackward for:
	// a full result fits in one page even after the reply-chain duplicates.
	historyScanPageSize = 50
)

func truncateUTF8(text string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(text) <= limit {
		return text
	}

	runes := []rune(text)
	if limit <= 1 {
		return string(runes[:limit])
	}

	return string(runes[:limit-1]) + "…"
}

func accumulateUsage(total *llm.TokenUsage, next llm.TokenUsage) {
	total.PromptTokens += next.PromptTokens
	total.CompletionTokens += next.CompletionTokens
	total.TotalTokens += next.TotalTokens
	total.Cost += next.Cost
}

func usagePointer(usage llm.TokenUsage) *llm.TokenUsage {
	if usage == (llm.TokenUsage{}) {
		return nil
	}

	return &usage
}

func normalizeWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// ExtractHTTPURLs returns the unique http(s) URLs mentioned in a message
// text. Candidates are whitespace-separated fields with surrounding
// punctuation trimmed, except brackets that close one inside the URL; every
// returned URL has passed scheme validation and round-trips through url.Parse,
// which keeps a fragment a fragment. Shared by the link-scanning tools and the
// auto-summarizer.
func ExtractHTTPURLs(text string) []string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return nil
	}

	result := make([]string, 0, len(fields))
	for _, field := range fields {
		candidate := trimLinkPunctuation(field)
		if !isValidToolURL(candidate) {
			continue
		}

		parsed, err := url.Parse(candidate)
		if err != nil {
			continue
		}

		result = append(result, parsed.String())
	}

	return result
}

// trimLinkPunctuation strips the prose around a link. A trailing bracket stays
// when the URL itself opened it, as in /wiki/Go_(game).
func trimLinkPunctuation(field string) string {
	candidate := strings.TrimLeft(field, linkPunctuation)
	end := len(strings.TrimRight(candidate, linkPunctuation))

	unclosed := map[byte]int{
		')': strings.Count(candidate[:end], "(") - strings.Count(candidate[:end], ")"),
		']': strings.Count(candidate[:end], "[") - strings.Count(candidate[:end], "]"),
		'}': strings.Count(candidate[:end], "{") - strings.Count(candidate[:end], "}"),
	}
	for end < len(candidate) && unclosed[candidate[end]] > 0 {
		unclosed[candidate[end]]--
		end++
	}

	return candidate[:end]
}

// callLogger prefers the call's own logger, which carries tool_name and
// tool_call_id, and falls back to the context's or the runtime's logger.
func callLogger(ctx context.Context, callCtx CallContext, fallback *slog.Logger) logger {
	if callCtx.Logger != nil {
		return callCtx.Logger
	}

	return logging.FromContext(ctx, fallback)
}

func logToolResult(callCtx CallContext, result toolResult, attrs ...any) {
	if callCtx.Logger == nil {
		return
	}

	fields := make([]any, 0, len(attrs)+10)
	fields = append(fields,
		"status", result.Status,
		"topic_id", callCtx.Scope.TopicID,
	)

	result = normalizeResult(result)
	if result.Error != nil {
		fields = append(fields, "error_code", result.Error.Code, "error_class", result.Error.Class, "retryable", result.Error.Retryable)
	}

	fields = append(fields, attrs...)

	callCtx.Logger.Info("tool result", fields...)
}
