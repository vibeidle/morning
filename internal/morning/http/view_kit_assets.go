package http

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/pkg/errors"
)

const viewKitCacheControl = "public, max-age=31536000, immutable"

// initViewKitAssetsRouter registers unauthenticated content-addressed view runtime assets.
func (s *Service) initViewKitAssetsRouter() {
	s.engine.GET("/assets/view-kit/:sha/:file", s.handleViewKitAsset)
	s.engine.HEAD("/assets/view-kit/:sha/:file", s.handleViewKitAsset)
}

// handleViewKitAsset serves the immutable runtime.js or kit.css matching the current embedded hash.
func (s *Service) handleViewKitAsset(c *gin.Context) {
	asset, ok := pluginview.ViewKitAssetByPath(c.Param("sha"), c.Param("file"))
	if !ok {
		basehttp.Fail(c, errors.ErrNotFound)
		return
	}
	useGzip := acceptsGzipEncoding(c.GetHeader("Accept-Encoding"))
	etag := asset.ETag
	if useGzip {
		etag = asset.GzipETag
	}
	c.Header("Cache-Control", viewKitCacheControl)
	c.Header("Cross-Origin-Resource-Policy", "cross-origin")
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Vary", "Accept-Encoding")
	c.Header("ETag", etag)
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Header("Content-Type", asset.ContentType)
	if useGzip {
		c.Header("Content-Encoding", "gzip")
		c.Header("Content-Length", strconv.Itoa(len(asset.Gzip)))
		c.Status(http.StatusOK)
		if c.Request.Method != http.MethodHead {
			_, _ = c.Writer.Write(asset.Gzip)
		}
		return
	}
	c.Header("Content-Length", strconv.Itoa(len(asset.Raw)))
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = c.Writer.Write(asset.Raw)
	}
}

func acceptsGzipEncoding(header string) bool {
	for item := range strings.SplitSeq(header, ",") {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		name, params, hasParams := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		allowed := true
		for param := range strings.SplitSeq(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || q <= 0 {
				allowed = false
			}
		}
		return allowed
	}
	return false
}

func ifNoneMatchMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	rest := header
	for len(rest) > 0 {
		token, next := splitETagItem(rest)
		rest = next
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		if token == "*" {
			return true
		}
		if strings.TrimPrefix(token, "W/") == target {
			return true
		}
	}
	return false
}

func splitETagItem(s string) (string, string) {
	inQuotes := false
	for i := range len(s) {
		switch s[i] {
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				return s[:i], s[i+1:]
			}
		}
	}
	return s, ""
}
