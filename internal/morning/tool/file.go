package tool

import (
	"context"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// maxFileTextBytes bounds the text a file.read returns inline.
const maxFileTextBytes = 64 << 10

// Files is the managed file service shared with the HTTP file pages.
type Files interface {
	Get(context.Context, base.FileID) (*model.File, error)
	List(context.Context, model.FileFilter, model.Page) ([]model.File, int64, error)
	Upload(context.Context, *model.File, io.Reader) (*model.File, error)
	UploadByURL(context.Context, *model.File, string) (*model.File, error)
	Delete(context.Context, base.FileID) error
	OpenLocal(context.Context, *model.File) (*os.File, error)
}

type fileInput struct {
	Op      string      `json:"op"`
	FileID  base.FileID `json:"fileID"`
	Keyword string      `json:"keyword"`
	Kind    string      `json:"kind"`
	Name    string      `json:"name"`
	Content *string     `json:"content"`
	URL     string      `json:"url"`
	Cursor  string      `json:"cursor"`
	Limit   int         `json:"limit"`
}

type fileView struct {
	ID        base.FileID    `json:"id"`
	Ref       string         `json:"ref"`
	ChannelID base.ChannelID `json:"channelID,omitempty"`
	Name      string         `json:"name"`
	Ext       string         `json:"ext"`
	Size      int64          `json:"size"`
	MimeType  string         `json:"mimeType"`
	Status    string         `json:"status"`
	StorageID string         `json:"storageID,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
	// Text is the bounded inline content of a text file, present only on file.read.
	Text string `json:"text,omitempty"`
	// Truncated marks Text cut at the inline limit.
	Truncated bool `json:"truncated,omitzero"`
}

func fileValue(f *model.File) fileView {
	return fileView{ID: f.ID, Ref: "media://" + string(f.ID), ChannelID: f.ChannelID, Name: f.Name, Ext: f.Ext, Size: f.Size, MimeType: f.MimeType, Status: model.FileStatusLabel(f.Status), StorageID: f.PrimaryStorageID, CreatedAt: f.CreatedAt.Local()}
}

// textMime reports media types whose bytes are meant to be read as text.
func textMime(mime string) bool {
	mime, _, _ = strings.Cut(mime, ";")
	return strings.HasPrefix(mime, "text/") || strings.HasSuffix(mime, "+json") || strings.HasSuffix(mime, "+xml") || mime == "application/json" || mime == "application/xml" || mime == "application/yaml" || mime == "application/x-yaml"
}

// FileEntries exposes managed files: listing, metadata with bounded text, saving and deletion.
func FileEntries(accounts Accounts, files Files) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("file.list", "List files", "Page managed files newest-first with name, size, media type, status and media:// reference; keyword is a case-insensitive filename substring and kind one of image, video, audio, document, other. Use the ref as an attachment in outbox contents.", true, true, 15, object(`"keyword":{"type":"string"},"kind":`+enum("image", "video", "audio", "document", "other")+`,`+page), "files", "attachments", "media", "images", "uploads", "documents"), func(ctx context.Context, _ Access, in fileInput) (any, error) {
			filter := model.FileFilter{Keyword: in.Keyword, Kind: in.Kind}
			var total int64
			rows, pagination, err := discoveryList("files", in.Cursor, "", in.Limit, func(p model.Page) ([]model.File, error) {
				v, n, err := files.List(ctx, filter, p)
				total = n
				return v, err
			}, func(v model.File) string { return string(v.ID) })
			if err != nil {
				return nil, err
			}
			items := make([]fileView, 0, len(rows))
			for i := range rows {
				items = append(items, fileValue(&rows[i]))
			}
			return discoveryPage[fileView]{Items: items, Pagination: pagination, Total: new(total)}, nil
		}),
		entry(accounts, builtin("file.read", "Read file", "Read one managed file's metadata by fileID; for text media types (text/*, JSON, XML, YAML) stored locally, also return up to 64 KiB of UTF-8 text with truncated set when cut. Binary content is never inlined.", true, true, 15, object(`"fileID":{"type":"string"}`, "fileID"), "open", "content", "attachment", "text", "download"), func(ctx context.Context, _ Access, in fileInput) (any, error) {
			f, err := files.Get(ctx, in.FileID)
			if err != nil {
				return nil, err
			}
			out := fileValue(f)
			if !textMime(f.MimeType) {
				return out, nil
			}
			local, err := files.OpenLocal(ctx, f)
			if err != nil {
				return out, nil
			}
			defer local.Close()
			buf, err := io.ReadAll(io.LimitReader(local, maxFileTextBytes+1))
			if err != nil {
				return nil, err
			}
			if len(buf) > maxFileTextBytes {
				buf, out.Truncated = buf[:maxFileTextBytes], true
				for len(buf) > 0 && !utf8.Valid(buf) {
					buf = buf[:len(buf)-1]
				}
			}
			if utf8.Valid(buf) {
				out.Text = string(buf)
			}
			return out, nil
		}),
		checkedEntry(accounts, builtin("file.save", "Save or delete file", "op write stores text content as a new file called name (with extension) and returns its media:// reference; op import_url downloads url into a new managed file with optional name; op delete removes fileID's managed copies, after which its reference stops resolving. Files are immutable: write a new file instead of editing.", false, true, 60, object(`"op":`+enum("write", "import_url", "delete")+`,"fileID":{"type":"string"},"name":{"type":"string"},"content":{"type":"string"},"url":{"type":"string"}`, "op"), "upload", "create", "import", "download", "remove"), func(ctx context.Context, _ Access, in fileInput) error {
			if in.Op == "import_url" || in.Op == "delete" {
				return checkCall(ctx, "file.save."+in.Op, false)
			}
			return nil
		}, func(ctx context.Context, _ Access, in fileInput) (any, error) {
			switch {
			case in.Op == "write" && in.Name != "" && in.Content != nil && in.URL == "" && in.FileID == "":
				f, err := files.Upload(ctx, &model.File{Name: in.Name}, strings.NewReader(*in.Content))
				if err != nil {
					return nil, err
				}
				return fileValue(f), nil
			case in.Op == "import_url" && in.URL != "" && in.Content == nil && in.FileID == "":
				f, err := files.UploadByURL(ctx, &model.File{Name: in.Name}, in.URL)
				if err != nil {
					return nil, err
				}
				return fileValue(f), nil
			case in.Op == "delete" && in.FileID != "" && in.Name == "" && in.Content == nil && in.URL == "":
				return map[string]any{"fileID": in.FileID, "deleted": true}, files.Delete(ctx, in.FileID)
			case in.Op != "write" && in.Op != "import_url" && in.Op != "delete":
				return nil, invalidOp(in.Op)
			}
			return nil, agenttool.ArgumentFailure("write takes name and content; import_url takes url and optional name; delete takes fileID")
		}),
	}
}
