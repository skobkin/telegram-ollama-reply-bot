package memory

// messageIDRecordApproxBytes approximates one dedupe index record (chat map
// entry: 8-byte message ID, stream key string header, map overhead) for budget
// accounting. It is charged to the bucket that holds the message, so every
// path that removes the message or its stream returns it.
const messageIDRecordApproxBytes = 48

// lookupMessageID returns the stream key that retains the positive message ID
// in the chat. Callers hold s.mu.
func (s *ConversationStore) lookupMessageID(chatID int64, messageID int) (string, bool) {
	key, ok := s.ids[chatID][messageID]

	return key, ok
}

// addMessageID records that the stream key retains the message ID. Callers
// hold s.mu and have checked the ID is positive and not yet indexed.
func (s *ConversationStore) addMessageID(chatID int64, messageID int, key string) {
	perChat := s.ids[chatID]
	if perChat == nil {
		perChat = make(map[int]string)
		s.ids[chatID] = perChat
	}
	perChat[messageID] = key
	if size := len(perChat); size > s.idsPeak[chatID] {
		s.idsPeak[chatID] = size
	}
}

// dropMessageID forgets the message ID when it is still indexed under key.
// Go maps keep their backing storage on delete, so the survivors are compared
// against the chat's high-water record count, the same way reactionSeq is: a
// substantial prune rebuilds the map, and an emptied chat is removed entirely.
// Callers hold s.mu.
func (s *ConversationStore) dropMessageID(chatID int64, messageID int, key string) {
	perChat := s.ids[chatID]
	if got, ok := perChat[messageID]; !ok || got != key {
		return
	}

	delete(perChat, messageID)
	remaining := len(perChat)
	if remaining == 0 {
		delete(s.ids, chatID)
		delete(s.idsPeak, chatID)

		return
	}
	if remaining*2 <= s.idsPeak[chatID] {
		kept := make(map[int]string, remaining)
		for id, streamKey := range perChat {
			kept[id] = streamKey
		}
		s.ids[chatID] = kept
		s.idsPeak[chatID] = remaining
	}
}
