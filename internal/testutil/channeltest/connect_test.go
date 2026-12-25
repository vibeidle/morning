package channeltest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

func TestConnectHandlerSecondRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		firstError := errors.New("first connection failed")
		release := make(chan struct{})
		handler, connected := connectHandler(func(_ http.ResponseWriter, r *http.Request) error {
			if r.URL.Path == "/first" {
				<-release
				return firstError
			}
			return errors.New("second connection failed")
		})
		server := httptest.NewTestServer(t, handler)
		client := server.Client()
		request := func(path string) {
			resp, err := client.Get(server.URL + path)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		}
		go request("/first")
		synctest.Wait()
		go request("/second")
		synctest.Wait()
		close(release)
		closed := make(chan struct{})
		go func() { server.Close(); close(closed) }()
		synctest.Wait()
		select {
		case <-closed:
		default:
			t.Error("fixture server cleanup blocked after a second request")
		}
		if err := <-connected; !errors.Is(err, firstError) {
			t.Errorf("connection result = %v, want %v", err, firstError)
		}
	})
}
