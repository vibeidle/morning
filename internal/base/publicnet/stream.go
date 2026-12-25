package publicnet

import (
	"context"
	"io"
	"net/http"
	"time"
)

// DoWithIdleTimeout bounds periods without bytes, leaving total duration to the caller.
// The caller closes Body; its closure releases the timer and request context.
func DoWithIdleTimeout(client *http.Client, request *http.Request, idle time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancel(request.Context())
	timer := time.AfterFunc(idle, cancel)
	copy := *client
	copy.Timeout = 0
	response, err := copy.Do(request.Clone(ctx))
	if err != nil {
		timer.Stop()
		cancel()
		return nil, err
	}
	timer.Reset(idle)
	response.Body = &streamBody{ReadCloser: response.Body, timer: timer, cancel: cancel, idle: idle}
	return response, nil
}

type streamBody struct {
	io.ReadCloser
	timer  *time.Timer
	cancel context.CancelFunc
	idle   time.Duration
}

func (b *streamBody) Read(p []byte) (int, error) {
	n, e := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	return n, e
}
func (b *streamBody) Close() error { b.timer.Stop(); b.cancel(); return b.ReadCloser.Close() }
