package http

import (
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/pkg/errors"
)

// webCSP restricts the console to same-origin scripts; avatars may come from source platforms, so images allow external HTTP(S).
const webCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: http: https:; media-src 'self' blob: http: https:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'"

// serverPrefixes belongs to the server; unknown paths retain JSON 404 responses instead of falling back to the SPA.
var serverPrefixes = []string{"/api", "/docs", "/health", "/files", "/mcp"}

// handleWeb serves the embedded console when no other route matches: existing files are returned directly;
// APIs, other methods, missing assets/ files and missing root filenames with extensions return JSON 404.
// Other page paths fall back to index.html, including nested source IDs with dots such as room.main.
func (s *Service) handleWeb(c *gin.Context) {
	method, urlPath := c.Request.Method, c.Request.URL.Path
	if (method != http.MethodGet && method != http.MethodHead) || s.web == nil || ownedByServer(urlPath) {
		basehttp.Fail(c, errors.ErrNotFound)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if name != "" && name != "index.html" && fs.ValidPath(name) {
		if s.serveWebFile(c, name) {
			return
		}
		if strings.HasPrefix(name, "assets/") || (!strings.Contains(name, "/") && path.Ext(name) != "") {
			basehttp.Fail(c, errors.ErrNotFound)
			return
		}
	}
	if !s.serveWebFile(c, "index.html") {
		basehttp.Fail(c, errors.ErrUnavailable.New("The web console assets are not built into this binary."))
	}
}

// serveWebFile returns a regular file; directories or missing files return false without writing a response.
// Files under assets/ get long-lived immutable caching because the build includes content hashes in their names.
func (s *Service) serveWebFile(c *gin.Context, name string) bool {
	file, err := s.web.Open(name)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	content, ok := file.(io.ReadSeeker)
	if !ok {
		return false
	}
	if strings.HasPrefix(name, "assets/") {
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		c.Header("Cache-Control", "no-cache")
	}
	if name == "index.html" {
		c.Header("Content-Security-Policy", webCSP)
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Frame-Options", "DENY")
	}
	http.ServeContent(c.Writer, c.Request, name, info.ModTime(), content)
	return true
}

// ownedByServer checks whether a path belongs to a server prefix (exact match or subpath).
func ownedByServer(urlPath string) bool {
	for _, prefix := range serverPrefixes {
		if urlPath == prefix || strings.HasPrefix(urlPath, prefix+"/") {
			return true
		}
	}
	return false
}
