package model

// Pagination describes available paging directions and cursors for a list read, without defining resource cursor payloads.
type Pagination struct {
	// HasMoreBefore indicates that records remain before the start of the page.
	HasMoreBefore bool `json:"has_more_before"`
	// HasMoreAfter indicates that records remain after the end of the page.
	HasMoreAfter bool `json:"has_more_after"`
	// BeforeCursor is the page start position for paging backward; nonempty only when HasMoreBefore is true, otherwise omitted during serialization.
	BeforeCursor string `json:"before_cursor,omitempty"`
	// AfterCursor is the page end position for paging forward; nonempty only when HasMoreAfter is true, otherwise omitted during serialization.
	AfterCursor string `json:"after_cursor,omitempty"`
}
