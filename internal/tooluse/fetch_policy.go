package tooluse

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"telegram-ollama-reply-bot/internal/adminconfig"
	"telegram-ollama-reply-bot/internal/state"
)

// This file enforces the URL fetch policy. In known_only the model may open
// only a URL that already exists in a source it did not write, so injected
// text cannot make it send data out inside a URL of its own making. Trusted:
// messages of chat members, web search results, and the exact URLs the feed
// tools return (the feeds find_feeds lists and the item links read_feed
// lists). Never read here: the bot's own messages, history summaries, fetched
// pages (apart from those tool results) and MCP results.

// effectiveURLFetchPolicy maps an unset or unknown value to the default, which
// restricts: a value that never reaches a run must not open fetching up.
func effectiveURLFetchPolicy(policy adminconfig.URLFetchPolicy) adminconfig.URLFetchPolicy {
	if !adminconfig.IsValidURLFetchPolicy(policy) {
		return adminconfig.DefaultURLFetchPolicy
	}

	return policy
}

func (c CallContext) urlFetchPolicy() adminconfig.URLFetchPolicy {
	if c.run == nil {
		return adminconfig.DefaultURLFetchPolicy
	}

	return effectiveURLFetchPolicy(c.run.urlFetchPolicy)
}

// canonicalFetchURL is the form URLs are compared in and, in known_only,
// fetched in. It normalizes only what the model must not be able to carry data
// in: scheme and host letter case, the default port and the fragment. Path,
// query and subdomain stay as written.
func canonicalFetchURL(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" || parsed.Host == "" {
		return "", false
	}
	// url.Parse has already lowercased the scheme.
	defaultPort := map[string]string{"http": "80", "https": "443"}[parsed.Scheme]
	if defaultPort == "" {
		return "", false
	}

	parsed.Host = asciiLower(parsed.Host)
	if parsed.Port() == defaultPort {
		parsed.Host = strings.TrimSuffix(parsed.Host, ":"+defaultPort)
	}
	if parsed.Path == "" {
		parsed.Path, parsed.RawPath = "/", ""
	}
	parsed.Fragment, parsed.RawFragment = "", ""

	return parsed.String(), true
}

// asciiLower leaves non-ASCII runes alone: Unicode lowercasing folds some
// look-alikes (the Kelvin sign into "k") that name a different domain.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}

		return r
	}, s)
}

// rememberToolURLs records URLs a search or feed tool returned as ones the
// model may open under known_only, in this run and in later ones of the same
// chat and topic. They are recorded whatever the current policy, so a later
// switch to known_only does not lose them. Only the exact URLs are kept, in
// canonical form: trusting a URL never trusts a prefix or a sibling.
//
// REBASE(#231): there the store calls take a context and return an error
// (RememberSearchURLs(ctx, ...) error, knownURL(ctx, ...) (bool, error)), and
// rememberSearchURLs logs a WARN when remembering fails (the result is still
// returned; later known_only fetches of those URLs are refused until the model
// searches again). This function replaced that body for search_web, read_feed
// and find_feeds: give it a ctx, pass the call's ctx from all three callers
// (tool_search_web.go, tool_read_feed.go, tool_find_feeds.go), and log the same
// WARN (chat_id, topic_id, url_count, error) on failure. Remove this note
// after the rebase.
func (r *Runtime) rememberToolURLs(ctx context.Context, callCtx CallContext, rawURLs []string) {
	if r.history == nil {
		return
	}

	urls := make([]string, 0, len(rawURLs))
	for _, raw := range rawURLs {
		if canonical, ok := canonicalFetchURL(raw); ok {
			urls = append(urls, canonical)
		}
	}
	if err := r.history.RememberSearchURLs(ctx, callCtx.Scope, urls); err != nil {
		// The result is still returned; later known_only fetches of these
		// URLs are refused until the model is shown them again.
		callLogger(ctx, callCtx, r.logger).Warn("cannot remember tool URLs",
			"chat_id", callCtx.Scope.ChatID, "topic_id", callCtx.Scope.TopicID, "url_count", len(urls), "error", err)
	}
}

// knownURL reports whether a canonical URL appears in a trusted source of the
// current chat and topic. The triggering message is checked on its own so that
// it and what it replies to count even once they have left history. A store
// error is returned: an unreadable history is not the same as an unknown URL.
func (r *Runtime) knownURL(ctx context.Context, callCtx CallContext, canonical string) (bool, error) {
	if messageMentionsURL(callCtx.Requester, canonical) {
		return true, nil
	}
	if r.history == nil {
		return false, nil
	}
	mentions := func(msg state.Message) bool { return messageMentionsURL(msg, canonical) }
	// The HasURL pages are a superset of the messages that can mention the
	// URL; the scan ends at a match or at the oldest retained message. A reset
	// between pages may skip or repeat messages, which at worst refuses.
	for before := int64(0); ; {
		page, err := r.history.ScanBackward(ctx, callCtx.Scope, state.ScanFilter{HasURL: true}, before, state.MaxReadMessages)
		if err != nil {
			return false, fmt.Errorf("scan history for links: %w", err)
		}
		if slices.ContainsFunc(page.Messages, mentions) {
			return true, nil
		}
		if page.NextBefore == 0 {
			break
		}
		before = page.NextBefore
	}
	searchURLs, err := r.history.SearchURLs(ctx, callCtx.Scope)
	if err != nil {
		return false, fmt.Errorf("read remembered search URLs: %w", err)
	}

	return slices.Contains(searchURLs, canonical), nil
}

// messageMentionsURL looks at a message and the one it replies to, skipping
// whatever the bot wrote. Hidden link targets are part of the stored text.
func messageMentionsURL(msg state.Message, canonical string) bool {
	if !msg.IsMe && textMentionsURL(msg.Text, canonical) {
		return true
	}

	return msg.ReplyTo != nil && !msg.ReplyTo.IsMe && textMentionsURL(msg.ReplyTo.Text, canonical)
}

// linkPunctuation is what may surround a link in prose, Markdown marks and
// CJK punctuation included.
const linkPunctuation = `"'()[]{}<>.,;:!?*` + "`" + "«»“”‘’…–—" + "。、，．！？：；（）【】「」『』《》"

// maxLinkTail bounds how many trailing punctuation characters may belong to a
// URL, which also bounds the work a message full of punctuation can cause.
const maxLinkTail = 8

// textMentionsURL accepts every reading of a link's trailing punctuation: a
// closing bracket can be part of the URL or of the sentence around it.
func textMentionsURL(text, canonical string) bool {
	for _, field := range strings.Fields(text) {
		candidate := strings.TrimLeft(field, linkPunctuation)
		end := len(strings.TrimRight(candidate, linkPunctuation))
		for range maxLinkTail + 1 {
			if got, ok := canonicalFetchURL(candidate[:end]); ok && got == canonical {
				return true
			}
			if end == len(candidate) {
				break
			}
			_, size := utf8.DecodeRuneInString(candidate[end:])
			end += size
		}
	}

	return false
}
