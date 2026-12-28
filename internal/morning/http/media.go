package http

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// fileResponseHeaders contains Channel file response headers allowed through to callers; discard other headers such as Set-Cookie.
var fileResponseHeaders = []string{"X-Morning-Source", "Content-Type", "Content-Length", "Content-Encoding", "Content-Disposition", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified", "Cache-Control", "Location"}

// fileReference parses the escaped path after prefix and the query once using media:// syntax; name, extension, and query are descriptive only.
func fileReference(c *gin.Context, prefix string) (mediaref.Reference, bool) {
	raw, ok := strings.CutPrefix(c.Request.URL.EscapedPath(), prefix)
	if !ok || raw == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return mediaref.Reference{}, false
	}
	if c.Request.URL.RawQuery != "" {
		raw += "?" + c.Request.URL.RawQuery
	}
	ref, err := mediaref.Parse("media://" + raw)
	if err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid file path."))
		return mediaref.Reference{}, false
	}
	return ref, true
}

// handlePublicFile resolves a file ID independently of its owner or storage.
//
//	@Summary		Get file content
//	@Description	Public access: an unpredictable FileID is itself the access capability; login is not required. Paths are `<fileID>`, `<fileID>.<ext>`, or `<fileID>/<name>.<ext>`; matching `media://` references one to one. Channel-qualified references are rejected. Name, extension, and query are descriptive only and do not change content or Content-Type.
//	@Description
//	@Description	morning files: local returns bytes as an attachment, or inline when requested and the stored media type is exactly application/pdf. Remote storage returns an unchanged temporary 302; `format=json` returns a download URL.
//	@Description	Channel files: forward GET, Range, conditional request headers, and descriptive query to the Channel's `/files`; pass through 200/206/304/416 and object storage 302 (Location must be absolute HTTPS; Cache-Control is unchanged or `private, no-store`). Responses include `Content-Security-Policy: sandbox` and nosniff to prevent content execution on the console origin. When the Channel is offline, read the downloaded message backup and return X-Morning-Source: backup.
//	@ID				downloadFile
//	@Tags			General
//	@Param			path		path	string	true	"`<fileID>[.<ext>][/<name>]`"
//	@Param			format		query	string	false	"Return a download URL for morning files when json is selected"
//	@Param			disposition	query	string	false	"Request inline content for a local application/pdf file"														Enums(inline)
//	@Param			w			query	int		false	"Optional positive thumbnail target width for local managed raster images (clamped to 96, 192, 384, or 512)"	minimum(1)
//	@Success		302			"Redirect to the object storage download URL"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Invalid path or ID"
//	@Failure		404		{object}	basehttp.Response	"File or Channel not found"
//	@Failure		503		{object}	basehttp.Response	"Channel offline with no backup"
//	@Failure		default	{object}	basehttp.Response	"Storage or source failure"
//	@Produce		application/octet-stream
//	@Success		200	"Binary file content"
//	@Router			/files/{path} [get]
//
//	@Header			200	{string}	X-Morning-Source	"backup when reading an offline backup"
func (s *Service) handlePublicFile(c *gin.Context) {
	ref, ok := fileReference(c, "/files/")
	if !ok {
		return
	}
	if s.files == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx := model.WithFileDiscoveryAdmission(c.Request.Context(), s.fileLookupAdmission(c))
	for attempt := range 2 {
		f, err := s.files.LookupForRead(ctx, ref.String())
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		if f.Role == model.FileRoleManaged {
			s.serveFile(c, f.ID)
			return
		}
		if c.Request.Method == http.MethodGet {
			if rawW := c.Query("w"); rawW != "" {
				if w, err := strconv.Atoi(rawW); err != nil || w <= 0 {
					basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid thumbnail width."))
					return
				}
			}
		}
		reader, err := s.files.OpenLocal(c.Request.Context(), f)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		if reader != nil {
			defer reader.Close()
			c.Header("Content-Type", f.MimeType)
			c.Header("Content-Security-Policy", "sandbox")
			c.Header("X-Content-Type-Options", "nosniff")
			http.ServeContent(c.Writer, c.Request, f.Name, f.UpdatedAt, reader)
			return
		}
		if f.URL != "" {
			c.Redirect(http.StatusFound, f.URL)
			return
		}
		if f.ChannelID == "" && f.RemoteID == "" {
			basehttp.Fail(c, errors.ErrUnavailable)
			return
		}
		response, err := s.files.ReadChannel(c.Request.Context(), f, c.Request.Method, ref, c.Request.Header)
		if attempt == 0 && f.LocatedFromCache && isStaleLocatedRead(response, err) {
			if response != nil {
				response.Body.Close()
			}
			s.files.EvictLocatedOwner(f.ID, f.ChannelID)
			continue
		}
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		s.copyFileResponse(c, response)
		return
	}
}

func isStaleLocatedRead(response *http.Response, err error) bool {
	if err != nil {
		return errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable)
	}
	return response != nil && response.StatusCode == http.StatusNotFound
}

// handlePublicFileHead returns file response headers without a body.
//
//	@Summary		Get file content headers
//	@Description	Use the same paths and provider dispatch as GET /files/{path}. morning files return saved Content-Type, Content-Length, and cache headers, including pending/failed files; Channel files forward HEAD and pass through response headers or 302.
//	@ID				headFile
//	@Tags			General
//	@Param			path		path	string	true	"`<fileID>[.<ext>][/<name>]`"
//	@Param			disposition	query	string	false	"Include disposition headers for managed files; inline only for stored application/pdf"	Enums(inline)
//	@Success		200			"File response headers"
//	@Success		302			"Redirect to the object storage download URL"
//	@Failure		400			"Invalid path or ID"
//	@Failure		404			"File or Channel not found"
//	@Failure		503			"Channel offline with no backup"
//	@Failure		default		"Storage or source failure"
//	@Router			/files/{path} [head]
func (s *Service) handlePublicFileHead(c *gin.Context) { s.handlePublicFile(c) }

// copyFileResponse forwards safe headers and reports interrupted streams as transport failures.
func (s *Service) copyFileResponse(c *gin.Context, response *http.Response) {
	defer response.Body.Close()
	for _, name := range fileResponseHeaders {
		if value := response.Header.Get(name); value != "" {
			c.Header(name, value)
		}
	}
	if response.StatusCode == http.StatusFound && response.Header.Get("Cache-Control") == "" {
		c.Header("Cache-Control", "private, no-store")
	}
	c.Header("Content-Security-Policy", "sandbox")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(response.StatusCode)
	if c.Request.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(c.Writer, response.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
}
