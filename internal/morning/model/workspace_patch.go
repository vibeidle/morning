package model

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// WorkspaceError is a bounded, value-free write failure with caller-visible locations.
type WorkspaceError struct {
	fault                   error
	RejectedBeforeExecution bool `json:"-"`
	// Code identifies the failure without parsing prose.
	Code string `json:"code"`
	// Message describes the required correction.
	Message string `json:"message"`
	// PatchLine is the one-based input line, zero outside patches.
	PatchLine int `json:"patchLine,omitzero"`
	// Column is the one-based Unicode column.
	Column int `json:"column,omitzero"`
	// ChunkIndex identifies the failing chunk within its section.
	ChunkIndex *int `json:"chunkIndex,omitempty"`
	// OperationIndex identifies a table operation.
	OperationIndex *int `json:"operationIndex,omitempty"`
	// FieldPath is a JSON pointer within the input or values.
	FieldPath string `json:"fieldPath,omitempty"`
	Expected  string `json:"expected,omitempty"`
	// CurrentETag allows callers to refresh after conflicts.
	CurrentETag string `json:"currentETag,omitempty"`
	// Candidates locates at most three permitted current-document snippets.
	Candidates     []WorkspacePatchCandidate `json:"candidates,omitempty"`
	RowID          base.WorkspaceRowID       `json:"rowID,omitempty"`
	TableID        base.WorkspaceNodeID      `json:"tableID,omitempty"`
	Hint           string                    `json:"hint,omitempty"`
	FieldID        base.WorkspaceFieldID     `json:"fieldID,omitempty"`
	DefinitionETag string                    `json:"definitionETag,omitempty"`
	Current        jsontext.Value            `json:"current,omitzero"`
	CurrentMissing []base.WorkspaceFieldID   `json:"currentMissing,omitempty"`
	AllowedOps     []string                  `json:"allowedOps,omitempty"`
	ValidOptions   []string                  `json:"validOptions,omitzero"`
	OptionsPage    *TableOptionsPage         `json:"optionsPage,omitempty"`
	Impact         *TableImpact              `json:"impact,omitempty"`
	Layer          string                    `json:"layer,omitempty"`
	Unit           string                    `json:"unit,omitempty"`
	Actual         *int                      `json:"actual,omitempty"`
	Limit          *int                      `json:"limit,omitempty"`

	SubtreeReference *WorkspaceSubtreeReference `json:"subtreeReference,omitempty"`
}

func WorkspaceLimit(layer, unit string, actual, limit int) *WorkspaceError {
	message := fmt.Sprintf("Workspace limit exceeded: %s %s (%d; limit %d)", layer, unit, actual, limit)
	if unit == "bytes" && limit > 0 && limit%(1<<20) == 0 {
		message += fmt.Sprintf("; maximum %d MiB", limit>>20)
	}
	return &WorkspaceError{Code: "limit_exceeded", Message: message, Layer: layer, Unit: unit, Actual: new(actual), Limit: new(limit)}
}

// WorkspacePatchCandidate gives a bounded current-document location, never an automatic fuzzy edit.
type WorkspacePatchCandidate struct {
	// Line is the one-based current document line.
	Line int `json:"line"`
	// Kind is ambiguous_anchor or ambiguous_context.
	Kind string `json:"kind"`
	// Snippet contains at most 20 lines and 2 KiB of UTF-8.
	Snippet string `json:"snippet"`
}

// Error implements error without echoing document or row values.
func (e *WorkspaceError) Error() string { return e.Code + ": " + e.Message }

var ErrTargetMissing = errors.Define("automation.target_missing", errors.NotFound, "An accepted workspace target no longer exists", "Choose an existing target and accept the operation again.")

// WorkspaceFailure constructs a safe business failure.
func WorkspaceFailure(code, message string) *WorkspaceError {
	return &WorkspaceError{Code: code, Message: message}
}

func WorkspaceFault(code, message string, cause error) *WorkspaceError {
	return &WorkspaceError{Code: code, Message: message, fault: cause}
}

