package channelclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/channelrpc"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func (r *rpcTransport) GetFile(ctx context.Context, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	if method != http.MethodGet && method != http.MethodHead || ref.FileID == "" {
		return nil, errors.ErrInvalidArgument
	}
	if r.disableChunkedFileRead {
		return r.getFileLocal(ctx, method, ref, header)
	}
	return r.getFileChunked(ctx, method, ref, header)
}

func (r *rpcTransport) getFileLocal(ctx context.Context, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	resolveCtx := ctx
	if r.timeout > 0 {
		var cancel context.CancelFunc
		resolveCtx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	raw, err := r.peer.Call(resolveCtx, channelrpc.MethodFileResolve, channelrpc.FileResolveParams{
		FileID: ref.FileID,
		Path:   ref.FilePath(),
	})
	if err != nil {
		if rpcErr, ok := stderrors.AsType[*channelrpc.RPCError](err); ok && rpcErr.Code == channelrpc.CodeMethodNotFound {
			return nil, errors.ErrNotFound.New("Local stdio Channel does not support morning/file.resolve.")
		}
		return nil, mapRPCTransportError(err, true)
	}
	var resolved channelrpc.FileResolveResult
	if err := json.Unmarshal(raw, &resolved); err != nil {
		return nil, errors.ErrUpstream.New("Invalid Channel file resolve response.")
	}
	if resolved.RedirectURL != "" {
		return buildRedirectResponse(resolved.RedirectURL, resolved.CacheControl)
	}
	if resolved.LocalPath == "" {
		return nil, errors.ErrNotFound
	}
	if r.localFileRoot == "" || !filepath.IsAbs(r.localFileRoot) {
		return nil, errors.ErrPermissionDenied.New("Local file root is not configured for this Channel.")
	}
	return openLocalFileResponse(r.localFileRoot, method, resolved, header)
}

func resolveConfinedRelPath(rootDir, candidate string) (string, error) {
	if candidate == "" || strings.ContainsRune(candidate, 0) {
		return "", errors.ErrPermissionDenied.New("Local file path is outside the authorized Channel root.")
	}
	var rel string
	if filepath.IsAbs(candidate) {
		cleanRoot := filepath.Clean(rootDir)
		cleanCandidate := filepath.Clean(candidate)
		var err error
		rel, err = filepath.Rel(cleanRoot, cleanCandidate)
		if err != nil {
			return "", errors.ErrPermissionDenied.New("Local file path is outside the authorized Channel root.")
		}
	} else {
		rel = filepath.Clean(candidate)
	}
	if rel == "." || rel == "" || !filepath.IsLocal(rel) {
		return "", errors.ErrPermissionDenied.New("Local file path is outside the authorized Channel root.")
	}
	return rel, nil
}

func openLocalFileResponse(rootDir, method string, resolved channelrpc.FileResolveResult, reqHeader http.Header) (*http.Response, error) {
	rel, err := resolveConfinedRelPath(rootDir, resolved.LocalPath)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		if stderrors.Is(err, os.ErrNotExist) {
			return nil, errors.ErrNotFound
		}
		return nil, errors.ErrUpstream.New("Unable to open Channel file root.")
	}
	defer root.Close()

	linfo, err := root.Lstat(rel)
	if err != nil {
		if stderrors.Is(err, os.ErrNotExist) {
			return nil, errors.ErrNotFound
		}
		return nil, errors.ErrPermissionDenied.New("Local file path is not accessible within the authorized Channel root.")
	}
	if !linfo.Mode().IsRegular() {
		return nil, errors.ErrPermissionDenied.New("Local file path must reference a regular file without symlinks.")
	}

	f, err := root.Open(rel)
	if err != nil {
		if stderrors.Is(err, os.ErrNotExist) {
			return nil, errors.ErrNotFound
		}
		return nil, errors.ErrPermissionDenied.New("Unable to open local file within the authorized Channel root.")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		_ = f.Close()
		return nil, errors.ErrPermissionDenied.New("Local file changed or is not a regular file.")
	}
	size := info.Size()
	modTime := info.ModTime().UTC()
	contentType := resolved.ContentType
	if contentType == "" {
		contentType = mime.TypeByExtension(filepath.Ext(rel))
	}
	if contentType == "" && size > 0 {
		var sniff [512]byte
		n, _ := f.Read(sniff[:])
		if n > 0 {
			contentType = http.DetectContentType(sniff[:n])
		}
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
			_ = f.Close()
			return nil, errors.ErrUpstream
		}
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	h := make(http.Header)
	h.Set("Content-Type", contentType)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Last-Modified", modTime.Format(http.TimeFormat))
	if resolved.ETag != "" {
		h.Set("ETag", resolved.ETag)
	}
	if resolved.CacheControl != "" {
		h.Set("Cache-Control", resolved.CacheControl)
	}

	if checkNotModified(reqHeader, resolved.ETag, modTime) {
		_ = f.Close()
		return &http.Response{
			StatusCode: http.StatusNotModified,
			Status:     "304 Not Modified",
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     h,
			Body:       http.NoBody,
		}, nil
	}

	if method == http.MethodHead {
		_ = f.Close()
		h.Set("Content-Length", strconv.FormatInt(size, 10))
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        h,
			ContentLength: size,
			Body:          http.NoBody,
		}, nil
	}

	if rangeHeader := reqHeader.Get("Range"); rangeHeader != "" && checkIfRange(reqHeader.Get("If-Range"), resolved.ETag, modTime) {
		start, end, ok, unsatisfiable := parseByteRange(rangeHeader, size)
		if unsatisfiable {
			_ = f.Close()
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			return &http.Response{
				StatusCode: http.StatusRequestedRangeNotSatisfiable,
				Status:     "416 Requested Range Not Satisfiable",
				Proto:      "HTTP/1.1",
				ProtoMajor: 1,
				ProtoMinor: 1,
				Header:     h,
				Body:       http.NoBody,
			}, nil
		}
		if ok {
			if _, err := f.Seek(start, io.SeekStart); err != nil {
				_ = f.Close()
				return nil, errors.ErrUpstream
			}
			length := end - start + 1
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			h.Set("Content-Length", strconv.FormatInt(length, 10))
			return &http.Response{
				StatusCode:    http.StatusPartialContent,
				Status:        "206 Partial Content",
				Proto:         "HTTP/1.1",
				ProtoMajor:    1,
				ProtoMinor:    1,
				Header:        h,
				ContentLength: length,
				Body:          &limitedFileReader{r: io.LimitReader(f, length), c: f},
			}, nil
		}
	}

	h.Set("Content-Length", strconv.FormatInt(size, 10))
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: size,
		Body:          f,
	}, nil
}

