package model

// Pagination gives directions and cursors for continuing a list query without defining resource cursor payloads.
type Pagination struct {
	// HasMoreBefore indicates records remain before the start of the page.
	HasMoreBefore bool `json:"has_more_before"`
	// HasMoreAfter indicates records remain after the end of the page.
	HasMoreAfter bool `json:"has_more_after"`
	// BeforeCursor is the page's start position for backward pagination; nonempty only when HasMoreBefore is true, otherwise omitted during serialization.
	BeforeCursor string `json:"before_cursor,omitempty"`
	// AfterCursor is the page's end position for forward pagination; nonempty only when HasMoreAfter is true, otherwise omitted during serialization.
	AfterCursor string `json:"after_cursor,omitempty"`
}