func (e *WorkspaceError) PublicDefinition() *errors.Definition {
	switch e.Code {
	case "not_found":
		return errors.ErrNotFound
	case "permission_denied", "binding_required":
		return errors.ErrPermissionDenied
	case "etag_conflict", "cell_conflict", "schema_changed", "force_required", "path_conflict", "idempotency_conflict", "key_conflict", "count_mismatch", "reference_in_use", "cursor_stale", "view_needs_repair", "last_view":
		return errors.ErrConflict
	case "limit_exceeded":
		return errors.ErrContentTooLarge
	default:
		return errors.ErrInvalidArgument
	}
}

func (e *WorkspaceError) ToolError() error {
	if e.fault != nil {
		return e.fault
	}
	return e.PublicDefinition().Wrap(e, e.Message)
}

// WorkspacePath validates an absolute virtual path; it never accesses the OS.
func WorkspacePath(value string) (string, *WorkspaceError) {
	if !utf8.ValidString(value) || !strings.HasPrefix(value, "/") || strings.ContainsAny(value, "\\\x00\r\n") {
		return "", WorkspaceFailure("invalid_field", "Expected an absolute virtual path")
	}
	if value == "/" {
		return value, nil
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(value, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return "", WorkspaceFailure("invalid_field", "Empty or escaping path segments are not allowed")
		}
	}
	return value, nil
}

// WorkspacePatch is the complete parsed request, before storage or authority checks.
type WorkspacePatch struct {
	// RequestID is the caller's UUIDv7 idempotency key.
	RequestID string
	// Atomic is file or patch.
	Atomic string
	// ExplicitAtomic distinguishes the file default from an explicit batch-incompatible request.
	ExplicitAtomic bool `json:"-"`
	// Sections retain input order.
	Sections []WorkspacePatchSection
}

// WorkspacePatchSection is one indivisible node edit.
type WorkspacePatchSection struct {
	// Action is add, update, delete, mkdir, rmdir, or movedir.
	Action string
	// Path is the admission path.
	Path string
	// IfMatch guards existing identity and representation.
	IfMatch string
	// MoveTo is an absent destination, when requested.
	MoveTo string
	// Line locates the section header.
	Line int `json:"-"`
	// Added is the new document for add.
	Added string
	// Chunks are ordered contextual edits.
	Chunks []WorkspacePatchChunk
}

// WorkspacePatchChunk retains exact deletion and contextual input lines.
type WorkspacePatchChunk struct {
	// Anchor is the optional contextual jump line.
	Anchor string
	// Lines contain their space, minus, or plus prefix.
	Lines []string
	// EOF restricts the old region to the document's end.
	EOF bool
	// Line locates the chunk marker.
	Line int `json:"-"`
}

// ParseWorkspacePatch validates the full envelope and static path dependencies without effects.
func ParseWorkspacePatch(raw string) (WorkspacePatch, *WorkspaceError) {
	return parseWorkspacePatch(raw, "file", "")
}

// ParseWorkspaceBatchPatch uses the same grammar with atomic patch semantics imposed by the host transaction.
func ParseWorkspaceBatchPatch(raw, requestID string) (WorkspacePatch, *WorkspaceError) {
	return parseWorkspacePatch(raw, "patch", requestID)
}

