package agentchannel

import (
	"context"
	"mime"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/vibeidle/morning/pkg/channel"
	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// fileServer serves controlled files derived by morning-cli under HOME/files.
// The filename is the file ID; arbitrary paths, source transcripts, and directory traversal are rejected.
type fileServer struct {
	home string
}

// ServeHTTP handles only GET/HEAD /files/<fileID>[.ext][/name][?query];
// other descriptive segments do not affect lookup, and http.ServeContent handles Range and conditional requests.
func (f fileServer) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	fileID, ok := fileIDFromPath(request.URL.Path)
	if !ok {
		f.notFound(writer, request)
		return
	}
	file, info, err := f.open(fileID)
	if err != nil {
		f.notFound(writer, request)
		return
	}
	defer file.Close()
	writer.Header().Set("Content-Type", contentType(request.URL.Path))
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(writer, request, info.Name(), info.ModTime(), file)
}

// exists reports whether a controlled file is readable; file.resolve uses it to distinguish not_found from a direct URL.
func (f fileServer) exists(fileID string) bool {
	file, _, err := f.open(fileID)
	if err != nil {
		return false
	}
	_ = file.Close()
	return true
}

func (f fileServer) notFound(writer http.ResponseWriter, request *http.Request) {
	channelhttp.WriteResponse(writer, request, http.StatusNotFound, channelhttp.Response{Code: "common.not_found", Message: "File not found."})
}

// fileIDFromPath extracts and validates a controlled file ID, ignoring the descriptive extension, name, and query.
func fileIDFromPath(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/files/")
	if !ok || rest == "" {
		return "", false
	}
	segment, _, _ := strings.Cut(rest, "/")
	fileID := stripDescription(segment)
	if !id.ValidTypeID(fileID, "file") {
		return "", false
	}
	return fileID, true
}

// fileRefID validates identity independently of the currently connected Channel.
func fileRefID(raw string) (string, bool) {
	ref, err := mediaref.Parse(raw)
	return ref.FileID, err == nil
}

// stripDescription removes the `.ext` suffix; file IDs use a fixed alphabet without dots or slashes.
func stripDescription(segment string) string {
	if before, _, ok := strings.Cut(segment, "."); ok {
		return before
	}
	return segment
}

// contentType selects a safe type solely from the descriptive extension; unknown types remain binary.
func contentType(path string) string {
	rest, _ := strings.CutPrefix(path, "/files/")
	segment, _, _ := strings.Cut(rest, "/")
	if value := mime.TypeByExtension(filepath.Ext(segment)); value != "" {
		return value
	}
	return "application/octet-stream"
}

// resolveItem is one file.resolve result; an empty url means morning proxies the read.
type resolveItem struct {
	Ref   string `json:"ref"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

// resolveFiles returns direct URLs or safe errors for controlled files, preserving the request count and order.
func (t *toolset) resolveFiles(ctx context.Context, call *channel.Call) error {
	var in struct {
		Refs []string `json:"refs"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	items := make([]resolveItem, 0, len(in.Refs))
	for _, ref := range in.Refs {
		fileID, ok := fileRefID(ref)
		if !ok {
			items = append(items, resolveItem{Ref: ref, Error: "invalid"})
			continue
		}
		if !t.files.exists(fileID) {
			items = append(items, resolveItem{Ref: ref, Error: "not_found"})
			continue
		}
		items = append(items, resolveItem{Ref: ref})
	}
	return call.JSON(struct {
		Items []resolveItem `json:"items"`
	}{Items: items})
}
