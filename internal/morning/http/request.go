package http

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// readJSON reads one JSON value of at most 1 MiB, rejects unknown fields, and validates constraints.
func readJSON(c *gin.Context, value any) bool {
	return readJSONLimit(c, value, 1<<20)
}

// readJSONAllowUnknown reads one JSON value of at most 1 MiB, ignoring unknown fields for forward-compatible envelopes.
func readJSONAllowUnknown(c *gin.Context, value any) bool {
	const limit = 1 << 20
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" {
		basehttp.Fail(c, errors.ErrBadRequest.New("Content-Type must be application/json."))
		return false
	}
	if err := json.UnmarshalRead(http.MaxBytesReader(c.Writer, c.Request.Body, limit), value); err != nil {
		basehttp.Fail(c, errors.ErrBadRequest.New(fmt.Sprintf("Request must contain exactly one JSON value of at most %d bytes.", limit)))
		return false
	}
	return true
}

func readJSONLimit(c *gin.Context, value any, limit int64) bool {
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" {
		basehttp.Fail(c, errors.ErrBadRequest.New("Content-Type must be application/json."))
		return false
	}
	if err := json.UnmarshalRead(http.MaxBytesReader(c.Writer, c.Request.Body, limit), value, json.RejectUnknownMembers(true)); err != nil {
		basehttp.Fail(c, errors.ErrBadRequest.New(fmt.Sprintf("Request must contain exactly one JSON value of at most %d bytes.", limit)))
		return false
	}
	if err := binding.Validator.ValidateStruct(value); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Required fields or request constraints are not satisfied."))
		return false
	}
	return true
}

// readConfigJSON reads a partial top-level update and rejects explicit null; zero values and empty arrays are preserved normally.
// DTO Still use named fields and reject unknown members; do not recursively merge configuration objects.
// Arbitrary provider parameters retain their raw JSON so large integers do not round through float64.
func readConfigJSON(c *gin.Context, value any) bool {
	var raw jsontext.Value
	if !readJSON(c, &raw) {
		return false
	}
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Configuration must be a JSON object"))
		return false
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("Configuration fields cannot be null"))
			return false
		}
	}
	if err := json.Unmarshal(raw, value, json.RejectUnknownMembers(true), json.WithUnmarshalers(json.UnmarshalFunc(func(raw []byte, target *any) error {
		*target = jsontext.Value(bytes.Clone(raw))
		return nil
	}))); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid configuration fields"))
		return false
	}
	if err := binding.Validator.ValidateStruct(value); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Required fields or request constraints are not satisfied"))
		return false
	}
	return true
}

// resource parses the Channel ID, reads the resource, and validates the current identity's access scope.
func (s *Service) resource(c *gin.Context) (model.Channel, bool) {
	var uri ChannelURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Channel ID is required."))
		return model.Channel{}, false
	}
	value, err := s.channels.GetChannel(c.Request.Context(), uri.ChannelID)
	allowed := auth.FromContext(c.Request.Context()).CanReadChannel(string(value.ID))
	if err == nil && !allowed {
		err = errors.ErrPermissionDenied.New("This channel is outside the credential scope.")
	}
	if err != nil {
		basehttp.Fail(c, err)
		return model.Channel{}, false
	}
	return value, true
}

// sourceKey decodes path parameters at most once, preserving the original content of valid source keys.
// When RawPath is empty Gin supplies an already decoded parameter.
func sourceKey(c *gin.Context, name string) (string, bool) {
	key := c.Param(name)
	var err error
	if c.Request.URL.RawPath != "" {
		key, err = url.PathUnescape(key)
	}
	if err != nil || !base.ValidKey(key) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid source identifier."))
		return "", false
	}
	return key, true
}

// queryBool distinguishes omitted boolean filters from explicit false.
func queryBool(c *gin.Context, name string) (*bool, bool) {
	raw, present := c.GetQuery(name)
	if !present {
		return nil, true
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid boolean filter."))
		return nil, false
	}
	return new(value), true
}

// toolResource authorizes a declared tool, or any held tool for the Channel detail/catalog.
func (s *Service) toolResource(c *gin.Context, name string) (model.Channel, bool) {
	var uri ChannelURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return model.Channel{}, false
	}
	value, err := s.channels.GetChannel(c.Request.Context(), uri.ChannelID)
	if err != nil {
		basehttp.Fail(c, err)
		return model.Channel{}, false
	}
	p := auth.FromContext(c.Request.Context())
	vs := model.ViewScopeFromContext(c.Request.Context())
	if p.IsAdmin() && vs == nil {
		return value, true
	}
	if vs != nil && name == "" {
		if !vs.CanReadChannel(uri.ChannelID) {
			basehttp.Fail(c, errors.ErrPermissionDenied)
			return model.Channel{}, false
		}
		if p.IsAdmin() {
			return value, true
		}
	}
	items, _, _, err := s.channels.Tools(c.Request.Context(), value.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return model.Channel{}, false
	}
	found := false
	for _, item := range items {
		if name != "" && item.Name != name {
			continue
		}
		found = true
		if !p.IsAdmin() && !p.CanCallTool(uri.ChannelID, item.ReadOnly) {
			continue
		}
		if vs != nil {
			if item.ReadOnly {
				if !vs.CanReadChannel(uri.ChannelID) {
					continue
				}
			} else if !vs.CanWriteChannel(uri.ChannelID) {
				continue
			}
		}
		return value, true
	}
	if !found && p.IsAdmin() && vs != nil && vs.CanWriteChannel(uri.ChannelID) {
		return value, true
	}
	basehttp.Fail(c, errors.ErrPermissionDenied)
	return model.Channel{}, false
}

// readCallJSON bounds the whole envelope before decoding, then applies the target's limit; the name can follow args.
func readCallJSON(c *gin.Context, in *CallFunctionReq) bool {
	return readCallJSONNormalized(c, in, nil)
}

func readCallJSONNormalized(c *gin.Context, in *CallFunctionReq, normalize func(string) string) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, model.LibraryEnvelopeLimit("plugin.install")))
	if err != nil {
		basehttp.Fail(c, errors.ErrBadRequest.New("Function envelope exceeds the transport budget"))
		return false
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	if !readJSONLimit(c, in, int64(len(raw))+1) {
		return false
	}
	limitName := in.Name
	if in.Channel == "" && normalize != nil {
		limitName = normalize(limitName)
	}
	if limit := model.LibraryEnvelopeLimit(limitName); int64(len(raw)) > limit {
		if domain, _, _ := strings.Cut(limitName, "."); domain == "table" || limitName == "doc.edit" {
			libraryError(c, model.LibraryLimit("transport", "bytes", len(raw), int(limit)))
			return false
		}
		basehttp.Fail(c, errors.ErrBadRequest.New("Function envelope exceeds the target transport budget"))
		return false
	}
	return true
}