// parseWorkspacePatch normalizes protocol line endings independently of the document bytes that a patch retains.
func parseWorkspacePatch(raw, atomic, inherited string) (WorkspacePatch, *WorkspaceError) {
	p := WorkspacePatch{Atomic: atomic}
	fail := func(line int, code, message string) (WorkspacePatch, *WorkspaceError) {
		return p, &WorkspaceError{Code: code, Message: message, PatchLine: line, Column: 1}
	}
	if len(raw) > 1<<20 {
		return p, WorkspaceLimit("patch", "bytes", len(raw), 1<<20)
	}
	if !utf8.ValidString(raw) {
		return fail(1, "invalid_field", "Patch must be UTF-8")
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return fail(1, "invalid_field", "Expected one complete patch envelope")
	}
	id, ok := strings.CutPrefix(lines[1], "*** Request ID: ")
	i := 1
	if ok {
		i++
		if inherited != "" && inherited != id {
			return fail(2, "invalid_field", "Embedded Request ID differs from outer request")
		}
	} else {
		id = inherited
	}
	u, err := uuid.Parse(id)
	if err != nil || u[6]>>4 != 7 || u[8]>>6 != 2 || u.String() != id {
		return fail(2, "invalid_field", "Request ID must be a canonical UUIDv7")
	}
	p.RequestID = id
	if atomic, ok := strings.CutPrefix(lines[i], "*** Atomic: "); ok {
		if atomic != "file" && atomic != "patch" {
			return fail(i+1, "invalid_field", "Atomic must be file or patch")
		}
		p.Atomic, p.ExplicitAtomic = atomic, true
		if inherited != "" && atomic == "file" {
			return fail(i+1, "invalid_field", "An embedded patch must be atomic")
		}
		i++
	}
	totalChunks := 0
	for i < len(lines)-1 {
		s := WorkspacePatchSection{Line: i + 1}
		for _, h := range []struct{ prefix, action string }{{"*** Add File: ", "add"}, {"*** Update File: ", "update"}, {"*** Delete File: ", "delete"}, {"*** Add Directory: ", "mkdir"}, {"*** Move Directory: ", "movedir"}, {"*** Delete Directory: ", "rmdir"}} {
			if v, ok := strings.CutPrefix(lines[i], h.prefix); ok {
				s.Action, s.Path = h.action, v
				break
			}
		}
		if s.Action == "" {
			return fail(i+1, "invalid_field", "Expected a node section header")
		}
		if _, e := WorkspacePath(s.Path); e != nil {
			return fail(i+1, e.Code, e.Message)
		}
		i++
		if s.Action != "add" && s.Action != "mkdir" {
			if i >= len(lines)-1 {
				return fail(i+1, "invalid_field", "If Match is required")
			}
			guard, ok := strings.CutPrefix(lines[i], "*** If Match: ")
			if !ok || guard == "" || strings.ContainsFunc(guard, unicode.IsSpace) {
				return fail(i+1, "invalid_field", "Expected a single If Match token")
			}
			s.IfMatch = guard
			i++
		}
		if (s.Action == "update" || s.Action == "movedir") && i < len(lines)-1 {
			if dest, ok := strings.CutPrefix(lines[i], "*** Move to: "); ok {
				if _, e := WorkspacePath(dest); e != nil {
					return fail(i+1, e.Code, e.Message)
				}
				if dest == s.Path || strings.HasPrefix(dest, s.Path+"/") {
					return fail(i+1, "invalid_field", "A move cannot create an ancestor cycle")
				}
				s.MoveTo = dest
				i++
			}
		}
		if s.Action == "movedir" && s.MoveTo == "" {
			return fail(i+1, "invalid_field", "Move Directory requires Move to")
		}
		if s.Action == "add" {
			var added strings.Builder
			for i < len(lines)-1 && strings.HasPrefix(lines[i], "+") {
				added.WriteString(lines[i][1:])
				added.WriteByte('\n')
				i++
			}
			s.Added = added.String()
		}
		if s.Action == "update" {
			for i < len(lines)-1 && (lines[i] == "@@" || strings.HasPrefix(lines[i], "@@ ")) {
				c := WorkspacePatchChunk{Line: i + 1}
				if lines[i] != "@@" {
					c.Anchor = strings.TrimPrefix(lines[i], "@@ ")
				}
				i++
				for i < len(lines)-1 && len(lines[i]) > 0 && strings.ContainsRune(" +-", rune(lines[i][0])) && !strings.HasPrefix(lines[i], "***") {
					c.Lines = append(c.Lines, lines[i])
					i++
				}
				if i < len(lines)-1 && lines[i] == "*** End of File" {
					c.EOF = true
					i++
				}
				if len(c.Lines) == 0 {
					return fail(c.Line, "invalid_field", "A chunk must contain lines")
				}
				s.Chunks = append(s.Chunks, c)
				totalChunks++
			}
			if len(s.Chunks) == 0 && s.MoveTo == "" {
				return fail(s.Line, "invalid_field", "Update requires chunks or Move to")
			}
		}
		p.Sections = append(p.Sections, s)
		if len(p.Sections) > 100 {
			return p, WorkspaceLimit("patch", "sections", len(p.Sections), 100)
		}
		if totalChunks > 1000 {
			return p, WorkspaceLimit("patch", "chunks", totalChunks, 1000)
		}
	}
	if len(p.Sections) == 0 {
		return fail(3, "invalid_field", "Patch requires a section")
	}
	for a, s := range p.Sections {
		for b := a + 1; b < len(p.Sections); b++ {
			other := p.Sections[b]
			if s.Path == other.Path || s.MoveTo != "" && (s.MoveTo == other.Path || s.MoveTo == other.MoveTo) || other.MoveTo == s.Path {
				return fail(other.Line, "invalid_field", "Overlapping node transformations are not allowed")
			}
			for _, x := range []string{s.Path, s.MoveTo} {
				for _, y := range []string{other.Path, other.MoveTo} {
					if x == "" || y == "" || !(strings.HasPrefix(x, y+"/") || strings.HasPrefix(y, x+"/")) {
						continue
					}
					if s.MoveTo != "" || other.MoveTo != "" {
						return fail(other.Line, "invalid_field", "Overlapping directory moves are not allowed")
					}
					if p.Atomic != "patch" {
						return fail(other.Line, "requires_atomic_patch", "Dependent node sections require Atomic:patch")
					}
				}
			}
		}
	}
	return p, nil
}

