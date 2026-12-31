package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"uuid"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Library owns authorized business storage, shared with direct HTTP routes.
type Library interface {
	tableTools
	Search(context.Context, model.ContentSearch) (model.ContentSearchResult, error)
	Read(context.Context, model.LibraryTarget) (model.LibraryNodeView, error)
	List(context.Context, model.LibraryTarget, string, int) ([]model.LibraryNodeView, error)
	Backlinks(context.Context, model.LibraryBacklinksInput) (model.LibraryBacklinksPage, error)
	UpdateNodeMeta(context.Context, model.LibraryNodeMetaUpdate) (model.LibraryNodeView, error)
	ApplyPatch(context.Context, string) (model.LibraryWriteResult, error)
	FindNodes(context.Context, string, int) ([]model.LibraryNodeMatch, error)
	FindNodesQuery(context.Context, model.LibraryNodeQuery) ([]model.LibraryNodeMatch, error)
	DeleteSubtree(context.Context, model.LibrarySubtreeDelete, string) (*model.LibrarySubtreePreview, model.LibraryWriteResult, error)
	WriteFile(context.Context, model.LibraryFileWrite) (model.LibraryWriteResult, error)
	EditDocument(context.Context, model.LibraryDocumentEdit) (model.LibraryWriteResult, error)
	Move(context.Context, model.LibraryMove) (model.LibraryWriteResult, error)
	Receipt(context.Context, string) (model.LibraryWriteResult, error)
}

func libraryContext(ctx context.Context, a Access) context.Context {
	if entry := agent.EntryIDFrom(ctx); entry != "" && model.ToolCallerFrom(ctx).Kind == "agent_run" {
		ctx = model.WithToolCaller(ctx, "agent_entry", string(entry))
		if model.DefaultRequestIDFrom(ctx) == "" {
			ctx = model.WithDefaultRequestID(ctx, model.DeriveRequestID(model.RequestOrigin{EntryID: string(entry), ToolCallID: agent.ToolCallIDFrom(ctx)}, 0))
		}
	}
	return auth.WithPrincipal(ctx, a.principal)
}

func libraryEntry[T any](accounts Accounts, definition agenttool.ToolDefinition, invoke func(context.Context, Access, T) (any, error)) agenttool.Entry {
	return entry(accounts, definition, func(ctx context.Context, a Access, in T) (any, error) {
		if definition.ReadOnly {
			if !a.principal.CanReadLibrary() {
				return nil, errors.ErrPermissionDenied
			}
		} else if !a.principal.IsAdmin() {
			return nil, errors.ErrPermissionDenied
		}
		value, err := invoke(ctx, a, in)
		_, attempted := value.(partialResult)
		return value, libraryToolError(err, attempted)
	})
}

func libraryToolError(err error, attempted bool) error {
	failure, ok := model.LibraryPublicError(err).(*model.LibraryError)
	if !ok {
		return err
	}
	err = failure.ToolError()
	if attempted && !failure.RejectedBeforeExecution {
		return err
	}
	return agenttool.Correctable(err)
}

func validateLibraryPath(value string) error {
	if value == "" {
		return nil
	}
	if _, failure := model.LibraryPath(value); failure != nil {
		return failure
	}
	return nil
}

func validateLibraryTarget(path string, ref *model.LibraryBinding) error {
	if err := validateLibraryPath(path); err != nil {
		return err
	}
	if ref != nil {
		return validateLibraryPath(ref.AdmissionPath)
	}
	return nil
}

// docTarget is the shared document location: a path, or a stable ref accepted by an earlier binding.
type docTarget struct {
	Path string                `json:"path"`
	Ref  *model.LibraryBinding `json:"ref,omitempty"`
}

const docTargetProperties = `"path":{"type":"string"},"ref":{"type":"object"}`

