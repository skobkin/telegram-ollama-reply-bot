package memory

import (
	"slices"

	"telegram-ollama-reply-bot/internal/state"
)

// maxSearchURLsPerStream bounds the tool-returned URLs kept per conversation.
// One web search returns a handful, but a feed tool call can return up to
// thirty item links, so the bound covers several of those plus recent
// searches.
const maxSearchURLsPerStream = 256

// RememberSearchURLs records URLs returned by web search and feed tools next
// to a conversation. See the ConversationStore interface for the contract.
func (s *ConversationStore) RememberSearchURLs(scope state.ConversationScope, urls []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := scopeKey(scope)
	bucket, ok := s.streams[key]
	if !ok {
		return
	}

	var added int64
	for _, url := range urls {
		if url == "" {
			continue
		}
		if i := slices.Index(bucket.searchURLs, url); i >= 0 {
			bucket.searchURLs = slices.Delete(bucket.searchURLs, i, i+1)
		} else {
			added += int64(len(url))
		}
		bucket.searchURLs = append(bucket.searchURLs, url)
	}
	if excess := len(bucket.searchURLs) - maxSearchURLsPerStream; excess > 0 {
		for _, dropped := range bucket.searchURLs[:excess] {
			added -= int64(len(dropped))
		}
		bucket.searchURLs = slices.Delete(bucket.searchURLs, 0, excess)
	}

	bucket.bytes += added
	s.totalBytes += added
	s.touchStreamOrder(key)
	s.evictIfNeeded()
	s.budget.Set("conversation", s.totalBytes)
}

// SearchURLs returns the remembered tool-returned URLs, oldest first.
func (s *ConversationStore) SearchURLs(scope state.ConversationScope) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	bucket, ok := s.streams[scopeKey(scope)]
	if !ok {
		return nil
	}

	return slices.Clone(bucket.searchURLs)
}