type limitedFileReader struct {
	r io.Reader
	c io.Closer
}

func (l *limitedFileReader) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedFileReader) Close() error               { return l.c.Close() }

func (r *rpcTransport) getFileChunked(ctx context.Context, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	ifNoneMatch := header.Get("If-None-Match")
	ifModifiedSince := header.Get("If-Modified-Since")
	rangeHeader := header.Get("Range")
	ifRange := header.Get("If-Range")

	if method == http.MethodHead {
		res, err := r.readFileRPC(ctx, channelrpc.FileReadParams{
			FileID:          ref.FileID,
			Path:            ref.FilePath(),
			Head:            true,
			IfNoneMatch:     ifNoneMatch,
			IfModifiedSince: ifModifiedSince,
		})
		if err != nil {
			return nil, err
		}
		if res.Status != 0 && res.Status != http.StatusOK && res.Status != http.StatusFound && res.Status != http.StatusNotModified {
			return nil, errors.ErrUpstream.New("Invalid Channel HEAD file response status.")
		}
		return buildMetadataResponse(res, true)
	}

	if rangeHeader != "" {
		return r.getFileChunkedRange(ctx, ref, rangeHeader, ifRange, ifNoneMatch, ifModifiedSince)
	}

	first, err := r.readFileRPC(ctx, channelrpc.FileReadParams{
		FileID:          ref.FileID,
		Path:            ref.FilePath(),
		Offset:          0,
		Length:          channelrpc.MaxFileReadLength,
		IfNoneMatch:     ifNoneMatch,
		IfModifiedSince: ifModifiedSince,
	})
	if err != nil {
		return nil, err
	}
	if first.Status == http.StatusFound || first.RedirectURL != "" {
		if first.Status != 0 && first.Status != http.StatusFound {
			return nil, errors.ErrUpstream.New("Inconsistent Channel file redirect status.")
		}
		return buildRedirectResponse(first.RedirectURL, first.CacheControl)
	}
	if first.Status == http.StatusNotModified {
		return buildMetadataResponse(first, false)
	}
	if first.Status != 0 && first.Status != http.StatusOK {
		return nil, errors.ErrUpstream.New("Invalid Channel file response status.")
	}
	chunk, err := decodeFileChunk(first.Data, channelrpc.MaxFileReadLength)
	if err != nil {
		return nil, err
	}
	h := fileMetadataHeaders(first)
	var contentLen int64 = -1
	var totalSize int64 = -1
	if first.Size != nil {
		totalSize = *first.Size
		if int64(len(chunk)) > totalSize {
			return nil, errors.ErrUpstream.New("Channel file chunk exceeded declared size.")
		}
		if first.EOF && int64(len(chunk)) < totalSize {
			return nil, errors.ErrUpstream.New("Channel file ended before declared size.")
		}
		contentLen = totalSize
		h.Set("Content-Length", strconv.FormatInt(contentLen, 10))
	} else if first.EOF {
		contentLen = int64(len(chunk))
		h.Set("Content-Length", strconv.FormatInt(contentLen, 10))
	}
	var body io.ReadCloser
	if first.EOF || (first.Size != nil && int64(len(chunk)) == *first.Size) {
		body = io.NopCloser(bytes.NewReader(chunk))
	} else {
		body = &chunkedFileReader{
			ctx:       ctx,
			rpc:       r,
			ref:       ref,
			buf:       chunk,
			offset:    int64(len(chunk)),
			endExcl:   totalSize,
			totalSize: totalSize,
		}
	}
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: contentLen,
		Body:          body,
	}, nil
}