// LibraryEntries registers the doc domain and the table domain; no per-table tool is created.
func LibraryEntries(accounts Accounts, w Library) []agenttool.Entry {
	edit := builtin("doc.edit", "Update document text", "Replace exact text or append/prepend content in one Markdown document located by path or ref. Each edit's oldText must occur exactly once unless replaceAll is true; edits apply in order and are mutually exclusive with append/prepend. Pass the ETag from doc.read as ifMatch to refuse a stale edit. Returns the new etag and the requestID of the save.", false, false, 15, docEditSchema, "edit", "replace", "modify", "document", "markdown", "append")
	entries := []agenttool.Entry{
		libraryEntry(accounts, builtin("doc.read", "Read document", "Read a Markdown document or a bounded table description by path or ref. Optional mode=outline returns metadata, totalLines, and headings without content; startLine/endLine (1-based, inclusive) return only that line range with totalLines. Never starts execution or creates missing objects. Reuse the returned ETag for writes.", true, false, 15, object(docTargetProperties+`,"mode":`+enum("full", "outline")+`,"startLine":{"type":"integer","minimum":1},"endLine":{"type":"integer","minimum":1}`), "open", "view", "file", "markdown", "note", "outline"), func(ctx context.Context, a Access, in struct {
			docTarget
			Mode      string `json:"mode"`
			StartLine int    `json:"startLine"`
			EndLine   int    `json:"endLine"`
		}) (any, error) {
			ctx = libraryContext(ctx, a)
			if err := validateLibraryTarget(in.Path, in.Ref); err != nil {
				return nil, err
			}
			if in.Mode != "" && in.Mode != "full" && in.Mode != "outline" {
				return nil, model.LibraryFailure("invalid_field", "Expected full or outline for mode")
			}
			v, e := w.Read(ctx, model.LibraryTarget{Path: in.Path, Ref: in.Ref})
			if e != nil {
				return nil, e
			}
			out := libraryNodeOutput(v)
			if in.Mode == "outline" {
				if out.Content != nil {
					totalLines, headings := model.ExtractMarkdownHeadings(*out.Content)
					if headings == nil {
						headings = []model.MarkdownHeading{}
					}
					out.TotalLines = new(totalLines)
					out.Headings = new(headings)
					out.Content = nil
					out.Links = nil
					out.Refs = nil
				}
				return out, nil
			}
			if (in.StartLine > 0 || in.EndLine > 0) && out.Content != nil {
				lines := strings.SplitAfter(*out.Content, "\n")
				out.TotalLines = new(len(lines))
				first, last := max(in.StartLine, 1), in.EndLine
				if last == 0 || last > len(lines) {
					last = len(lines)
				}
				if first > last+1 {
					first = last + 1
				}
				out.Content = new(strings.Join(lines[first-1:last], ""))
			}
			return out, nil
		}),
		libraryEntry(accounts, builtin("doc.list", "List documents", "List direct children of a directory (at most 100; cursor is the last returned name), or with query/kind/tags find matching nodes anywhere (cursor is the last returned id). Returns description, tags, updatedAt, sizeBytes, and itemCount. Document entries omit etag; call doc.read to obtain etag before writing or editing a document. Missing folders fail without creating storage.", true, false, 15, object(docTargetProperties+`,"query":{"type":"string"},"kind":`+enum("directory", "document", "table", "dashboard")+`,"tags":`+strList+`,`+page), "browse", "folder", "directory", "files", "find", "tags"), func(ctx context.Context, a Access, in struct {
			docTarget
			Query  string   `json:"query"`
			Kind   string   `json:"kind"`
			Tags   []string `json:"tags"`
			Cursor string   `json:"cursor"`
			Limit  int      `json:"limit"`
		}) (any, error) {
			ctx = libraryContext(ctx, a)
			if in.Query != "" || in.Kind != "" || len(in.Tags) > 0 {
				defaultLimit := 20
				if in.Query == "" {
					defaultLimit = 100
				}
				rows, e := w.FindNodesQuery(ctx, model.LibraryNodeQuery{
					Kind:         in.Kind,
					NameContains: in.Query,
					Tags:         in.Tags,
					After:        base.LibraryNodeID(in.Cursor),
					Limit:        min(cmp.Or(in.Limit, defaultLimit), 200),
				})
				if e != nil {
					return nil, e
				}
				out := make([]libraryNodeView, 0, len(rows))
				for _, row := range rows {
					rowTags := row.Tags
					if rowTags == nil {
						rowTags = []string{}
					}
					out = append(out, libraryNodeView{
						ID:          string(row.NodeID),
						Path:        row.Path,
						Kind:        row.Kind,
						Description: row.Description,
						Tags:        rowTags,
						UpdatedAt:   row.UpdatedAt,
						SizeBytes:   row.SizeBytes,
						ItemCount:   row.ItemCount,
					})
				}
				return out, nil
			}
			listPath := in.Path
			if len(listPath) > 1 {
				listPath = strings.TrimSuffix(listPath, "/")
			}
			if err := validateLibraryTarget(listPath, in.Ref); err != nil {
				return nil, err
			}
			rows, e := w.List(ctx, model.LibraryTarget{Path: listPath, Ref: in.Ref}, in.Cursor, min(in.Limit, 100))
			if e != nil {
				return nil, e
			}
			out := make([]libraryNodeView, 0, len(rows))
			for _, row := range rows {
				item := libraryNodeOutput(row)
				item.Content = nil
				out = append(out, item)
			}
			return out, nil
		}),
		libraryEntry(accounts, builtin("doc.search", "Search library content", "Full-text content search across Library documents, dashboards, table rows and descriptions, and authorized tool and plugin documentation. All terms must match the same object. Narrow with kinds, path, or table plus a typed filter. Returns snippets and references, never source messages; use message.read for Channel history. Corpus changes invalidate cursors.", true, false, 15, object(`"q":{"type":"string","maxLength":4096},"kinds":{"type":"array","items":`+enum("document", "dashboard", "row", "table", "catalog", "plugin")+`},"path":{"type":"string"},"table":{"type":"object"},"filter":{"type":"object"},`+page, "q"), "find", "lookup", "fulltext", "library", "notes"), func(ctx context.Context, a Access, in struct {
			Q      string               `json:"q"`
			Kinds  []string             `json:"kinds"`
			Path   string               `json:"path"`
			Table  *model.LibraryTarget `json:"table"`
			Filter jsontext.Value       `json:"filter,omitzero"`
			Cursor string               `json:"cursor"`
			Limit  int                  `json:"limit"`
		}) (any, error) {
			if err := validateLibraryPath(in.Path); err != nil {
				return nil, err
			}
			if in.Table != nil {
				if err := validateLibraryTarget(in.Table.Path, in.Table.Ref); err != nil {
					return nil, err
				}
			}
			return w.Search(libraryContext(ctx, a), model.ContentSearch{Query: in.Q, Kinds: in.Kinds, Path: in.Path, Table: in.Table, Filter: in.Filter, After: in.Cursor, Limit: in.Limit})
		}),
		libraryEntry(accounts, builtin("doc.backlinks", "List incoming library backlinks", "List Library-internal documents, table descriptions, and table rows that reference a document/table node, specific table row, or managed file. Supply either targetKind+targetID (+targetRowID when targetKind=row) or one of nodeID, path, or ref. Excludes code blocks, self-references, and chat messages.", true, false, 15, object(docTargetProperties+`,"nodeID":{"type":"string"},"targetKind":`+enum("node", "row", "file")+`,"targetID":{"type":"string"},"targetRowID":{"type":"string"},"after":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":100}`), "backlinks", "references", "links", "graph", "incoming"), func(ctx context.Context, a Access, in struct {
			docTarget
			NodeID      string `json:"nodeID"`
			TargetKind  string `json:"targetKind"`
			TargetID    string `json:"targetID"`
			TargetRowID string `json:"targetRowID"`
			After       string `json:"after"`
			Limit       int    `json:"limit"`
		}) (any, error) {
			ctx = libraryContext(ctx, a)
			if err := validateLibraryTarget(in.Path, in.Ref); err != nil {
				return nil, err
			}
			hasExplicit := in.TargetKind != "" || in.TargetID != "" || in.TargetRowID != ""
			shorthandCount := 0
			if in.NodeID != "" {
				shorthandCount++
			}
			if in.Path != "" {
				shorthandCount++
			}
			if in.Ref != nil {
				shorthandCount++
			}
			if hasExplicit && shorthandCount > 0 {
				return nil, model.LibraryFailure("invalid_field", "Supply either targetKind+targetID or one of nodeID, path, or ref")
			}
			if shorthandCount > 1 {
				return nil, model.LibraryFailure("invalid_field", "Supply only one of nodeID, path, or ref")
			}
			req := model.LibraryBacklinksInput{
				TargetKind:  in.TargetKind,
				TargetID:    in.TargetID,
				TargetRowID: base.LibraryRowID(in.TargetRowID),
				Limit:       in.Limit,
				After:       in.After,
			}
			switch {
			case in.NodeID != "":
				req.TargetKind = "node"
				req.TargetID = in.NodeID
			case in.Ref != nil && in.Ref.RowID != "":
				req.TargetKind = "row"
				req.TargetID = string(in.Ref.NodeID)
				req.TargetRowID = in.Ref.RowID
			case in.Path != "" || in.Ref != nil:
				v, err := w.Read(ctx, model.LibraryTarget{Path: in.Path, Ref: in.Ref})
				if err != nil {
					return nil, err
				}
				req.TargetKind = "node"
				req.TargetID = string(v.Node.ID)
			}
			return w.Backlinks(ctx, req)
		}),
		libraryEntry(accounts, builtin("doc.write", "Save document", "Create a Library document (omit ifMatch; missing parent directories are created automatically; an existing document is never overwritten) or replace one whole document with the ETag from doc.read as ifMatch. mkdir:true creates an empty directory instead. The host derives the requestID; pass one only to retry a known write.", false, false, 15, object(docTargetProperties+`,"content":{"type":"string"},"mkdir":{"type":"boolean"},"ifMatch":{"type":"string"},"requestID":{"type":"string"}`), "create", "new", "save", "overwrite", "folder"), func(ctx context.Context, a Access, in struct {
			docTarget
			Content   *string `json:"content"`
			Mkdir     bool    `json:"mkdir"`
			IfMatch   string  `json:"ifMatch"`
			RequestID string  `json:"requestID"`
		}) (any, error) {
			ctx = libraryContext(ctx, a)
			if in.Mkdir {
				if in.Content != nil || in.IfMatch != "" || in.Ref != nil {
					return nil, model.LibraryFailure("invalid_field", "mkdir takes only a path")
				}
				if _, failure := model.LibraryPath(in.Path); failure != nil {
					return nil, failure
				}
				if e := singleLine(in.Path); e != nil {
					return nil, e
				}
				r, e := applySections(ctx, w, in.RequestID, "*** Add Directory: "+in.Path)
				return libraryWriteResult(ctx, r, e)
			}
			if in.Content == nil {
				return nil, model.LibraryFailure("invalid_field", "Supply content or mkdir")
			}
			if err := validateLibraryTarget(in.Path, in.Ref); err != nil {
				return nil, err
			}
			write := model.LibraryFileWrite{RequestID: in.RequestID, Path: in.Path, Ref: in.Ref, Content: *in.Content, IfMatch: in.IfMatch}
			if in.IfMatch == "" {
				write.IfNoneMatch = "*"
			}
			r, e := w.WriteFile(ctx, write)
			return libraryWriteResult(ctx, r, e)
		}),
		{Definition: edit, Execute: func(ctx context.Context, resolved agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
			agenttool.PreWrite(ctx)
			a, e := authorize(ctx, accounts, false)
			if e != nil {
				return "", e
			}
			if !a.principal.IsAdmin() {
				return "", errors.ErrPermissionDenied
			}
			var in model.LibraryDocumentEdit
			if e := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); e != nil {
				return "", errors.ErrInvalidArgument.Wrap(e, "Invalid doc.edit arguments")
			}
			ctx = libraryContext(ctx, a)
			out, e := docEdit(ctx, w, in, resolved.InputSchema)
			if e != nil {
				return "", e
			}
			encoded, e := json.Marshal(out)
			return string(encoded), e
		}},
		libraryEntry(accounts, builtin("doc.manage", "Move, update or delete document", "op move relocates a document, directory or table to an absent destination beneath an existing directory, keeping identity and references. op meta updates description and/or tags without changing revision or updatedAt. op delete removes a document or empty directory guarded by ifMatch from doc.read; with recursive:true it removes a whole directory subtree: call it first without ifMatch to preview the count and subtree ETag, then again with that ETag. Delete tables with table.create op drop.", false, false, 15, object(`"op":`+enum("move", "delete", "meta")+`,`+docTargetProperties+`,"destination":{"type":"string"},"description":{"type":"string"},"tags":`+strList+`,"recursive":{"type":"boolean"},"ifMatch":{"type":"string"},"requestID":{"type":"string"}`, "op"), "rename", "relocate", "remove", "trash", "folder", "meta", "tags"), func(ctx context.Context, a Access, in struct {
			docTarget
			Op          string    `json:"op"`
			Destination string    `json:"destination"`
			Description *string   `json:"description"`
			Tags        *[]string `json:"tags"`
			Recursive   bool      `json:"recursive"`
			IfMatch     string    `json:"ifMatch"`
			RequestID   string    `json:"requestID"`
		}) (any, error) {
			ctx = libraryContext(ctx, a)
			if err := validateLibraryTarget(in.Path, in.Ref); err != nil {
				return nil, err
			}
			target := model.LibraryTarget{Path: in.Path, Ref: in.Ref}
			switch in.Op {
			case "move":
				if in.Recursive {
					return nil, model.LibraryFailure("invalid_field", "recursive applies to delete")
				}
				if _, failure := model.LibraryPath(in.Destination); failure != nil {
					return nil, failure
				}
				r, e := w.Move(ctx, model.LibraryMove{RequestID: in.RequestID, Path: target.Path, Ref: target.Ref, IfMatch: in.IfMatch, Destination: in.Destination})
				return libraryWriteResult(ctx, r, e)
			case "meta":
				var nodeID base.LibraryNodeID
				if target.Ref != nil {
					nodeID = target.Ref.NodeID
				}
				v, e := w.UpdateNodeMeta(ctx, model.LibraryNodeMetaUpdate{
					Path:        target.Path,
					NodeID:      nodeID,
					Description: in.Description,
					Tags:        in.Tags,
				})
				if e != nil {
					return nil, e
				}
				out := libraryNodeOutput(v)
				out.Content = nil
				out.Links = nil
				out.Refs = nil
				return out, nil
			case "delete":
				return docDelete(ctx, w, target, in.Recursive, in.IfMatch, in.RequestID)
			}
			return nil, invalidOp(in.Op)
		}),
	}
	all := append(entries, tableEntries(accounts, w)...)
	for i := range all {
		if !all[i].Definition.ReadOnly {
			all[i] = withAtomicLock(all[i], w)
		}
	}
	return all
}

