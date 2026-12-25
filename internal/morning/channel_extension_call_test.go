package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

type ticketExtensionSource struct {
	hits *atomic.Int64
}

func (ticketExtensionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "ticket", AccountID: "ticket-fixture"}, nil
}

func (ticketExtensionSource) ToolNames() []string {
	return []string{channelclient.ToolSessionList}
}

func (ticketExtensionSource) ToolSpecs() []channelclient.ToolSpec {
	return []channelclient.ToolSpec{
		{Name: "ticket.list", Description: "List support tickets", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		{Name: "ticket.close", Description: "Close a support ticket", ReadOnly: false, InputSchema: jsontext.Value(`{"type":"object"}`)},
	}
}

func (s ticketExtensionSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, _ := channeltest.Call(r)
	switch name {
	case "ticket.list", "ticket.close":
		s.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"ok","data":{"ok":true}}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestCallDottedChannelExtensionToolWithRealPluginService verifies that dotted Channel extension tools
// resolve and execute through POST /api/v1/call when the real plugin service is wired (both local admin
// and admin API key), while non-admin API keys remain rejected on /api/v1/call and use the Channel
// endpoint under their Channel ACLs.
func TestCallDottedChannelExtensionToolWithRealPluginService(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()

		var hits atomic.Int64
		channeltest.Connect(t, app.channels, ticketExtensionSource{hits: &hits}, nil)
		rows, err := app.channels.ListChannels(t.Context(), model.Page{})
		if err != nil {
			t.Fatal(err)
		}
		var channelID string
		for _, row := range rows {
			if row.AccountID == "ticket-fixture" {
				channelID = string(row.ID)
				break
			}
		}
		if channelID == "" {
			t.Fatal("missing ticket-fixture Channel")
		}

		body := fmt.Sprintf(`{"name":"ticket.list","channel":%q,"args":{}}`, channelID)

		localReq := httptest.NewRequest(http.MethodPost, "/api/v1/call", strings.NewReader(body))
		localReq.Header.Set("Content-Type", "application/json")
		localReq = localReq.WithContext(auth.LocalContext(localReq.Context()))
		localRec := httptest.NewRecorder()
		app.http.Handler().ServeHTTP(localRec, localReq)
		if localRec.Code != http.StatusOK || !strings.Contains(localRec.Body.String(), `\"ok\":true`) {
			t.Fatalf("local admin /api/v1/call: status=%d body=%s", localRec.Code, localRec.Body.String())
		}
		if got := hits.Load(); got != 1 {
			t.Fatalf("local admin call hits = %d, want 1", got)
		}

		var adminResp morninghttp.CallFunctionResp
		if err := json.Unmarshal(apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/call", body, 200), &adminResp); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(adminResp.Output, `"ok":true`) {
			t.Fatalf("admin API key call output = %q, want ok:true", adminResp.Output)
		}
		if got := hits.Load(); got != 2 {
			t.Fatalf("admin API key call hits = %d, want 2", got)
		}

		var scopedKey morninghttp.APIKeyResp
		if err := json.Unmarshal(
			apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", fmt.Sprintf(`{"channelPermissions":[{"channelID":%q,"readOnly":true}]}`, channelID), 201),
			&scopedKey,
		); err != nil {
			t.Fatal(err)
		}
		apiCall(t, server.URL, scopedKey.Key, "POST", "/api/v1/call", body, 403)
		if got := hits.Load(); got != 2 {
			t.Fatalf("non-admin /api/v1/call hit Channel: hits = %d, want 2", got)
		}
		channelCallResp := apiCall(t, server.URL, scopedKey.Key, "POST", "/api/v1/channels/"+channelID+"/call", `{"name":"ticket.list","arguments":{}}`, 200)
		if !strings.Contains(string(channelCallResp), `"ok":true`) {
			t.Fatalf("scoped key channel call output = %s, want ok:true", channelCallResp)
		}
		if got := hits.Load(); got != 3 {
			t.Fatalf("scoped key channel call hits = %d, want 3", got)
		}
		apiCall(t, server.URL, scopedKey.Key, "POST", "/api/v1/channels/"+channelID+"/call", `{"name":"ticket.close","arguments":{}}`, 403)

		var ungrantedKey morninghttp.APIKeyResp
		if err := json.Unmarshal(
			apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/apikeys", `{}`, 201),
			&ungrantedKey,
		); err != nil {
			t.Fatal(err)
		}
		apiCall(t, server.URL, ungrantedKey.Key, "POST", "/api/v1/call", body, 403)
		apiCall(t, server.URL, ungrantedKey.Key, "POST", "/api/v1/channels/"+channelID+"/call", `{"name":"ticket.list","arguments":{}}`, 403)

		apiCall(t, server.URL, "test-admin-key", "POST", "/api/v1/call", `{"name":"ticket.list","channel":"commentary","args":{}}`, 404)
		if got := hits.Load(); got != 3 {
			t.Fatalf("rejected calls hit Channel: hits = %d, want 3", got)
		}
	})
}
