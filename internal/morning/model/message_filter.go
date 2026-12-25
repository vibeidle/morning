package model

// MatchingMessageFilters returns every matching OR entry, without starting separate invocations.
func MatchingMessageFilters(filters []MessageFilter, m MessageInput) []int {
	matches := []int{}
	for i, filter := range filters {
		if !filter.MentionSelf || m.IsMentionSelf {
			matches = append(matches, i)
		}
	}
	return matches
}

// MatchesMessageFilters tests OR conditions; an empty list adds no conditions.
func MatchesMessageFilters(filters []MessageFilter, m MessageInput) bool {
	return len(filters) == 0 || len(MatchingMessageFilters(filters, m)) > 0
}