// docDelete removes one document or empty directory through the patch transaction, or a whole subtree after its preview.
func docDelete(ctx context.Context, w Library, target model.LibraryTarget, recursive bool, ifMatch, requestID string) (any, error) {
	node, err := w.Read(ctx, target)
	if err != nil {
		return nil, err
	}
	if recursive {
		if node.Node.Kind != "directory" {
			return nil, model.LibraryFailure("invalid_field", "recursive delete requires a directory")
		}
		preview, r, err := w.DeleteSubtree(ctx, model.LibrarySubtreeDelete{NodeID: node.Node.ID, ExpectedPath: node.Path, IfMatch: ifMatch, Preview: ifMatch == ""}, requestID)
		if ifMatch == "" {
			if err != nil {
				return nil, err
			}
			return map[string]any{"preview": true, "path": preview.Path, "etag": preview.ETag, "count": preview.Count, "samples": preview.Samples, "blocker": preview.Blocker}, nil
		}
		return libraryWriteResult(ctx, r, err)
	}
	if ifMatch == "" {
		return nil, model.LibraryFailure("invalid_field", "Deletion requires the ETag from doc.read as ifMatch")
	}
	header := "*** Delete File: "
	switch node.Node.Kind {
	case "directory":
		header = "*** Delete Directory: "
	case "table":
		return nil, model.LibraryFailure("invalid_field", "Delete a table with table.create op drop")
	}
	if err := singleLine(node.Path, ifMatch); err != nil {
		return nil, err
	}
	r, err := applySections(ctx, w, requestID, header+node.Path+"\n*** If Match: "+ifMatch)
	return libraryWriteResult(ctx, r, err)
}

