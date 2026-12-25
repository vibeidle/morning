package channel

import (
	"net/http"
	"testing"
)

// UseFileRedirectClientForTest routes a synthetic public hostname to a local TLS fixture.
// It is test-only and used only by serial tests, before parallel cases start.
func UseFileRedirectClientForTest(t *testing.T, client *http.Client) {
	previous := redirectClient
	redirectClient = client
	t.Cleanup(func() { redirectClient = previous })
}