type workspaceLine struct{ text, ending string }

func workspaceLines(body string) []workspaceLine {
	out := []workspaceLine{}
	for len(body) > 0 {
		i := strings.IndexAny(body, "\r\n")
		if i < 0 {
			out = append(out, workspaceLine{text: body})
			break
		}
		n := 1
		if body[i] == '\r' && i+1 < len(body) && body[i+1] == '\n' {
			n = 2
		}
		out = append(out, workspaceLine{body[:i], body[i : i+n]})
		body = body[i+n:]
	}
	return out
}

func workspaceContext(value string, level int) string {
	if level == 1 {
		return strings.TrimRightFunc(value, unicode.IsSpace)
	}
	if level >= 2 {
		value = strings.TrimSpace(value)
	}
	if level == 3 {
		value = strings.Map(func(r rune) rune {
			switch {
			case r >= 0x2010 && r <= 0x2015 || r == 0x2212:
				return '-'
			case r >= 0x2018 && r <= 0x201b:
				return '\''
			case r >= 0x201c && r <= 0x201f:
				return '"'
			case r == 0xa0 || r >= 0x2002 && r <= 0x200a || r == 0x202f || r == 0x205f || r == 0x3000:
				return ' '
			}
			return r
		}, value)
	}
	return value
}

// WorkspacePatchEdit is the prospective whole-document edit; failed chunks return no content.
type WorkspacePatchEdit struct {
	// Content preserves untouched and contextual bytes.
	Content string
	// MatchLevel is the weakest context level used by the successful section.
	MatchLevel string
	// Added counts inserted lines.
	Added int
	// Deleted counts removed lines.
	Deleted int
	// Ranges reports changed old and new line locations.
	Ranges []WorkspaceChangedRange
}

// WorkspaceChangedRange locates the affected lines in a document.
type WorkspaceChangedRange struct {
	// OldStart is the first old line, one-based.
	OldStart int `json:"oldStart"`
	// OldCount counts consumed old lines.
	OldCount int `json:"oldCount"`
	// NewStart is the first resulting line, one-based.
	NewStart int `json:"newStart"`
	// NewCount counts resulting lines.
	NewCount int `json:"newCount"`
}

