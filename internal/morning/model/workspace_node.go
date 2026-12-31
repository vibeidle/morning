package model

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// WorkspaceNode stores ordinary virtual hierarchy and Markdown bytes; tables store their rows separately.
type WorkspaceNode struct {
	// ID survives moves and is never reused after deletion.
	ID base.WorkspaceNodeID `json:"id" gorm:"column:id;type:text;primaryKey;not null"`
	// ParentID is empty only for the host root.
	ParentID base.WorkspaceNodeID `json:"parentID" gorm:"column:parent_id;type:text;not null;uniqueIndex:ux_workspace_sibling,priority:1"`
	// Name is case-sensitive within its parent.
	Name string `json:"name" gorm:"column:name;type:text;not null"`
	// NameDigest bounds the physical uniqueness index for arbitrary UTF-8 names.
	NameDigest string `json:"nameDigest" gorm:"column:name_digest;type:text;not null;uniqueIndex:ux_workspace_sibling,priority:2"`
	// Kind is directory, document, table, or dashboard.
	Kind string `json:"kind" gorm:"column:kind;type:text;not null"`
	// Content is exact UTF-8 Markdown for document or DashboardSpec JSON for dashboard, empty for other kinds.
	Content string `json:"content" gorm:"column:content;type:text;not null"`
	// Description is an optional summary shared across all node kinds (<= 1000 runes, multiline allowed).
	Description string `json:"description" gorm:"column:description;type:text;not null;default:''"`
	// Tags stores normalized deduplicated tag names as a JSON string array (<= 16 tags, each <= 32 runes).
	Tags sqltype.JSON `json:"-" gorm:"column:tags;type:json;not null;default:'[]'"`
	// Revision increases on content or direct child membership changes.
	Revision int64 `json:"revision" gorm:"column:revision;type:bigint;not null"`
	// CreatedAt records host time.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	// UpdatedAt records the last change.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// DecodeWorkspaceTags decodes a node's JSON tags column into a non-nil string slice.
func DecodeWorkspaceTags(raw sqltype.JSON) []string {
	if len(raw.Bytes()) == 0 {
		return []string{}
	}
	var tags []string
	if err := json.Unmarshal(raw.Bytes(), &tags); err != nil || tags == nil {
		return []string{}
	}
	return tags
}

// TableName fixes the physical node table.
func (WorkspaceNode) TableName() string { return "workspace_nodes" }

type WorkspaceNodeMatch struct {
	NodeID      base.WorkspaceNodeID
	ParentID    base.WorkspaceNodeID
	Path        string
	Kind        string
	Name        string
	Description string
	Tags        []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	SizeBytes   *int64
	ItemCount   *int64
}

// WorkspaceNodeQuery filters and pages Library node metadata without reading document bodies.
type WorkspaceNodeQuery struct {
	Kind         string
	NameContains string
	Tags         []string
	Sort         string
	After        base.WorkspaceNodeID
	Limit        int
}

// WorkspaceNodeMetaUpdate updates node description and/or tags without incrementing revision or updated_at.
type WorkspaceNodeMetaUpdate struct {
	Path        string               `json:"path,omitempty"`
	NodeID      base.WorkspaceNodeID `json:"nodeID,omitempty"`
	Description *string              `json:"description,omitempty"`
	Tags        *[]string            `json:"tags,omitempty"`
}

// WorkspaceSummaryCounts reports Library navigation counts excluding directories and legacy dashboards.
type WorkspaceSummaryCounts struct {
	All      int64 `json:"all"`
	Document int64 `json:"document"`
	Table    int64 `json:"table"`
}

// WorkspaceTagCount reports usage count for one tag across Library nodes.
type WorkspaceTagCount struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// WorkspaceSummary carries lightweight navigation counts and tag directory for the Library sidebar.
type WorkspaceSummary struct {
	Counts WorkspaceSummaryCounts `json:"counts"`
	Tags   []WorkspaceTagCount    `json:"tags"`
}

// MarkdownHeading describes one heading entry extracted for doc.read outline mode.
type MarkdownHeading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	Line  int    `json:"line"`
}

