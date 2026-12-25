// Package http provides Gin middleware and application response helpers.
package http

import (
	"cmp"
	jsonv1 "encoding/json"
	json "encoding/json/v2"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
	"github.com/vibeidle/morning/pkg/xlog"
)

// CodeOK is the explicit success code in every public JSON envelope.
const CodeOK = "ok"

// Response is the common API container. Empty message, absent messageParams, and absent data are omitted.
type Response struct {
	// Code is "ok" on success, or a semantic dot-separated error identifier on failure.
	Code string `json:"code" binding:"required"`
	// Message is an optional safe English description.
	Message string `json:"message,omitempty"`
	// MessageParams carries safe scalar parameters (string or finite number) for UI localization.
	MessageParams map[string]any `json:"messageParams,omitempty"`
	// Data is the operation payload or safe error context, omitted when absent.
	Data any `json:"data,omitempty"`
}

// OKResponse wraps a successful payload in the standard response container.
func OKResponse(data any) Response { return Response{Code: CodeOK, Data: data} }

// Fail emits only the safe application error description and aborts the chain.
func Fail(c *gin.Context, err error) { FailData(c, err, nil) }

// FailData retains known partial execution results.
func FailData(c *gin.Context, err error, data any) {
	c.Abort()
	if c.Writer.Written() {
		return
	}
	report := xlog.ErrorReport(c.Request.Context(), err)
	status := errhttp.Status(report.Kind)
	Write(c, status, Response{
		Code:          report.Code,
		Message:       cmp.Or(report.Detail, report.Message),
		MessageParams: report.Params,
		Data:          data,
	})
}

// AbortWithCode stops middleware processing after writing the failure.
func AbortWithCode(c *gin.Context, status int, code, message string) {
	c.Abort()
	Write(c, status, Response{Code: code, Message: message})
}

// Success returns the common successful response.
func Success(c *gin.Context, data any) { JSON(c, 200, data) }

// JSON wraps an operation result once in the common response container.
func JSON(c *gin.Context, status int, value any) { Write(c, status, OKResponse(value)) }

// Write writes an already constructed container, preserving HEAD semantics.
func Write(c *gin.Context, status int, value Response) {
	data, err := json.Marshal(value, jsonv1.OmitEmptyWithLegacySemantics(true), base.LocalTimes)
	if err != nil {
		Fail(c, err)
		return
	}
	c.Header("Content-Type", "application/json")
	c.Status(status)
	if c.Request.Method != http.MethodHead {
		if _, err := c.Writer.Write(data); err != nil && c.Request.Context().Err() == nil {
			xlog.WithError(zerolog.Ctx(c.Request.Context()).Error(), err).Msg("HTTP response write failed")
		}
	}
}

// WriteError writes the same safe envelope outside a Gin handler.
func WriteError(w http.ResponseWriter, r *http.Request, err error) error {
	report := xlog.ErrorReport(r.Context(), err)
	status := errhttp.Status(report.Kind)
	raw, e := json.Marshal(Response{
		Code:          report.Code,
		Message:       cmp.Or(report.Detail, report.Message),
		MessageParams: report.Params,
	}, jsonv1.OmitEmptyWithLegacySemantics(true), base.LocalTimes)
	if e != nil {
		return e
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return nil
	}
	_, e = w.Write(raw)
	return e
}