func (r *rpcTransport) getFileChunkedRange(ctx context.Context, ref mediaref.Reference, rangeHeader, ifRange, ifNoneMatch, ifModifiedSince string) (*http.Response, error) {
	headRes, err := r.readFileRPC(ctx, channelrpc.FileReadParams{
		FileID:          ref.FileID,
		Path:            ref.FilePath(),
		Head:            true,
		IfNoneMatch:     ifNoneMatch,
		IfModifiedSince: ifModifiedSince,
	})
	if err != nil {
		return nil, err
	}
	if headRes.Status == http.StatusFound || headRes.RedirectURL != "" {
		if headRes.Status != 0 && headRes.Status != http.StatusFound {
			return nil, errors.ErrUpstream.New("Inconsistent Channel file redirect status.")
		}
		return buildRedirectResponse(headRes.RedirectURL, headRes.CacheControl)
	}
	if headRes.Status == http.StatusNotModified {
		return buildMetadataResponse(headRes, false)
	}
	if headRes.Status != 0 && headRes.Status != http.StatusOK {
		return nil, errors.ErrUpstream.New("Invalid Channel file metadata status.")
	}
	if headRes.Size == nil {
		return r.getFileChunked(ctx, http.MethodGet, ref, http.Header{})
	}
	totalSize := *headRes.Size
	var modTime time.Time
	if headRes.LastModified != "" {
		modTime, _ = http.ParseTime(headRes.LastModified)
	}
	if !checkIfRange(ifRange, headRes.ETag, modTime) {
		return r.getFileChunked(ctx, http.MethodGet, ref, http.Header{})
	}
	start, end, ok, unsatisfiable := parseByteRange(rangeHeader, totalSize)
	if unsatisfiable {
		h := fileMetadataHeaders(headRes)
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", totalSize))
		return &http.Response{
			StatusCode: http.StatusRequestedRangeNotSatisfiable,
			Status:     "416 Requested Range Not Satisfiable",
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     h,
			Body:       http.NoBody,
		}, nil
	}
	if !ok {
		return r.getFileChunked(ctx, http.MethodGet, ref, http.Header{})
	}
	wantLen := end - start + 1
	firstLen := int(min(wantLen, int64(channelrpc.MaxFileReadLength)))
	first, err := r.readFileRPC(ctx, channelrpc.FileReadParams{
		FileID: ref.FileID,
		Path:   ref.FilePath(),
		Offset: start,
		Length: firstLen,
	})
	if err != nil {
		return nil, err
	}
	if first.Status == http.StatusRequestedRangeNotSatisfiable {
		h := fileMetadataHeaders(headRes)
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", totalSize))
		return &http.Response{
			StatusCode: http.StatusRequestedRangeNotSatisfiable,
			Status:     "416 Requested Range Not Satisfiable",
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     h,
			Body:       http.NoBody,
		}, nil
	}
	if first.Status == http.StatusFound || first.RedirectURL != "" || first.Status == http.StatusNotModified || (first.Status != 0 && first.Status != http.StatusOK && first.Status != http.StatusPartialContent) {
		return nil, errors.ErrUpstream.New("Channel file changed during range read.")
	}
	if first.Size != nil && *first.Size != totalSize {
		return nil, errors.ErrUpstream.New("Channel file size changed during range read.")
	}
	chunk, err := decodeFileChunk(first.Data, firstLen)
	if err != nil {
		return nil, err
	}
	if int64(len(chunk)) > wantLen {
		return nil, errors.ErrUpstream.New("Channel file chunk exceeded requested range length.")
	}
	if (first.EOF || len(chunk) == 0) && int64(len(chunk)) < wantLen {
		return nil, errors.ErrUpstream.New("Channel file ended before declared range length.")
	}
	h := fileMetadataHeaders(headRes)
	h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, totalSize))
	h.Set("Content-Length", strconv.FormatInt(wantLen, 10))
	var body io.ReadCloser
	if int64(len(chunk)) == wantLen {
		body = io.NopCloser(bytes.NewReader(chunk))
	} else {
		body = &chunkedFileReader{
			ctx:       ctx,
			rpc:       r,
			ref:       ref,
			buf:       chunk,
			offset:    start + int64(len(chunk)),
			endExcl:   end + 1,
			totalSize: totalSize,
		}
	}
	return &http.Response{
		StatusCode:    http.StatusPartialContent,
		Status:        "206 Partial Content",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: wantLen,
		Body:          body,
	}, nil
}

