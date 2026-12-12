package state

type HistorySearchMatchMode string

const (
	HistorySearchMatchModeAll HistorySearchMatchMode = "all"
	HistorySearchMatchModeAny HistorySearchMatchMode = "any"
)

type HistorySearchQuery struct {
	Keywords  []string
	MatchMode HistorySearchMatchMode
	// Limit bounds the matches returned; a value below 1 or above
	// MaxReadMessages asks for MaxReadMessages.
	Limit int
}

type HistorySearchMatch struct {
	Message         Message
	Score           int
	MatchKind       string
	MatchedKeywords []string
}

// SearchResult is the outcome of a history search: the best matches and the
// number of retained messages the search ran over.
type SearchResult struct {
	Matches  []HistorySearchMatch
	Searched int
}
