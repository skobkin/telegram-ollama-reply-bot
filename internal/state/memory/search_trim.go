package memory

import "slices"

// tokenApproxBytes is what the index accounts for one distinct token.
func tokenApproxBytes(token string) int64 {
	return int64(len(token) + 48)
}

// reclaimedBytes returns what dropping the message at position frees once the
// messages before it are gone: its entry, its postings and the tokens no later
// message holds.
func (i *conversationSearchIndex) reclaimedBytes(position int) int64 {
	entry := i.messages[position]
	size := entry.bytes + int64(len(entry.tokenIDs))*8
	for _, tokenID := range entry.tokenIDs {
		if positions := i.postings[tokenID]; positions[len(positions)-1] == position {
			size += tokenApproxBytes(i.tokens[tokenID])
		}
	}

	return size
}

// dropHead removes the n oldest messages by renumbering what is left, without
// tokenizing anything again, so a trim of a large stream holds the store lock
// briefly. The result is what buildSearchIndex makes of the remaining
// messages. The surviving entries' tokenIDs slices are renumbered in place;
// the maps and the other slices are new, which releases the removed data.
func (i *conversationSearchIndex) dropHead(n int) {
	n = max(0, min(n, len(i.messages)))
	if n == 0 {
		return
	}

	// newIDs[old] is a token's new ID plus one, and 0 while no remaining
	// message has held it. Walking the entries in order numbers the tokens as
	// a fresh build does.
	newIDs := make([]int, len(i.tokens))
	tokens := make([]string, 0)
	messages := make([]searchMessageEntry, 0, len(i.messages)-n)
	var size int64
	for _, entry := range i.messages[n:] {
		for k, old := range entry.tokenIDs {
			if newIDs[old] == 0 {
				tokens = append(tokens, i.tokens[old])
				newIDs[old] = len(tokens)
				size += tokenApproxBytes(i.tokens[old])
			}
			entry.tokenIDs[k] = newIDs[old] - 1
		}
		messages = append(messages, entry)
		size += entry.bytes + int64(len(entry.tokenIDs))*8
	}

	tokenToID := make(map[string]int, len(tokens))
	postings := make(map[int][]int, len(tokens))
	for old, next := range newIDs {
		if next == 0 {
			continue
		}
		positions := i.postings[old]
		first, _ := slices.BinarySearch(positions, n)
		kept := make([]int, len(positions)-first)
		for k, position := range positions[first:] {
			kept[k] = position - n
		}
		postings[next-1] = kept
		tokenToID[tokens[next-1]] = next - 1
	}

	*i = conversationSearchIndex{
		tokenToID: tokenToID,
		tokens:    tokens,
		postings:  postings,
		messages:  messages,
		bytes:     size,
	}
}