func (r *rpcTransport) readFileRPC(ctx context.Context, params channelrpc.FileReadParams) (channelrpc.FileReadResult, error) {
	var res channelrpc.FileReadResult
	if params.Length > channelrpc.MaxFileReadLength {
		params.Length = channelrpc.MaxFileReadLength
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	raw, err := r.peer.Call(callCtx, channelrpc.MethodFileRead, params)
	if err != nil {
		return res, mapRPCTransportError(err, true)
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return res, errors.ErrUpstream.New("Invalid Channel file read response.")
	}
	if res.Size != nil && *res.Size < 0 {
		return res, errors.ErrUpstream.New("Channel file response reported negative size.")
	}
	if res.Status != 0 && res.Status != http.StatusOK && res.Status != http.StatusPartialContent && res.Status != http.StatusFound && res.Status != http.StatusNotModified && res.Status != http.StatusRequestedRangeNotSatisfiable {
		return res, remoteError(res.Status, nil)
	}
	return res, nil
}

func buildMetadataResponse(res channelrpc.FileReadResult, isHead bool) (*http.Response, error) {
	if res.Status == http.StatusFound || res.RedirectURL != "" {
		if res.Status != 0 && res.Status != http.StatusFound {
			return nil, errors.ErrUpstream.New("Inconsistent Channel file redirect status.")
		}
		return buildRedirectResponse(res.RedirectURL, res.CacheControl)
	}
	h := fileMetadataHeaders(res)
	if res.Status == http.StatusNotModified {
		return &http.Response{
			StatusCode: http.StatusNotModified,
			Status:     "304 Not Modified",
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     h,
			Body:       http.NoBody,
		}, nil
	}
	var size int64 = -1
	if res.Size != nil {
		size = *res.Size
		if isHead {
			h.Set("Content-Length", strconv.FormatInt(size, 10))
		}
	}
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		ContentLength: size,
		Body:          http.NoBody,
	}, nil
}

func buildRedirectResponse(location, cacheControl string) (*http.Response, error) {
	if _, ok := parseRedirectURL(location); !ok {
		return nil, errors.ErrUpstream.New("Invalid file redirect.")
	}
	h := make(http.Header)
	h.Set("Location", location)
	if cacheControl != "" {
		h.Set("Cache-Control", cacheControl)
	}
	return &http.Response{
		StatusCode: http.StatusFound,
		Status:     "302 Found",
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     h,
		Body:       http.NoBody,
	}, nil
}

func fileMetadataHeaders(res channelrpc.FileReadResult) http.Header {
	h := make(http.Header)
	contentType := res.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	h.Set("Content-Type", contentType)
	h.Set("Accept-Ranges", "bytes")
	if res.ETag != "" {
		h.Set("ETag", res.ETag)
	}
	if res.LastModified != "" {
		h.Set("Last-Modified", res.LastModified)
	}
	if res.CacheControl != "" {
		h.Set("Cache-Control", res.CacheControl)
	}
	return h
}

func decodeFileChunk(encoded string, maxLen int) ([]byte, error) {
	if encoded == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.ErrUpstream.New("Invalid Channel file chunk encoding.")
	}
	if len(raw) > maxLen || len(raw) > channelrpc.MaxFileReadLength {
		return nil, errors.ErrUpstream.New("Channel file chunk exceeded requested length.")
	}
	return raw, nil
}

type chunkedFileReader struct {
	ctx       context.Context
	rpc       *rpcTransport
	ref       mediaref.Reference
	mu        sync.Mutex
	buf       []byte
	offset    int64
	endExcl   int64
	totalSize int64
	eof       bool
	closed    bool
}

