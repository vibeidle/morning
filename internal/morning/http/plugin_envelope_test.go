package http

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPluginLargeEnvelope(t *testing.T) {
	t.Parallel()
	file := strings.Repeat("eA==", 2<<20)
	for _, name := range []string{"plugin.install", "execute"} {
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		c.Request = httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(`{"name":"`+name+`","args":{"bundle":{"files":{"data":"`+file+`"}}}}`))
		c.Request.Header.Set("Content-Type", "application/json")
		var in CallFunctionReq
		accepted := readCallJSON(c, &in)
		if accepted != (name != "execute") {
			t.Fatalf("%s envelope accepted=%v: %s", name, accepted, writer.Body.String())
		}
	}
}
