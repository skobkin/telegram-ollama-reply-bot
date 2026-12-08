package adminconfig

import "context"

// AnyGroupConfig reports whether match accepts the global defaults, which new
// groups get, or the resolved configuration of any group in the chat catalog.
// Private chats have positive IDs and are skipped.
func (s *Service) AnyGroupConfig(ctx context.Context, match func(ResolvedChatConfig) bool) (bool, error) {
	chats, err := s.ChatList(ctx)
	if err != nil {
		return false, err
	}

	ids := []int64{0}
	for _, chat := range chats {
		if chat.ChatID < 0 {
			ids = append(ids, chat.ChatID)
		}
	}

	for _, id := range ids {
		resolved, err := s.ResolveChatConfig(ctx, id)
		if err != nil {
			return false, err
		}
		if match(resolved) {
			return true, nil
		}
	}

	return false, nil
}