// singleLine keeps caller values from adding patch sections.
func singleLine(values ...string) error {
	for _, value := range values {
		if strings.ContainsAny(value, "\r\n") {
			return model.LibraryFailure("invalid_field", "Paths and guards are single lines")
		}
	}
	return nil
}

// applySections commits node sections through the shared patch transaction under the call's request ID.
func applySections(ctx context.Context, w Library, requestID, sections string) (model.LibraryWriteResult, error) {
	id := cmp.Or(requestID, model.DefaultRequestIDFrom(ctx), uuid.NewV7().String())
	if err := singleLine(id); err != nil {
		return model.LibraryWriteResult{}, err
	}
	return w.ApplyPatch(ctx, "*** Begin Patch\n*** Request ID: "+id+"\n"+sections+"\n*** End Patch\n")
}

func libraryWriteResult(ctx context.Context, r model.LibraryWriteResult, err error) (any, error) {
	markLibraryWriteReceipt(ctx, r)
	if err != nil && r.RequestID != "" {
		return partialResult{Value: r}, err
	}
	return r, err
}

func markLibraryWriteReceipt(ctx context.Context, receipt model.LibraryWriteResult) {
	receiptBytes, _ := ctx.Value(receiptBytesKey{}).(*int)
	if receiptBytes == nil || !receipt.Persisted {
		return
	}
	receipt.Items = slices.Clone(receipt.Items)
	for index := range receipt.Items {
		item := &receipt.Items[index]
		item.Values, item.Old, item.NormalizedLinks, item.Ranges = nil, nil, nil, nil
		item.Error = withoutCandidates(item.Error)
	}
	receipt.Error = withoutCandidates(receipt.Error)
	if encoded, err := json.Marshal(receipt); err == nil && len(encoded) <= model.MaxLibraryReceiptBytes {
		*receiptBytes = len(encoded)
	}
}