func (c *chunkedFileReader) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	for len(c.buf) == 0 {
		if c.eof || (c.endExcl >= 0 && c.offset >= c.endExcl) {
			return 0, io.EOF
		}
		reqLen := channelrpc.MaxFileReadLength
		if c.endExcl >= 0 {
			remaining := c.endExcl - c.offset
			if remaining < int64(reqLen) {
				reqLen = int(remaining)
			}
		}
		res, err := c.rpc.readFileRPC(c.ctx, channelrpc.FileReadParams{
			FileID: c.ref.FileID,
			Path:   c.ref.FilePath(),
			Offset: c.offset,
			Length: reqLen,
		})
		if err != nil {
			return 0, err
		}
		if res.Status == http.StatusFound || res.RedirectURL != "" || res.Status == http.StatusNotModified || res.Status == http.StatusRequestedRangeNotSatisfiable || (res.Status != 0 && res.Status != http.StatusOK && res.Status != http.StatusPartialContent) {
			return 0, io.ErrUnexpectedEOF
		}
		if res.Size != nil && c.totalSize >= 0 && *res.Size != c.totalSize {
			return 0, io.ErrUnexpectedEOF
		}
		chunk, err := decodeFileChunk(res.Data, reqLen)
		if err != nil {
			return 0, err
		}
		if len(chunk) == 0 {
			if c.endExcl >= 0 && c.offset < c.endExcl {
				return 0, io.ErrUnexpectedEOF
			}
			c.eof = true
			return 0, io.EOF
		}
		c.buf = chunk
		c.offset += int64(len(chunk))
		if res.EOF {
			if c.endExcl >= 0 && c.offset < c.endExcl {
				return 0, io.ErrUnexpectedEOF
			}
			c.eof = true
		} else if c.endExcl >= 0 && c.offset >= c.endExcl {
			c.eof = true
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *chunkedFileReader) Close() error {
	c.mu.Lock()
	c.closed = true
	c.buf = nil
	c.mu.Unlock()
	return nil
}

func parseByteRange(header string, size int64) (start, end int64, ok, unsatisfiable bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false, false
	}
	left, right, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return 0, 0, false, true
	}
	if size <= 0 {
		return 0, 0, false, true
	}
	if left == "" {
		suffix, err := strconv.ParseInt(right, 10, 64)
		if err != nil {
			if stderrors.Is(err, strconv.ErrRange) && isAllDigits(right) {
				return 0, size - 1, true, false
			}
			return 0, 0, false, true
		}
		if suffix <= 0 {
			return 0, 0, false, true
		}
		if suffix >= size {
			return 0, size - 1, true, false
		}
		return size - suffix, size - 1, true, false
	}
	s, err := strconv.ParseInt(left, 10, 64)
	if err != nil {
		return 0, 0, false, true
	}
	if s < 0 || s >= size {
		return 0, 0, false, true
	}
	if right == "" {
		return s, size - 1, true, false
	}
	e, err := strconv.ParseInt(right, 10, 64)
	if err != nil {
		if stderrors.Is(err, strconv.ErrRange) && isAllDigits(right) {
			return s, size - 1, true, false
		}
		return 0, 0, false, true
	}
	if e < s {
		return 0, 0, false, true
	}
	if e >= size {
		e = size - 1
	}
	return s, e, true, false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func checkIfRange(ifRange, etag string, modTime time.Time) bool {
	if ifRange == "" {
		return true
	}
	if strings.HasPrefix(ifRange, `"`) || strings.HasPrefix(ifRange, `W/"`) {
		return etag != "" && ifRange == etag && !strings.HasPrefix(ifRange, `W/`)
	}
	if t, err := http.ParseTime(ifRange); err == nil && !modTime.IsZero() {
		return !modTime.Truncate(time.Second).After(t)
	}
	return false
}

func checkNotModified(reqHeader http.Header, etag string, modTime time.Time) bool {
	if inm := strings.TrimSpace(reqHeader.Get("If-None-Match")); inm != "" {
		if etag == "" {
			return false
		}
		if inm == "*" {
			return true
		}
		normETag := strings.TrimPrefix(etag, "W/")
		for part := range strings.SplitSeq(inm, ",") {
			if strings.TrimPrefix(strings.TrimSpace(part), "W/") == normETag {
				return true
			}
		}
		return false
	}
	if ims := strings.TrimSpace(reqHeader.Get("If-Modified-Since")); ims != "" && !modTime.IsZero() {
		if t, err := http.ParseTime(ims); err == nil {
			return !modTime.Truncate(time.Second).After(t)
		}
	}
	return false
}