// Apply computes all chunks before returning any edited content; storage commits only the whole section.
func (s WorkspacePatchSection) Apply(body string) (WorkspacePatchEdit, *WorkspaceError) {
	lines := workspaceLines(body)
	ending := "\n"
	for _, l := range lines {
		if l.ending != "" {
			ending = l.ending
			break
		}
	}
	final := len(lines) > 0 && lines[len(lines)-1].ending != ""
	out := WorkspacePatchEdit{MatchLevel: "exact"}
	cursor, weakest := 0, 0
	for ci, c := range s.Chunks {
		var diagnostics []WorkspacePatchCandidate
		fail := func(code, message string) (WorkspacePatchEdit, *WorkspaceError) {
			return WorkspacePatchEdit{}, &WorkspaceError{Code: code, Message: message, PatchLine: c.Line, Column: 1, ChunkIndex: new(ci), Candidates: diagnostics}
		}
		old := []string{}
		for _, l := range c.Lines {
			if l[0] != '+' {
				old = append(old, l)
			}
		}
		if len(old) == 0 && !c.EOF && len(lines) > 0 {
			return fail("context_required", "Insertion requires context or End of File")
		}
		found, used := -1, 0
		for level := range 4 {
			start := cursor
			if c.Anchor != "" {
				anchors := []int{}
				for at := cursor; at < len(lines); at++ {
					if workspaceContext(lines[at].text, level) == workspaceContext(c.Anchor, level) {
						anchors = append(anchors, at)
					}
				}
				if len(anchors) > 1 {
					diagnostics = workspaceCandidates(lines, anchors, "ambiguous_anchor")
					return fail("ambiguous_context", "Context anchor is ambiguous at the first matching level")
				}
				if len(anchors) == 0 {
					continue
				}
				start = anchors[0] + 1
			}
			candidates := []int{}
			for at := start; at+len(old) <= len(lines); at++ {
				if c.EOF && at+len(old) != len(lines) {
					continue
				}
				match := true
				for j, l := range old {
					actual := lines[at+j].text
					if l[0] == '-' {
						match = actual == l[1:]
					} else {
						match = workspaceContext(actual, level) == workspaceContext(l[1:], level)
					}
					if !match {
						break
					}
				}
				if match {
					candidates = append(candidates, at)
				}
			}
			if len(candidates) > 1 {
				diagnostics = workspaceCandidates(lines, candidates, "ambiguous_context")
				return fail("ambiguous_context", "Old context is ambiguous at the first matching level")
			}
			if len(candidates) == 1 {
				found, used = candidates[0], level
				break
			}
		}
		if found < 0 {
			return fail("context_not_found", "Old context does not match; read the current document")
		}
		weakest = max(weakest, used)
		replacement := []workspaceLine{}
		consumed := found
		for _, l := range c.Lines {
			switch l[0] {
			case ' ':
				replacement = append(replacement, lines[consumed])
				consumed++
			case '-':
				consumed++
				out.Deleted++
			case '+':
				replacement = append(replacement, workspaceLine{l[1:], ending})
				out.Added++
			}
		}
		out.Ranges = append(out.Ranges, WorkspaceChangedRange{OldStart: found + 1, OldCount: len(old), NewStart: found + 1, NewCount: len(replacement)})
		next := make([]workspaceLine, 0, len(lines)-len(old)+len(replacement))
		next = append(next, lines[:found]...)
		next = append(next, replacement...)
		next = append(next, lines[consumed:]...)
		lines = next
		cursor = found + len(replacement)
	}
	var result strings.Builder
	for i, l := range lines {
		result.WriteString(l.text)
		if i == len(lines)-1 && !final {
			continue
		}
		if l.ending == "" {
			result.WriteString(ending)
		} else {
			result.WriteString(l.ending)
		}
	}
	if result.Len() > 4<<20 {
		return WorkspacePatchEdit{}, WorkspaceLimit("document", "bytes", result.Len(), 4<<20)
	}
	out.Content = result.String()
	out.MatchLevel = []string{"exact", "trim_end", "trim", "normalized"}[weakest]
	return out, nil
}

func workspaceCandidates(lines []workspaceLine, positions []int, kind string) []WorkspacePatchCandidate {
	out := []WorkspacePatchCandidate{}
	for _, at := range positions[:min(3, len(positions))] {
		var text strings.Builder
		for i := at; i < min(at+20, len(lines)); i++ {
			text.WriteString(lines[i].text)
			text.WriteString(lines[i].ending)
			if text.Len() >= 2<<10 {
				break
			}
		}
		snippet := text.String()
		if len(snippet) > 2<<10 {
			snippet = snippet[:2<<10]
			for !utf8.ValidString(snippet) {
				snippet = snippet[:len(snippet)-1]
			}
		}
		out = append(out, WorkspacePatchCandidate{Line: at + 1, Kind: kind, Snippet: snippet})
	}
	return out
}
