package http

import (
	stderrors "errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// requireFiles checks that the file service is configured before entering the handler.
func (s *Service) requireFiles(c *gin.Context) {
	if s.files == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// filePath binds and validates the file path ID, returning an error on failure.
func filePath(c *gin.Context) (base.FileID, bool) {
	var uri FileURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.FileID(uri.ID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", false
	}
	return id, true
}

// handleFiles lists global files.
//
//	@Summary		List global files
//	@Description	Administrator only. Default to the first page, with 100 items per page and a maximum of 500.
//
//	@Description	Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listFiles
//	@Tags			File
//
//	@Param			after			query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before			query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit			query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Param			keyword			query	string	false	"Literal case-insensitive filename substring filter"
//	@Param			kind			query	string	false	"Media kind filter"			Enums(image,video,audio,document,other)
//	@Param			source			query	string	false	"Origin provenance filter"	Enums(local,channel,unknown)
//	@Param			originChannelID	query	string	false	"Filter archived Channel media by source Channel ID"
//
//	@Produce		json
//	@Success		200		{object}	SuccessResp[FilesResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/files [get]
func (s *Service) handleFiles(c *gin.Context) {
	var q FileQuery
	if c.ShouldBindQuery(&q) != nil || !model.ValidFileKind(q.Kind) || !model.ValidFileSource(q.Source) {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	if q.OriginChannelID != "" && (q.Source == "local" || q.Source == "unknown") {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("originChannelID conflicts with source filter"))
		return
	}
	page, ok := listPage(c)
	if !ok {
		return
	}
	filter := model.FileFilter{Keyword: q.Keyword, Kind: q.Kind, Source: q.Source, OriginChannelID: base.ChannelID(q.OriginChannelID)}
	var total int64
	rows, pagination, err := readList(c, page, func(p model.Page) ([]model.File, error) {
		v, n, err := s.files.List(c.Request.Context(), filter, p)
		total = n
		return v, err
	}, func(v model.File) string { return string(v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := FilesResp{Pagination: pagination, Items: []FileResp{}, Total: total}
	for _, f := range rows {
		resp.Items = append(resp.Items, fileResp(&f))
	}
	basehttp.Success(c, resp)
}

// handleFile gets file metadata.
//
//	@Summary		Get file metadata
//	@Description	Administrator only.
//	@ID				getFile
//	@Tags			File
//	@Produce		json
//	@Param			id		path		string	true	"File ID"
//	@Success		200		{object}	SuccessResp[FileResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/files/{id} [get]
func (s *Service) handleFile(c *gin.Context) {
	id, ok := filePath(c)
	if !ok {
		return
	}
	f, err := s.files.Get(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, fileResp(f))
}

// handleDeleteFile deletes a file.
//
//	@Summary		Delete a file
//	@Description	Administrator only. All authorized users can delete; retain metadata if object deletion fails.
//	@ID				deleteFile
//	@Tags			File
//	@Produce		json
//	@Param			id		path		string	true	"File ID"
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/files/{id} [delete]
func (s *Service) handleDeleteFile(c *gin.Context) {
	id, ok := filePath(c)
	if !ok {
		return
	}
	_, ok = s.currentPrincipal(c)
	if !ok {
		return
	}
	if err := s.files.Delete(c.Request.Context(), id); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// authenticateUpload identifies a standalone ticket; without one, use the same authentication/CSRF validation as other APIs.
func (s *Service) authenticateUpload(c *gin.Context) {
	if s.uploadTicket(c) {
		c.Next()
		return
	}
	s.auth.Middleware()(c)
}

func (s *Service) uploadTicket(c *gin.Context) bool {
	if s.jwt == nil {
		return false
	}
	token, ok := auth.ParseBearer(c.Request.Header["Authorization"], false)
	if !ok || strings.Count(token, ".") != 2 {
		return false
	}
	claims, err := s.jwt.Verify(token)
	if err == nil && strings.HasPrefix(claims.ID, "upload:") {
		c.Set("uploadTicket", token)
		return true
	}
	return false
}

// handleUploadFile uploads a file.
//
//	@Summary		Upload a file
//	@Description	Require administration, an upload ticket, or message.send on at least one Channel. Accept a multipart file field or raw body, up to 2 GiB; also accept a single-file upload ticket returned by presign. Ticket uploads still require confirm.
//	@ID				uploadFile
//	@Tags			File
//	@Produce		json
//	@Accept			multipart/form-data,octet-stream
//	@Param			file			formData	file	false	"File upload, or send a raw body"
//	@Param			X-File-Name		header		string	false	"Filename for a raw body"
//	@Param			X-File-Size		header		integer	false	"Declared byte count for a raw body"
//	@Param			X-Content-Type	header		string	false	"Media type for a raw body"
//	@Success		200				{object}	SuccessResp[FileResp]
//	@Failure		400				{object}	basehttp.Response	"Invalid input"
//	@Failure		401				{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403				{object}	basehttp.Response	"Update not permitted"
//	@Failure		404				{object}	basehttp.Response	"File not found"
//	@Failure		409				{object}	basehttp.Response	"File state conflict"
//	@Failure		413				{object}	basehttp.Response	"File exceeds size limit"
//	@Failure		default			{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/fileaction/upload [post]
func (s *Service) handleUploadFile(c *gin.Context) {
	maxFileSize := model.MaxFileSize
	if sized, ok := s.files.(interface{ MaxFileSize() int64 }); ok {
		maxFileSize = sized.MaxFileSize()
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxFileSize+(1<<20))
	var body io.Reader = c.Request.Body
	name := c.GetHeader("X-File-Name")
	declaredSize, _ := strconv.ParseInt(c.GetHeader("X-File-Size"), 10, 64)
	if declaredSize == 0 {
		declaredSize = c.Request.ContentLength
	}
	if !strings.HasPrefix(c.GetHeader("Content-Type"), "multipart/form-data") && declaredSize > maxFileSize {
		basehttp.Fail(c, model.FileTooLarge(maxFileSize))
		return
	}
	kind, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil && c.GetHeader("Content-Type") != "" {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	if kind == "multipart/form-data" {
		if err := c.Request.ParseMultipartForm(1 << 20); err != nil {
			if _, ok := stderrors.AsType[*http.MaxBytesError](err); ok {
				basehttp.Fail(c, model.FileTooLarge(maxFileSize))
				return
			}
			basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid multipart upload."))
			return
		}
		defer c.Request.MultipartForm.RemoveAll()
		f, h, err := c.Request.FormFile("file")
		if err != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument)
			return
		}
		defer f.Close()
		body, name, kind = f, h.Filename, h.Header.Get("Content-Type")
	} else if c.GetString("uploadTicket") == "" {
		if name == "" {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("X-File-Name header is required."))
			return
		}
		kind = c.GetHeader("X-Content-Type")
	}

	var f *model.File
	if token := c.GetString("uploadTicket"); token != "" {
		f, err = s.files.UploadAuthorized(c.Request.Context(), token, body)
	} else {
		_, ok := s.currentPrincipal(c)
		if !ok {
			return
		}
		f, err = s.files.Upload(c.Request.Context(), &model.File{Name: name, MimeType: kind}, body)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := fileResp(f)
	if f.Status == model.FileStatusSuccess {
		resp.DownloadURL, err = s.files.DownloadURL(c.Request.Context(), f.ID, 86400)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	basehttp.Success(c, resp)
}

// handleFileURL uploads a file from a URL.
//
//	@Summary		Upload a file from a URL
//	@Description	Administrator only. Download in the background after persistence; public HTTP or HTTPS only, up to 2 GiB; the worker confirms status.
//	@ID				uploadFileByURL
//	@Tags			File
//	@Produce		json
//	@Accept			json
//	@Param			body	body		FileURLReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[FileResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/fileaction/upload-by-url [post]
func (s *Service) handleFileURL(c *gin.Context) {
	var req FileURLReq
	if !readJSON(c, &req) {
		return
	}
	_, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	f, err := s.files.UploadByURL(c.Request.Context(), &model.File{Name: req.Name}, req.URL)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, fileResp(f))
}

// handleFilePresign requests file upload authorization.
//
//	@Summary		Request file upload authorization
//	@Description	Administrator only. Idempotent by fileID; shared by all authorized principals; Channels can refresh only their own objects. uploadURL, method, headers, and fields specify the actual upload method.
//	@ID				presignFile
//	@Tags			File
//	@Produce		json
//	@Accept			json
//	@Param			body	body		FilePresignReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[FileUploadResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		409		{object}	basehttp.Response	"File state conflict"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/fileaction/presign [post]
func (s *Service) handleFilePresign(c *gin.Context) {
	_, ok := s.currentPrincipal(c)
	if ok {
		s.presignFile(c)
	}
}

// presignFile validates the managed upload and returns storage instructions.
func (s *Service) presignFile(c *gin.Context) {
	var req FilePresignReq
	if !readJSON(c, &req) {
		return
	}
	f, err := s.files.PresignUploadIdempotent(c.Request.Context(), &model.File{ExpectedHash: req.SHA256, ID: base.FileID(req.FileID), Name: req.Name, MimeType: req.MimeType, Size: req.Size})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, fileUploadResp(f))
}

// handleFileConfirm confirms a file upload.
//
//	@Summary		Confirm a file upload
//	@Description	Administrator only. Confirm against the actual object size; repeated confirmation returns the current completed information.
//	@ID				confirmFile
//	@Tags			File
//	@Produce		json
//	@Accept			json
//	@Param			body	body		FileConfirmReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[FileResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		409		{object}	basehttp.Response	"File state conflict"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/fileaction/confirm [post]
func (s *Service) handleFileConfirm(c *gin.Context) {
	_, ok := s.currentPrincipal(c)
	if ok {
		s.confirmFile(c)
	}
}

// confirmFile verifies the uploaded managed object.
func (s *Service) confirmFile(c *gin.Context) {
	var req FileConfirmReq
	if !readJSON(c, &req) {
		return
	}
	id := base.FileID(req.FileID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	f, err := s.files.ConfirmUpload(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, fileResp(f))
}

// handleDownloadURLs gets download URLs in a batch.
//
//	@Summary		Get download URLs in a batch
//	@Description	Administrator only. At most 100 files; preserve partial failures; incomplete URL tasks return source URLs.
//	@ID				fileDownloadURLs
//	@Tags			File
//	@Produce		json
//	@Accept			json
//	@Param			body	body		FileDownloadReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[FileDownloadsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or limit exceeded"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Update not permitted"
//	@Failure		404		{object}	basehttp.Response	"File not found"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/fileaction/download-urls [post]
func (s *Service) handleDownloadURLs(c *gin.Context) {
	var req FileDownloadReq
	if !readJSON(c, &req) {
		return
	}
	ids := make([]base.FileID, len(req.FileIDs))
	for i, id := range req.FileIDs {
		ids[i] = base.FileID(id)
		if err := ids[i].Validate(); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	if req.ExpireSeconds <= 0 {
		req.ExpireSeconds = 3600
	}
	files, errs := s.files.BatchDownloadURLs(c.Request.Context(), ids, req.ExpireSeconds)
	resp := FileDownloadsResp{Files: map[string]FileDownloadResp{}, Errors: errs}
	for id, f := range files {
		resp.Files[id] = FileDownloadResp{URL: f.URL, MimeType: f.MIMEType}
	}
	basehttp.Success(c, resp)
}

// serveFile reads a morning-managed file: HEAD returns metadata, local returns bytes, and remote storage returns a temporary redirect.
func (s *Service) serveFile(c *gin.Context, id base.FileID) {
	if s.files == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	f, err := s.files.Get(c.Request.Context(), id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	preview := c.Query("disposition") == "inline"
	disposition := "attachment"
	if preview && f.MimeType == "application/pdf" {
		disposition = "inline"
	}
	if c.Request.Method == http.MethodHead {
		kind := f.MimeType
		if kind == "application/octet-stream" && f.Ext != "" {
			if inferred := mime.TypeByExtension(f.Ext); inferred != "" {
				kind = inferred
			}
		}
		c.Header("Content-Type", kind)
		c.Header("Content-Length", strconv.FormatInt(f.Size, 10))
		c.Header("Accept-Ranges", "bytes")
		c.Header("Cache-Control", "public, max-age=86400")
		if preview {
			c.Header("X-Content-Type-Options", "nosniff")
			c.Header("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
		}
		c.Status(http.StatusOK)
		return
	}
	if c.Query("format") == "json" || (f.Status == model.FileStatusPending && f.URL != "") {
		target, err := s.files.DownloadURL(c.Request.Context(), id, 3600)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		if c.Query("format") == "json" {
			c.JSON(http.StatusOK, FileURLResp{URL: target})
			return
		}
		c.Redirect(http.StatusFound, target)
		return
	}
	if rawW := c.Query("w"); rawW != "" {
		w, err := strconv.Atoi(rawW)
		if err != nil || w <= 0 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid thumbnail width."))
			return
		}
		thumb, thumbMIME, modTime, thumbErr := s.files.OpenThumbnail(c.Request.Context(), f, w)
		if thumbErr == nil && thumb != nil {
			defer thumb.Close()
			c.Header("Content-Type", thumbMIME)
			c.Header("Cache-Control", "private, max-age=86400, immutable")
			c.Header("Content-Security-Policy", "sandbox")
			c.Header("X-Content-Type-Options", "nosniff")
			http.ServeContent(c.Writer, c.Request, f.Name, modTime, thumb)
			return
		}
	}
	reader, err := s.files.OpenLocal(c.Request.Context(), f)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if reader == nil {
		target, err := s.files.DownloadURL(c.Request.Context(), id, 3600)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		c.Redirect(http.StatusFound, target)
		return
	}
	defer reader.Close()
	c.Header("Content-Type", f.MimeType)
	if f.Role == model.FileRoleManaged && f.Status == model.FileStatusSuccess {
		c.Header("Cache-Control", "private, max-age=86400, immutable")
	}
	c.Header("Content-Security-Policy", "sandbox")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
	http.ServeContent(c.Writer, c.Request, f.Name, f.UpdatedAt, reader)
}

// initFileRouter registers file metadata, operations, and public content read endpoints.
func (s *Service) initFileRouter(api *gin.RouterGroup) {
	r := api.Group("", s.requireFiles)
	r.GET("/files", s.handleFiles)
	r.GET("/files/:id", s.handleFile)
	r.DELETE("/files/:id", s.handleDeleteFile)
	r.POST("/fileaction/presign", s.handleFilePresign)
	r.POST("/fileaction/confirm", s.handleFileConfirm)
	r.POST("/fileaction/upload-by-url", s.handleFileURL)
	r.POST("/fileaction/download-urls", s.handleDownloadURLs)
	s.engine.POST("/files", s.fileTransfer, s.requireFiles, s.handleResolveFiles)
	s.engine.GET("/files/*path", s.fileTransfer, s.handlePublicFile)
	s.engine.HEAD("/files/*path", s.fileTransfer, s.handlePublicFileHead)
}

// authorizeUpload permits tickets, administrators, or a principal holding message.send.
func (s *Service) authorizeUpload(c *gin.Context) {
	if c.GetString("uploadTicket") != "" {
		c.Next()
		return
	}
	p := auth.FromContext(c.Request.Context())
	if p.IsAdmin() {
		c.Next()
		return
	}
	if s.channels == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	tools, err := s.channels.SearchTools(c.Request.Context(), "", "message.send")
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	for _, tool := range tools {
		if tool.Name == "message.send" && p.CanCallTool(string(tool.ChannelID), tool.ReadOnly) {
			c.Next()
			return
		}
	}
	basehttp.Fail(c, errors.ErrPermissionDenied)
}
