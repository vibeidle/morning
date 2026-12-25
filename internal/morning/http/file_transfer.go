package http

import (
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// fileTransfer replaces listener total deadlines with per-I/O idle deadlines for file transfers.
func (s *Service) fileTransfer(c *gin.Context) {
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Time{})
	_ = controller.SetReadDeadline(time.Time{})
	c.Writer = &fileWriter{ResponseWriter: c.Writer, controller: controller}
	c.Request.Body = &fileReader{ReadCloser: c.Request.Body, controller: controller}
}

type fileWriter struct {
	gin.ResponseWriter
	controller *http.ResponseController
}

func (w *fileWriter) Write(p []byte) (int, error) {
	_ = w.controller.SetWriteDeadline(time.Now().Add(time.Minute))
	return w.ResponseWriter.Write(p)
}
func (w *fileWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

type fileReader struct {
	io.ReadCloser
	controller *http.ResponseController
}

func (r *fileReader) Read(p []byte) (int, error) {
	_ = r.controller.SetReadDeadline(time.Now().Add(time.Minute))
	return r.ReadCloser.Read(p)
}