// ExtractMarkdownHeadings scans Markdown lines outside fenced code blocks for ATX and Setext headings.
func ExtractMarkdownHeadings(content string) (int, []MarkdownHeading) {
	if content == "" {
		return 0, []MarkdownHeading{}
	}
	rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(rawLines) > 0 && rawLines[len(rawLines)-1] == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	totalLines := len(rawLines)
	headings := []MarkdownHeading{}
	var fenceChar byte
	var fenceLen int
	for i := 0; i < len(rawLines); i++ {
		trimmed := strings.TrimLeft(rawLines[i], " \t")
		if fenceChar != 0 {
			if isClosingFence(trimmed, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if ch, n, ok := parseOpeningFence(trimmed); ok {
			fenceChar = ch
			fenceLen = n
			continue
		}
		if level, text, ok := parseATXHeading(trimmed); ok {
			headings = append(headings, MarkdownHeading{Level: level, Text: text, Line: i + 1})
			continue
		}
		if i+1 < len(rawLines) && strings.TrimSpace(trimmed) != "" {
			nextTrimmed := strings.TrimSpace(rawLines[i+1])
			if level, ok := parseSetextUnderline(nextTrimmed); ok {
				headings = append(headings, MarkdownHeading{Level: level, Text: strings.TrimSpace(trimmed), Line: i + 1})
				i++
			}
		}
	}
	return totalLines, headings
}

func parseOpeningFence(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return 0, 0, false
	}
	ch := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(trimmed string, ch byte, minLen int) bool {
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	return n >= minLen && strings.TrimSpace(trimmed[n:]) == ""
}

func parseATXHeading(trimmed string) (int, string, bool) {
	n := 0
	for n < len(trimmed) && trimmed[n] == '#' && n < 7 {
		n++
	}
	if n == 0 || n > 6 {
		return 0, "", false
	}
	if n < len(trimmed) && trimmed[n] != ' ' && trimmed[n] != '\t' {
		return 0, "", false
	}
	rest := strings.TrimSpace(trimmed[n:])
	rest = strings.TrimRight(rest, " \t")
	if idx := strings.LastIndexAny(rest, " \t"); idx >= 0 {
		suffix := strings.TrimSpace(rest[idx+1:])
		if suffix != "" && strings.Trim(suffix, "#") == "" {
			rest = strings.TrimSpace(rest[:idx])
		}
	} else if rest != "" && strings.Trim(rest, "#") == "" {
		rest = ""
	}
	if rest == "" {
		return 0, "", false
	}
	return n, rest, true
}

func parseSetextUnderline(s string) (int, bool) {
	if len(s) == 0 {
		return 0, false
	}
	if slices.Contains([]byte{'=', '-'}, s[0]) {
		ch := s[0]
		for i := 0; i < len(s); i++ {
			if s[i] != ch {
				return 0, false
			}
		}
		if ch == '=' {
			return 1, true
		}
		return 2, true
	}
	return 0, false
}

// WorkspaceBinding freezes an accepted target's identity and original path; resolution never falls back to that path.
type WorkspaceBinding struct {
	// NodeID is the accepted target identity.
	NodeID base.WorkspaceNodeID `json:"nodeID"`
	// AdmissionPath records where it was accepted.
	AdmissionPath string `json:"admissionPath"`
	// RowID optionally binds a row within the table.
	RowID base.WorkspaceRowID `json:"rowID,omitempty"`
}

// WorkspaceTarget selects a path or a previously accepted binding, never both.
type WorkspaceTarget struct {
	// Path selects a current virtual node.
	Path string `json:"path,omitempty"`
	// Ref uses stable identity and cannot retarget a recreated path.
	Ref *WorkspaceBinding `json:"ref,omitempty"`
}

// WorkspaceParameterError describes caller mistakes at node-binding admission only.
// Unknown and mixed failures retain their original semantics; runtime failures must not use this mapping.
func WorkspaceParameterError(name, kind string, err error) error {
	failure, ok := err.(*WorkspaceError)
	if !ok || (failure.Code != "invalid_field" && failure.Code != "not_found" && failure.Code != "permission_denied") {
		return err
	}
	return errors.ErrInvalidArgument.Wrap(err, "Parameter "+name+": "+failure.Message+". Use an absolute virtual path or ref to an existing writable "+kind+".")
}

// WorkspaceNodeView presents current paths and identity guards without writing storage.
type WorkspaceNodeView struct {
	// Node is the stored business value; HTTP converts it to a public DTO.
	Node WorkspaceNode
	// Path is the current virtual path.
	Path string
	// ETag guards identity and the displayed representation; omitted for documents/dashboards in directory listings.
	ETag string
	// SizeBytes is the UTF-8 byte length of stored content for document and dashboard nodes.
	SizeBytes *int64
	// ItemCount is the direct child count for directories or row count for tables.
	ItemCount *int64
	// Definition contains table metadata, never row contents.
	Links      []WorkspaceLink
	Refs       *WorkspaceRefs
	Definition *TableRead
}

// WorkspaceLink presents one managed or unresolved Markdown link without changing ordinary text.
type WorkspaceLink struct {
	// Input is the href seen at this boundary.
	Input string `json:"input"`
	// Reference is the stable canonical URI, absent for unresolved paths.
	Reference string `json:"reference,omitempty"`
	// Path is the current target path, absent when broken.
	Path string `json:"path,omitempty"`
	// State is resolved, unresolved or broken.
	State string `json:"state"`
}
