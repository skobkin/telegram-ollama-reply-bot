package tooluse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/content/extractor"
	"telegram-ollama-reply-bot/internal/support/urlredact"
)

// knownOnlyFetchRule is the one wording of the known_only restriction, shared
// by the tool description and the tool policy.
const knownOnlyFetchRule = "Only links that users posted in this chat and URLs returned by a web search or a feed tool (find_feeds, read_feed) can be opened: pass the URL exactly as it appears there, and never compose, guess or edit one."

const knownOnlyFetchDescription = "Open an HTTP or HTTPS URL and read its title and main text. " + knownOnlyFetchRule +
	" Use it whenever such a link matters to the conversation or a search excerpt is not enough. Do not guess what a page says from its URL."

func (r *Runtime) fetchURLContent(ctx context.Context, callCtx CallContext, args json.RawMessage) (toolResult, error) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(args, &payload); err != nil {
		return toolResult{}, invalidArguments("Provide a JSON object matching the tool schema.")
	}
	if !isValidToolURL(payload.URL) {
		return toolResult{}, invalidArguments("url must use http or https")
	}

	target, err := r.permittedFetchURL(ctx, callCtx, payload.URL)
	if err != nil {
		return toolResult{}, err
	}

	settings := adminconfig.DefaultRuntimeSettings()
	if callCtx.run != nil {
		settings = callCtx.run.runtime
	}
	article, err := r.extractor.GetArticleFromURL(ctx, target, extractor.OptionsFor(settings))
	if err != nil {
		return toolResult{}, err
	}

	// The text field carries the Markdown rendering when available: it
	// preserves article structure within the same budget and field name the
	// model already knows. Plain text is the fallback.
	content := article.Markdown
	if content == "" {
		content = article.Text
	}
	content = strings.TrimSpace(content)

	result := toolResult{
		Status:  "ok",
		Summary: "URL content fetched",
		Data: map[string]any{
			"chat_id":     callCtx.Scope.ChatID,
			"topic_id":    callCtx.Scope.TopicID,
			"url":         article.URL,
			"title":       article.Title,
			"text":        truncateUTF8(content, fetchURLContentTextCharLimit),
			"extractedAt": time.Now().UTC().Format(time.RFC3339),
			"truncated":   utf8.RuneCountInString(content) > fetchURLContentTextCharLimit,
		},
	}
	logToolResult(callCtx, result,
		"url_host", urlredact.Host(article.URL),
		"text_length", len(content),
	)

	return result, nil
}

// permittedFetchURL applies the run's URL fetch policy and returns the URL to
// request. Under known_only that is the canonical form, never the model's own
// spelling. Redirects are not checked here: the server of a permitted URL picks
// the target, and the fetcher validates every hop.
func (r *Runtime) permittedFetchURL(ctx context.Context, callCtx CallContext, raw string) (string, error) {
	policy := callCtx.urlFetchPolicy()
	if policy == adminconfig.URLFetchUnrestricted {
		return raw, nil
	}

	canonical, ok := canonicalFetchURL(raw)
	if policy == adminconfig.URLFetchKnownOnly && ok {
		known, err := r.knownURL(ctx, callCtx, canonical)
		if err != nil {
			// The policy cannot be evaluated against unreadable history, so
			// the fetch is refused.
			return "", fmt.Errorf("check URL fetch policy: %w", err)
		}
		if known {
			return canonical, nil
		}
	}

	if callCtx.Logger != nil {
		var host string
		if parsed, err := url.Parse(raw); err == nil {
			host = parsed.Hostname()
		}
		callCtx.Logger.Info("url fetch refused by policy", "host", host, "policy", policy)
	}

	return "", NewToolError("url_not_permitted", ErrorPermanent,
		"This URL may not be opened: it was not posted by a user in this chat and no web search or feed tool returned it.",
		false, fetchRefusalHint(callCtx))
}

// fetchRefusalHint names only tools the model can call in this turn.
func fetchRefusalHint(callCtx CallContext) string {
	hint := "Use a URL exactly as a user posted it or as a web search or feed tool returned it; do not compose or edit URLs."
	if callCtx.run == nil {
		return hint
	}
	if _, ok := callCtx.run.advertised[listRecentLinksToolName]; ok {
		hint += " Call list_recent_links to get the exact URL from the chat."
	}
	if _, ok := callCtx.run.advertised[searchWebToolName]; ok {
		hint += " Use search_web to find the page."
	}

	return hint
}

// fetchURLPresentation hides the fetch tool when fetching is off and describes
// the restriction when only known URLs may be opened.
func fetchURLPresentation(call CallContext, p Presentation) (Presentation, bool) {
	switch call.urlFetchPolicy() {
	case adminconfig.URLFetchOff:
		return p, false
	case adminconfig.URLFetchKnownOnly:
		p.Description = knownOnlyFetchDescription
	}

	return p, true
}