func withoutCandidates(failure *model.LibraryError) *model.LibraryError {
	if failure == nil || len(failure.Candidates) == 0 && len(failure.Current) == 0 {
		return failure
	}
	metadata := *failure
	metadata.Candidates, metadata.Current = nil, nil
	return &metadata
}

const docEditSchema = `{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string","minLength":1},"ref":{"type":"object"},"edits":{"type":"array","minItems":1,"maxItems":50,"items":{"type":"object","required":["oldText","newText"],"additionalProperties":false,"properties":{"oldText":{"type":"string","minLength":1},"newText":{"type":"string"},"replaceAll":{"type":"boolean"}}}},"append":{"type":"string"},"prepend":{"type":"string"},"ifMatch":{"type":"string"},"requestID":{"type":"string"}}}`

type docEditResult struct {
	RequestID    string `json:"requestID"`
	Status       string `json:"status"`
	Path         string `json:"path"`
	ETag         string `json:"etag"`
	Replacements int    `json:"replacements"`
}

// docEdit saves through the receipt transaction; a recorded failure committed nothing, so the model may correct it
// and, for an argument or missing-target failure, sees the compact schema.
func docEdit(ctx context.Context, w Library, in model.LibraryDocumentEdit, schema []byte) (docEditResult, error) {
	if err := validateLibraryTarget(in.Path, in.Ref); err != nil {
		return docEditResult{}, libraryToolError(err, false)
	}
	agenttool.MarkWriteStarted(ctx)
	r, err := w.EditDocument(ctx, in)
	markLibraryWriteReceipt(ctx, r)
	if err != nil {
		return docEditResult{}, libraryToolError(err, r.RequestID != "")
	}
	if r.Error != nil && r.Committed != nil && !*r.Committed {
		if hinted := agenttool.PreWriteFailure(r.Error.ToolError(), schema); agenttool.IsCorrectable(hinted) {
			return docEditResult{}, hinted
		}
		return docEditResult{}, agenttool.Correctable(r.Error.ToolError())
	}
	out := docEditResult{RequestID: r.RequestID, Status: r.Status, Path: in.Path}
	for _, item := range r.Items {
		out.Path = cmp.Or(item.Path, out.Path)
		out.ETag = cmp.Or(item.ETag, out.ETag)
		if item.Count != nil {
			out.Replacements += *item.Count
		}
	}
	return out, nil
}
