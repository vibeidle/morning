package http

import (
	"context"
	stderrors "errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Middleware injects request logging, logs access, and safely recovers panics; it does not trust inbound correlation headers.
func Middleware(logs *xlog.Loggers) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Request = c.Request.WithContext(logs.WithRequest(c.Request.Context(), ""))
		c.Header(xlog.HeaderReqID, xlog.ReqID(c.Request.Context()))
		c.Header("X-Content-Type-Options", "nosniff")
		aborted := false
		defer func() {
			event := logs.API(c.Request.Context()).Info().Str("method", c.Request.Method).
				Str("path", c.Request.URL.Path).Int("status", c.Writer.Status()).
				Int("bytes", max(0, c.Writer.Size())).Bool("aborted", aborted)
			if stderrors.Is(c.Request.Context().Err(), context.Canceled) {
				event = event.Bool("clientGone", true)
			}
			event.Dur("latency", time.Since(start)).Msg("HTTP request")
		}()
		defer func() {
			if value := recover(); value != nil {
				aborted = true
				c.Abort()
				if value == http.ErrAbortHandler {
					panic(value)
				}
				err := errors.ErrInternal.New("The HTTP handler failed.")
				xlog.WithError(zerolog.Ctx(c.Request.Context()).Error(), err).Msg("HTTP handler panic")
				if c.Writer.Written() {
					panic(http.ErrAbortHandler)
				}
				clear(c.Writer.Header())
				c.Header(xlog.HeaderReqID, xlog.ReqID(c.Request.Context()))
				c.Header("X-Content-Type-Options", "nosniff")
				Fail(c, err)
			}
		}()
		c.Next()
		c.Writer.WriteHeaderNow()
	}
}
