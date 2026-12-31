package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"mime"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

type tableResources interface {
	CreateTable(context.Context, jsontext.Value, string) (model.LibraryWriteResult, error)
	ReadTable(context.Context, jsontext.Value) (model.TableRead, error)
	EditField(context.Context, jsontext.Value, string, map[string]jsontext.Value, map[string]jsontext.Value, string) (*model.TableImpact, *model.LibraryWriteResult, error)
	ListViews(context.Context, jsontext.Value) ([]model.QView, error)
	ReadView(context.Context, jsontext.Value, base.LibraryViewID) (model.ViewRead, error)
	CreateView(context.Context, jsontext.Value, jsontext.Value, string) (model.LibraryWriteResult, error)
	UpdateView(context.Context, jsontext.Value, base.LibraryViewID, jsontext.Value, string) (model.LibraryWriteResult, error)
	DeleteView(context.Context, jsontext.Value, base.LibraryViewID, string, string) (model.LibraryWriteResult, error)
	Rows(context.Context, jsontext.Value, jsontext.Value) (model.RowsPage, error)
	Window(context.Context, jsontext.Value, jsontext.Value) (model.RowsWindow, error)
	Exact(context.Context, jsontext.Value, jsontext.Value) (model.ExactResult, error)
	Stats(context.Context, jsontext.Value, jsontext.Value) (model.StatsPage, error)
	Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.LibraryWriteResult, error)
	Update(context.Context, jsontext.Value, jsontext.Value, string) (model.LibraryWriteResult, error)
	Delete(context.Context, jsontext.Value, jsontext.Value, string) (model.LibraryWriteResult, error)
	ApplyBatch(context.Context, jsontext.Value, string) (model.LibraryWriteResult, error)
}

func tableFailure(c *gin.Context, code, message string) {
	libraryError(c, model.LibraryFailure(code, message))
}

func tableBody(c *gin.Context, operation string) (jsontext.Value, bool) {
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || media != "application/json" {
		tableFailure(c, "invalid_json", "Expected application/json")
		return nil, false
	}
	limit := model.LibraryEnvelopeLimit(operation)
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, limit+1))
	if err != nil {
		tableFailure(c, "invalid_json", "Cannot read request body")
		return nil, false
	}
	if int64(len(raw)) > limit {
		libraryError(c, model.LibraryLimit("transport", "bytes", int(max(int64(len(raw)), c.Request.ContentLength)), int(limit)))
		return nil, false
	}
	value := jsontext.Value(raw)
	if value.Kind() != '{' || !value.IsValid() {
		tableFailure(c, "invalid_json", "Expected one JSON object with unique members")
		return nil, false
	}
	return value, true
}

func tableID(c *gin.Context) (jsontext.Value, bool) {
	id := base.LibraryNodeID(c.Param("id"))
	if id.Validate() != nil {
		tableFailure(c, "not_found", "Table not found")
		return nil, false
	}
	raw, _ := json.Marshal(id)
	return raw, true
}

func fieldRef(c *gin.Context) (jsontext.Value, bool) {
	name := c.Param("fid")
	if c.Request.URL.RawPath != "" {
		var err error
		name, err = url.PathUnescape(name)
		if err != nil {
			tableFailure(c, "unknown_field", "Expected an encoded field segment")
			return nil, false
		}
	}
	raw, _ := json.Marshal(name)
	return raw, true
}

func tableKey(c *gin.Context) (string, bool) {
	values := c.Request.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || values[0] == "" {
		tableFailure(c, "invalid_field", "Expected one Idempotency-Key")
		return "", false
	}
	return values[0], true
}

func deleteConditions(c *gin.Context, allowed string) (map[string]jsontext.Value, bool) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1))
	if err != nil || len(body) != 0 {
		tableFailure(c, "invalid_field", "DELETE takes conditions in the query, not a body")
		return nil, false
	}
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		tableFailure(c, "invalid_field", "Invalid query string")
		return nil, false
	}
	members := map[string]jsontext.Value{}
	for name, values := range query {
		if !slices.Contains(strings.Fields(allowed), name) || len(values) != 1 || values[0] == "" && name != "ifTableMatch" {
			tableFailure(c, "invalid_field", "Unexpected, repeated or empty query parameter: "+name)
			return nil, false
		}
		switch name {
		case "preview", "force":
			if values[0] != "true" && values[0] != "false" {
				tableFailure(c, "invalid_field", "Expected true or false for "+name)
				return nil, false
			}
			members[name] = jsontext.Value(values[0])
		default:
			members[name], _ = json.Marshal(values[0])
		}
	}
	return members, true
}

func (s *Service) fieldResource(c *gin.Context, action, accepted, conditions string) {
	id, ok := tableID(c)
	if !ok {
		return
	}
	key, ok := tableKey(c)
	if !ok {
		return
	}
	var input map[string]jsontext.Value
	if c.Request.Method == "DELETE" {
		input, ok = deleteConditions(c, conditions+" "+accepted)
		if !ok {
			return
		}
	} else {
		raw, ok := tableBody(c, "table.column")
		if !ok {
			return
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			tableFailure(c, "invalid_json", "Expected unique object members")
			return
		}
	}
	edit := map[string]jsontext.Value{}
	op := map[string]jsontext.Value{}
	if c.Param("fid") != "" {
		op["field"], ok = fieldRef(c)
		if !ok {
			return
		}
	}
	for name, value := range input {
		switch {
		case slices.Contains(strings.Fields(conditions), name):
			edit[name] = value
		case slices.Contains(strings.Fields(accepted), name):
			op[name] = value
		default:
			tableFailure(c, "invalid_field", "Unexpected member: "+name)
			return
		}
	}
	impact, receipt, err := s.library.EditField(c.Request.Context(), id, action, op, edit, key)
	if receipt != nil {
		s.libraryWriteResponse(c, *receipt, err)
		return
	}
	if err != nil {
		libraryError(c, s.publicLibraryError(err))
		return
	}
	basehttp.Success(c, tableImpactResponse(*impact))
}

func (s *Service) rowVerb(c *gin.Context, kind string, write func(context.Context, jsontext.Value, jsontext.Value, string) (model.LibraryWriteResult, error)) {
	id, ok := tableID(c)
	if !ok {
		return
	}
	key, ok := tableKey(c)
	if !ok {
		return
	}
	raw, ok := tableBody(c, kind)
	if !ok {
		return
	}
	r, err := write(c.Request.Context(), id, raw, key)
	s.libraryWriteResponse(c, r, err)
}
