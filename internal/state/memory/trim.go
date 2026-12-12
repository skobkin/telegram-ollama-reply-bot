package memory

import "time"

const (
	// A trim pass frees maxBytes/trimHeadroomDivisor below the budget, so a
	// full stream is not trimmed again, with its search index renumbered, on
	// every append.
	trimHeadroomDivisor = 32
	// trimHeadroomMinBudget is the smallest budget with headroom: below it a
	// pass is cheap and the share of history given up would show.
	trimHeadroomMinBudget = 1 << 20
)

// trimTarget is the size a trim pass brings the store down to.
func trimTarget(maxBytes int64) int64 {
	if maxBytes < trimHeadroomMinBudget {
		return maxBytes
	}

	return maxBytes - maxBytes/trimHeadroomDivisor
}

// tryTrimOversizedStream drops the head of the stream when the store is over
// its budget and reports whether that brought it within the budget. Callers
// hold s.mu.
func (s *ConversationStore) tryTrimOversizedStream(key string, bucket *conversationBucket) bool {
	if len(bucket.messages) == 0 || s.totalBytes <= s.maxBytes {
		return false
	}
	if len(s.streams) > 1 && bucket.bytes <= s.maxBytes {
		return false
	}

	beforeBytes := bucket.bytes
	trimmed := bucket.headToDrop(s.totalBytes-trimTarget(s.maxBytes), s.totalBytes-s.maxBytes)
	s.trimHead(key, bucket, trimmed)
	// headToDrop counts exactly, so this does not happen today. Should the
	// accounting drift, the last message goes too rather than letting the
	// whole stream be evicted.
	if s.totalBytes > s.maxBytes && len(bucket.messages) == 1 {
		s.trimHead(key, bucket, 1)
		trimmed++
	}

	s.logger.Warn(
		"trimming conversation stream head",
		"chat_id", bucket.scope.ChatID,
		"topic_id", bucket.scope.TopicID,
		"trimmed_messages", trimmed,
		"bytes_before", beforeBytes,
		"bytes_after", bucket.bytes,
	)

	return s.totalBytes <= s.maxBytes
}

// headToDrop returns how many of the oldest messages to drop to free toTarget
// bytes. The newest message may stay above the target, so it goes only when
// dropping all the others frees less than toBudget, what the budget requires.
// What each message frees is counted exactly.
func (b *conversationBucket) headToDrop(toTarget, toBudget int64) int {
	records := make(map[int64]int64)
	for seqKey := range b.reactionSeq {
		records[seqKey.messageID]++
	}

	var reclaimed int64
	n := 0
	for ; n < len(b.messages)-1 && reclaimed < toTarget; n++ {
		msg := b.messages[n]
		reclaimed += messageApproxBytes(msg)
		if b.searchIndex != nil {
			reclaimed += b.searchIndex.reclaimedBytes(n)
		}
		if msg.MessageID > 0 {
			reclaimed += messageIDRecordApproxBytes +
				records[int64(msg.MessageID)]*reactionSeqRecordApproxBytes
		}
	}
	if n == len(b.messages)-1 && reclaimed < toBudget {
		n++
	}

	return n
}

// trimBucketHead removes the single oldest message of the stream. Callers hold
// s.mu.
func (s *ConversationStore) trimBucketHead(key string, bucket *conversationBucket) {
	s.trimHead(key, bucket, 1)
}

// trimHead removes the n oldest messages of the stream, updating its search
// index once. Callers hold s.mu.
func (s *ConversationStore) trimHead(key string, bucket *conversationBucket, n int) {
	n = min(n, len(bucket.messages))
	if n <= 0 {
		return
	}

	removed := bucket.messages[:n]
	bucket.messages = bucket.messages[n:]
	s.counters.trimmedMessages += int64(n)

	var size int64
	removedIDs := make(map[int64]struct{}, n)
	for _, msg := range removed {
		size += messageApproxBytes(msg)
		s.dropUserIndex(key, msg)
		if msg.MessageID > 0 {
			removedIDs[int64(msg.MessageID)] = struct{}{}
			s.dropMessageID(bucket.scope.ChatID, msg.MessageID, key)
			// The record's bytes were charged to the bucket on append.
			size += messageIDRecordApproxBytes
		}
	}
	// The backing array outlives the reslice and must not keep the content.
	clear(removed)

	if bucket.searchIndex != nil {
		beforeSearchBytes := bucket.searchIndex.bytes
		s.dropIndexHead(bucket.searchIndex, n)
		size += beforeSearchBytes - bucket.searchIndex.bytes
	}
	size += bucket.pruneReactionSeq(removedIDs)

	bucket.bytes -= size
	s.totalBytes -= size
	bucket.lastUpdatedAt = time.Now().UTC()
	// The summary and the revision stay: coverage is tracked by sequence
	// number, so the summary still covers what it covered, and a trim of
	// uncovered messages shows up as a gap (see hasGap).
}

// pruneReactionSeq drops the reaction sequence records of the removed messages,
// so the map cannot grow past the surviving ones, and returns the accounted
// bytes that freed. Callers hold s.mu.
func (b *conversationBucket) pruneReactionSeq(removedIDs map[int64]struct{}) int64 {
	if len(b.reactionSeq) > 0 {
		for seqKey := range b.reactionSeq {
			if _, ok := removedIDs[seqKey.messageID]; ok {
				delete(b.reactionSeq, seqKey)
			}
		}
		// Go maps do not return their backing storage on delete, so the
		// survivors are compared against the high-water size since the last
		// allocation: small prunes would never cross a per-call threshold,
		// letting the original allocation stay retained outside the byte
		// accounting.
		if remaining := len(b.reactionSeq); remaining*2 <= b.reactionSeqPeak {
			if remaining == 0 {
				b.reactionSeq = nil
			} else {
				kept := make(map[reactionSeqKey]int64, remaining)
				for seqKey, seq := range b.reactionSeq {
					kept[seqKey] = seq
				}
				b.reactionSeq = kept
			}
			b.reactionSeqPeak = remaining
		}
	}

	seqBytes := int64(len(b.reactionSeq)) * reactionSeqRecordApproxBytes
	freed := b.reactionSeqBytes - seqBytes
	b.reactionSeqBytes = seqBytes

	return freed
}
